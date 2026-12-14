package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	delivery "github.com/kanmon-hq/kura/internal/delivery/http"
	"github.com/kanmon-hq/kura/internal/domain/entity"
	"github.com/kanmon-hq/kura/internal/domain/repository"
	"github.com/kanmon-hq/kura/internal/infrastructure/adapter"
	"github.com/kanmon-hq/kura/internal/infrastructure/config"
	"github.com/kanmon-hq/kura/internal/infrastructure/memory"
	"github.com/kanmon-hq/kura/internal/infrastructure/metrics"
	"github.com/kanmon-hq/kura/internal/infrastructure/proxy"
	"github.com/kanmon-hq/kura/internal/infrastructure/sqlite"
	"github.com/kanmon-hq/kura/internal/usecase"
)

const benchGatewaySecret = "kura-bench-gateway-shared-secret-0123456789abcdef"

func main() {
	var (
		totalRequests int
		concurrency   int
		targetURL     string
		gatewaySecret string
		serviceID     string
		tenantID      string
		model         string
		stream        bool
		storeMode     string
	)

	flag.IntVar(&totalRequests, "n", 1000000, "Total number of requests")
	flag.IntVar(&concurrency, "c", 200, "Number of concurrent workers")
	flag.StringVar(&targetURL, "url", "", "Target URL (e.g. http://localhost:8080/v1/chat/completions). If empty, runs in-process benchmark")
	flag.StringVar(&gatewaySecret, "secret", "", "X-Gateway-Secret header value for external target URL")
	flag.StringVar(&serviceID, "service", "bench-service", "X-Service-ID header value")
	flag.StringVar(&tenantID, "tenant", "tenant-bench-1m", "X-Tenant-ID header value")
	flag.StringVar(&model, "model", "gpt-4o", "Model name in chat completion request")
	flag.BoolVar(&stream, "stream", false, "Use SSE streaming mode")
	flag.StringVar(&storeMode, "store", "memory", "In-process store backend: memory or sqlite")
	flag.Parse()

	if totalRequests <= 0 {
		log.Fatalf("invalid -n value: %d (must be > 0)", totalRequests)
	}
	if concurrency <= 0 {
		log.Fatalf("invalid -c value: %d (must be > 0)", concurrency)
	}

	fmt.Println("==========================================================")
	fmt.Printf("  Kura High-Throughput Load Test (%d Requests)\n", totalRequests)
	fmt.Println("==========================================================")

	ctx := context.Background()
	requestURL := targetURL
	secret := gatewaySecret

	// 非ストリーミング / ストリーミング用モックレスポンスを事前生成
	nonStreamResp := []byte(`{"id":"chatcmpl-bench","object":"chat.completion","created":1712000000,"model":"gpt-4o","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30}}`)
	streamResp := buildMockSSEResponse()

	var cleanupFns []func()
	defer func() {
		for i := len(cleanupFns) - 1; i >= 0; i-- {
			cleanupFns[i]()
		}
	}()

	// 外部 URL 未指定時は、インプロセス構成（モック LLM 上流 + Kura Gateway）を起動
	if requestURL == "" {
		// 1. 上流のモック LLM バックエンドサーバー
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			_ = r.Body.Close()

			if stream {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(streamResp)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(nonStreamResp)
		}))
		cleanupFns = append(cleanupFns, upstream.Close)

		// 2. ストア初期化 (memory または sqlite :memory:)
		var (
			costStore  repository.CostStore
			usageStore repository.UsageStore
		)
		switch strings.ToLower(strings.TrimSpace(storeMode)) {
		case "memory":
			memStore := memory.NewMemoryStore()
			costStore = memStore
			usageStore = memStore
		case "sqlite":
			sqStore, err := sqlite.NewSQLiteStore(":memory:")
			if err != nil {
				log.Fatalf("failed to init sqlite store: %v", err)
			}
			cleanupFns = append(cleanupFns, func() { _ = sqStore.Close() })
			costStore = sqStore
			usageStore = sqStore
		default:
			log.Fatalf("unsupported -store value: %q (supported: memory, sqlite)", storeMode)
		}

		// 3. Kura コンポーネントの組み立て (cmd/server 相当のホットパス)
		pricingEngine := entity.DefaultEngine()
		promMetrics := metrics.NewMetrics()

		mockCfg := &config.Config{
			AzureOpenAIEndpoint: upstream.URL,
			AzureOpenAIAPIKey:   "bench-mock-azure-key",
			AzureAPIVersion:     "2024-02-15-preview",
		}
		openAIAdapter := adapter.NewOpenAIAdapter(mockCfg)

		routingCfg := &entity.RoutingConfig{
			Default: []entity.EndpointConfig{
				{
					Name:          "azure-bench",
					Provider:      "azure",
					URL:           upstream.URL,
					Key:           "bench-mock-azure-key",
					DataResidency: "global",
					Priority:      1,
				},
			},
		}
		router := entity.NewRouter(routingCfg, entity.NewCircuitBreaker())

		llmProxy := proxy.NewLLMProxy(nil, costStore, usageStore, pricingEngine, promMetrics)
		cleanupFns = append(cleanupFns, func() { _ = llmProxy.Close() })
		llmProxy.SetAzureConfig(mockCfg.AzureOpenAIEndpoint, mockCfg.AzureOpenAIAPIKey, mockCfg.AzureAPIVersion, "")
		llmProxy.SetRouter(router)

		authUC := usecase.NewAuthUseCase(costStore, usageStore)
		chatUC := usecase.NewChatUseCase(openAIAdapter, llmProxy)
		chatUC.SetRouter(router)
		chatUC.RegisterProviderAdapter("azure", openAIAdapter)
		chatUC.RegisterProviderAdapter("openai", openAIAdapter)

		gwAuthCfg := delivery.GatewayAuthConfig{
			SharedSecret:   benchGatewaySecret,
			HeaderName:     "X-Gateway-Secret",
			InsecureNoAuth: false,
		}
		authMiddleware := delivery.NewAuthMiddleware(authUC, gwAuthCfg, promMetrics)
		handler := delivery.NewHandler(chatUC, nil, costStore, usageStore, authUC)

		mux := http.NewServeMux()
		mux.HandleFunc("/v1/chat/completions", authMiddleware.Wrap(handler.ChatCompletions))

		ts := httptest.NewServer(mux)
		cleanupFns = append(cleanupFns, ts.Close)

		requestURL = ts.URL + "/v1/chat/completions"
		secret = benchGatewaySecret

		fmt.Printf("[Mode] In-Process Gateway: %s (Store: %s, Stream: %t)\n", requestURL, strings.ToLower(storeMode), stream)
	} else {
		fmt.Printf("[Mode] External Gateway: %s (Stream: %t)\n", requestURL, stream)
	}

	reqPayload := []byte(fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"bench"}],"stream":%t}`, model, stream))

	fmt.Printf("[Config] Total Requests: %d, Concurrency: %d workers, Model: %s\n", totalRequests, concurrency, model)
	fmt.Println("----------------------------------------------------------")

	// インプロセス実行時のリクエスト毎のログ出力による I/O ボトルネックを排除
	log.SetOutput(io.Discard)

	client := &http.Client{
		Transport: &http.Transport{
			MaxIdleConns:        1000,
			MaxIdleConnsPerHost: 1000,
			IdleConnTimeout:     90 * time.Second,
			DisableKeepAlives:   false,
		},
		Timeout: 10 * time.Second,
	}

	var (
		wg           sync.WaitGroup
		successCount int64
		status429    int64
		status5xx    int64
		failCount    int64
		completed    int64
	)

	// サンプリング用（大量リクエスト時のメモリ圧迫を防ぐため最大 ~10,000 件をサンプリング）
	sampleRate := 100
	if totalRequests <= 10000 {
		sampleRate = 1
	} else if totalRequests > 1000000 {
		sampleRate = totalRequests / 10000
	}
	sampleCapacity := (totalRequests / sampleRate) + 1
	samples := make([]time.Duration, 0, sampleCapacity)
	var sampleMu sync.Mutex

	var memBefore runtime.MemStats
	runtime.ReadMemStats(&memBefore)
	goroutinesBefore := runtime.NumGoroutine()

	start := time.Now()

	// 定期進捗出力用 Goroutine
	stopProgress := make(chan struct{})
	go func() {
		ticker := time.NewTicker(1 * time.Second)
		defer ticker.Stop()
		var lastCompleted int64
		lastTime := time.Now()

		for {
			select {
			case <-stopProgress:
				return
			case t := <-ticker.C:
				current := atomic.LoadInt64(&completed)
				delta := current - lastCompleted
				durationSec := t.Sub(lastTime).Seconds()
				instantRPS := float64(delta) / durationSec
				pct := float64(current) / float64(totalRequests) * 100
				elapsedSoFar := time.Since(start).Truncate(time.Millisecond)

				fmt.Printf("\r[Progress] %7d / %d (%5.1f%%) | Speed: %7.0f req/s | Elapsed: %v",
					current, totalRequests, pct, instantRPS, elapsedSoFar)

				lastCompleted = current
				lastTime = t
			}
		}
	}()

	// ワーカー処理
	reqChan := make(chan int, concurrency*100)
	go func() {
		for i := 0; i < totalRequests; i++ {
			reqChan <- i
		}
		close(reqChan)
	}()

	for w := 0; w < concurrency; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range reqChan {
				reqStart := time.Now()
				req, _ := http.NewRequestWithContext(ctx, http.MethodPost, requestURL, bytes.NewReader(reqPayload))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-Service-ID", serviceID)
				req.Header.Set("X-Tenant-ID", tenantID)
				if secret != "" {
					req.Header.Set("X-Gateway-Secret", secret)
				}

				resp, err := client.Do(req)
				dur := time.Since(reqStart)

				if err == nil && resp.StatusCode == http.StatusOK {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
					atomic.AddInt64(&successCount, 1)
				} else {
					if resp != nil {
						_, _ = io.Copy(io.Discard, resp.Body)
						_ = resp.Body.Close()
						if resp.StatusCode == http.StatusTooManyRequests {
							atomic.AddInt64(&status429, 1)
						} else if resp.StatusCode >= 500 {
							atomic.AddInt64(&status5xx, 1)
						}
					}
					atomic.AddInt64(&failCount, 1)
				}

				if idx%sampleRate == 0 {
					sampleMu.Lock()
					samples = append(samples, dur)
					sampleMu.Unlock()
				}

				atomic.AddInt64(&completed, 1)
			}
		}()
	}

	wg.Wait()
	close(stopProgress)
	elapsed := time.Since(start)

	fmt.Println()

	runtime.GC()
	var memAfter runtime.MemStats
	runtime.ReadMemStats(&memAfter)
	goroutinesAfter := runtime.NumGoroutine()

	// サンプリングレイテンシ集計
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	var p50, p90, p99, min, max time.Duration
	if len(samples) > 0 {
		min = samples[0]
		max = samples[len(samples)-1]
		p50 = samples[int(float64(len(samples))*0.50)]
		p90 = samples[int(float64(len(samples))*0.90)]
		p99 = samples[int(float64(len(samples))*0.99)]
	}

	rps := float64(totalRequests) / elapsed.Seconds()

	fmt.Println("\n==========================================================")
	fmt.Printf("  %d Requests Load Test Summary\n", totalRequests)
	fmt.Println("==========================================================")
	fmt.Printf("Total Requests:       %d\n", totalRequests)
	fmt.Printf("Concurrency:          %d workers\n", concurrency)
	fmt.Printf("Total Time:           %v\n", elapsed.Truncate(time.Millisecond))
	fmt.Printf("Throughput (RPS):     %.2f req/sec\n", rps)
	fmt.Printf("Success Rate (200):   %d (%.2f%%)\n", successCount, float64(successCount)/float64(totalRequests)*100)
	fmt.Printf("Failure Count:        %d (429: %d, 5xx: %d)\n", failCount, status429, status5xx)
	fmt.Println("----------------------------------------------------------")
	fmt.Printf("Latency Min:          %v\n", min)
	fmt.Printf("Latency p50:          %v\n", p50)
	fmt.Printf("Latency p90:          %v\n", p90)
	fmt.Printf("Latency p99:          %v\n", p99)
	fmt.Printf("Latency Max:          %v\n", max)
	fmt.Println("----------------------------------------------------------")
	fmt.Printf("Goroutines (Before):  %d -> (After): %d\n", goroutinesBefore, goroutinesAfter)
	fmt.Printf("Memory Alloc (MB):    %.2f MB -> %.2f MB\n", float64(memBefore.Alloc)/(1024*1024), float64(memAfter.Alloc)/(1024*1024))
	fmt.Println("==========================================================")
}

func buildMockSSEResponse() []byte {
	var buf bytes.Buffer
	for i := 0; i < 5; i++ {
		buf.WriteString(fmt.Sprintf("data: {\"id\":\"chatcmpl-bench-%d\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"tok%d \"}}]}\n\n", i, i))
	}
	buf.WriteString("data: {\"id\":\"chatcmpl-bench-end\",\"object\":\"chat.completion.chunk\",\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":20,\"total_tokens\":30}}\n\n")
	buf.WriteString("data: [DONE]\n\n")
	return buf.Bytes()
}
