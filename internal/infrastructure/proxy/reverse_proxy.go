package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/kanmon-hq/kura/internal/domain/entity"
	"github.com/kanmon-hq/kura/internal/domain/repository"
	"github.com/kanmon-hq/kura/internal/domain/service"
	"github.com/kanmon-hq/kura/internal/infrastructure/metrics"
)

type usageAggregateKey struct {
	serviceID      string
	tenantID       string
	month          string
	model          string
	pricingVersion string
}

type usageAggregateVal struct {
	promptTokens     int64
	completionTokens int64
	cost             float64
}

// LLMProxy は HTTP / SSE ストリーミングリバースプロキシ
type LLMProxy struct {
	transport          *http.Transport
	usageLogger        service.UsageLogger
	costStore          repository.CostStore
	usageStore         repository.UsageStore
	pricingEngine      *entity.PricingEngine
	metrics            *metrics.Metrics
	bedrockRegion      string
	bedrockEndpoint    string
	bedrockAPIKey      string
	azureEndpoint      string
	azureAPIKey        string
	azureAPIVersion    string
	azureEndpointJapan string
	router             *entity.Router

	// 非同期メータリング記録の合算バッファ & 有界ワーカー制御
	usageMu      sync.Mutex
	pendingUsage map[usageAggregateKey]*usageAggregateVal
	usageNotify  chan struct{}
	usageStop    chan struct{}
	usageDone    chan struct{}
	usageStarted bool
	usageClosed  bool
}

// NewLLMProxy は LLMProxy インスタンスを生成する
func NewLLMProxy(
	logger service.UsageLogger,
	costStore repository.CostStore,
	usageStore repository.UsageStore,
	pricingEngine *entity.PricingEngine,
	m ...*metrics.Metrics,
) *LLMProxy {
	var metricCollector *metrics.Metrics
	if len(m) > 0 {
		metricCollector = m[0]
	}
	if pricingEngine == nil {
		pricingEngine = entity.DefaultEngine()
	}
	return &LLMProxy{
		transport: &http.Transport{
			MaxIdleConns:        1024,
			MaxIdleConnsPerHost: 512,
			IdleConnTimeout:     90 * time.Second,
			DisableCompression:  true, // SSE の即時転送とチャンク制御のため圧縮を無効化
		},
		usageLogger:   logger,
		costStore:     costStore,
		usageStore:    usageStore,
		pricingEngine: pricingEngine,
		metrics:       metricCollector,
		usageNotify:   make(chan struct{}, 1),
		usageStop:     make(chan struct{}),
	}
}

// Close は未フラッシュの非同期メータリング記録をすべてストアへ反映し、ワーカーを安全に停止する
func (p *LLMProxy) Close() error {
	p.usageMu.Lock()
	if p.usageClosed {
		p.usageMu.Unlock()
		return nil
	}
	p.usageClosed = true
	started := p.usageStarted
	done := p.usageDone
	close(p.usageStop)
	p.usageMu.Unlock()

	if started && done != nil {
		<-done
	}
	return nil
}

// SetBedrockConfig は Bedrock 接続設定（リージョン、エンドポイント、APIキー）をセットする
func (p *LLMProxy) SetBedrockConfig(region, endpoint, apiKey string) {
	p.bedrockRegion = region
	p.bedrockEndpoint = endpoint
	p.bedrockAPIKey = apiKey
}

// SetAzureConfig は Azure OpenAI 接続設定をセットする
func (p *LLMProxy) SetAzureConfig(endpoint, apiKey, apiVersion, endpointJapan string) {
	p.azureEndpoint = endpoint
	p.azureAPIKey = apiKey
	p.azureAPIVersion = apiVersion
	p.azureEndpointJapan = endpointJapan
}

// SetRouter はスマートルーティング用ルーターをセットする
func (p *LLMProxy) SetRouter(router *entity.Router) {
	p.router = router
}

// CandidateAdapterResolver はプロバイダー名から対応する Adapter を解決する関数型
type CandidateAdapterResolver func(provider string) service.Adapter

// ServeForward は単一 Adapter への互換フォワード
func (p *LLMProxy) ServeForward(
	w http.ResponseWriter,
	r *http.Request,
	tenantCtx *entity.TenantContext,
	reqObj *entity.ChatCompletionRequest,
	adapter service.Adapter,
) {
	providerName := "azure"
	if adapter != nil {
		providerName = string(adapter.Provider())
	}
	candidates := []entity.EndpointConfig{
		{
			Name:     providerName,
			Provider: providerName,
		},
	}
	resolver := func(p string) service.Adapter {
		return adapter
	}
	p.ServeForwardCandidates(w, r, tenantCtx, reqObj, candidates, resolver, nil)
}

// ServeForwardCandidates は候補エンドポイントリストを順次試し、429/503/接続断時に自動フェイルオーバーする
func (p *LLMProxy) ServeForwardCandidates(
	w http.ResponseWriter,
	r *http.Request,
	tenantCtx *entity.TenantContext,
	reqObj *entity.ChatCompletionRequest,
	candidates []entity.EndpointConfig,
	adapterResolver CandidateAdapterResolver,
	cb *entity.CircuitBreaker,
) {
	p.metrics.IncActive()
	defer p.metrics.DecActive()

	ctx := r.Context()
	gatewayStartTime := time.Now()

	requestID := r.Header.Get("X-Request-ID")
	if requestID == "" {
		requestID = uuid.New().String()
	}
	traceParent := r.Header.Get("traceparent")

	if len(candidates) == 0 {
		sendError(w, http.StatusBadRequest, entity.ErrorTypeInvalidRequest, "No available upstream endpoints found for model", "")
		return
	}

	for i, cand := range candidates {
		adapter := adapterResolver(cand.Provider)
		if adapter == nil || !adapter.IsEnabled() {
			continue
		}

		// リクエストオブジェクトのディープコピー（モデル名書き換えの汚染防止）
		reqCopy := *reqObj
		if reqObj.ExtraFields != nil {
			reqCopy.ExtraFields = make(map[string]any, len(reqObj.ExtraFields))
			for k, v := range reqObj.ExtraFields {
				reqCopy.ExtraFields[k] = v
			}
		}

		targetReq, err := adapter.PrepareRequestWithEndpoint(ctx, &reqCopy, r, &cand)
		if err != nil {
			log.Printf("[WARN] Failed to prepare request for candidate %s: %v", cand.Name, err)
			continue
		}
		if targetReq == nil {
			continue
		}

		targetReq.Header.Set("X-Request-ID", requestID)
		if traceParent != "" {
			targetReq.Header.Set("traceparent", traceParent)
		}

		endpointID := entity.EndpointIdentifier(&cand)
		log.Printf("[DEBUG] Forwarding to candidate [%d/%d] name=%s provider=%s url=%s (RequestID: %s)",
			i+1, len(candidates), cand.Name, cand.Provider, targetReq.URL.String(), requestID)

		// 試行実行
		var retryNext bool
		if reqObj.Stream {
			retryNext = p.tryStreaming(w, r, targetReq, tenantCtx, &reqCopy, adapter, gatewayStartTime, requestID, &cand, cb, i < len(candidates)-1)
		} else {
			retryNext = p.tryNonStreaming(w, r, targetReq, tenantCtx, &reqCopy, adapter, gatewayStartTime, requestID, &cand, cb, i < len(candidates)-1)
		}

		if !retryNext {
			return // 成功またはクライアント返却済み
		}

		log.Printf("[WARN] [FAILOVER] Candidate %s throttled or failed. Failing over to next candidate (RequestID: %s)",
			endpointID, requestID)
	}

	// 全候補がスキップされた場合
	sendError(w, http.StatusServiceUnavailable, entity.ErrorTypeVendorError, "All upstream candidates failed or are unavailable", "")
}

func (p *LLMProxy) tryStreaming(
	w http.ResponseWriter,
	r *http.Request,
	targetReq *http.Request,
	tenantCtx *entity.TenantContext,
	reqObj *entity.ChatCompletionRequest,
	adapter service.Adapter,
	gatewayStartTime time.Time,
	requestID string,
	cand *entity.EndpointConfig,
	cb *entity.CircuitBreaker,
	hasNext bool,
) bool {
	// 即時フラッシャーの取得
	flusher, ok := w.(http.Flusher)
	if !ok {
		sendError(w, http.StatusInternalServerError, entity.ErrorTypeInternalError, "Streaming not supported by server", "")
		return false
	}

	clientCtx := r.Context()
	streamCtx, cancelStream := context.WithCancel(clientCtx)
	defer cancelStream()

	targetReq = targetReq.WithContext(streamCtx)

	vendorStartTime := time.Now()
	resp, err := p.transport.RoundTrip(targetReq)
	if err != nil {
		if errors.Is(streamCtx.Err(), context.Canceled) {
			log.Printf("[INFO] Client canceled streaming before response headers received. RequestID: %s", requestID)
			return false
		}
		log.Printf("[ERROR] Vendor connection error for %s (RequestID: %s): %v", cand.Name, requestID, err)
		if hasNext {
			if cb != nil {
				cb.MarkCooldown(entity.EndpointIdentifier(cand), 15*time.Second)
			}
			return true // 次の候補へフェイルオーバー
		}
		sendError(w, http.StatusBadGateway, entity.ErrorTypeVendorError, "Vendor connection error", "")
		return false
	}
	defer resp.Body.Close()

	// 429 / 503 / 504 の場合はフェイルオーバー判定
	if isThrottledOrUnavailable(resp.StatusCode) {
		cooldown := parseRetryAfter(resp.Header.Get("Retry-After"))
		if cb != nil {
			cb.MarkCooldown(entity.EndpointIdentifier(cand), cooldown)
		}
		if hasNext {
			return true // 次の候補へフェイルオーバー
		}
		p.handleVendorError(w, resp)
		return false
	}

	// 4xx / 5xx (フェイルオーバー対象外のエラー: 400 Bad Request, 401 Unauthorized 等)
	if resp.StatusCode >= 400 {
		p.handleVendorError(w, resp)
		return false
	}

	// 200 OK: ストリーム送出開始（これ以降はクライアントへ送信中のためフェイルオーバー不可）
	// クライアント切断時にアップストリームの resp.Body を即座にクローズしてブロッキング読み込みを強制解除する
	stopMonitor := make(chan struct{})
	defer close(stopMonitor)
	go func() {
		select {
		case <-streamCtx.Done():
			_ = resp.Body.Close()
		case <-stopMonitor:
		}
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("X-Request-ID", requestID)
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	reader := bufio.NewReader(resp.Body)
	var finalUsage *entity.UsageInfo
	var ttftRecorded bool
	var ttftMs int64
	var clientDisconnected bool

	for {
		select {
		case <-streamCtx.Done():
			clientDisconnected = true
			break
		default:
		}
		if clientDisconnected {
			break
		}

		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			if !ttftRecorded {
				ttftMs = time.Since(vendorStartTime).Milliseconds()
				ttftRecorded = true
				p.metrics.RecordTTFT(reqObj.Model, time.Since(vendorStartTime))
			}

			// usage のインターセプト
			if usage, _ := adapter.ExtractUsageFromChunk(line); usage != nil {
				finalUsage = usage
			}

			// チャンクをクライアントへ即時転送
			if _, writeErr := w.Write(line); writeErr != nil {
				log.Printf("[INFO] Client connection lost during stream write (RequestID: %s): %v", requestID, writeErr)
				clientDisconnected = true
				cancelStream()
				break
			}
			flusher.Flush()
		}

		if err != nil {
			if errors.Is(streamCtx.Err(), context.Canceled) {
				clientDisconnected = true
			} else if err != io.EOF {
				log.Printf("[WARN] Streaming read error from vendor: %v (RequestID: %s)", err, requestID)
			}
			break
		}
	}

	totalDuration := time.Since(gatewayStartTime)
	vendorDuration := time.Since(vendorStartTime)
	gatewayLatencyMs := (totalDuration - vendorDuration).Milliseconds()
	if gatewayLatencyMs < 0 {
		gatewayLatencyMs = 0
	}

	if clientDisconnected {
		log.Printf("[INFO] Client disconnected during streaming. Upstream canceled -> RequestID: %s, Duration: %dms\n",
			requestID, totalDuration.Milliseconds())
	} else {
		log.Printf("[OBSERVABILITY] Streaming Finished -> RequestID: %s, Total: %dms, Vendor: %dms, Gateway: %dms, TTFT: %dms\n",
			requestID, totalDuration.Milliseconds(), vendorDuration.Milliseconds(), gatewayLatencyMs, ttftMs)
	}

	var promptTokens, completionTokens, totalTokens int64
	if finalUsage != nil {
		promptTokens = int64(finalUsage.PromptTokens)
		completionTokens = int64(finalUsage.CompletionTokens)
		totalTokens = int64(finalUsage.TotalTokens)
	} else if !clientDisconnected {
		log.Printf("[WARN] No usage information returned from vendor for streaming request %s", requestID)
	}

	var cost float64
	if totalTokens > 0 {
		engine := p.pricingEngine
		if engine == nil {
			engine = entity.DefaultEngine()
		}
		cost, _ = engine.CalculateCost(reqObj.Model, promptTokens, completionTokens, 0, 0)
		p.recordUsage(tenantCtx, reqObj.Model, promptTokens, completionTokens, totalTokens, cost)
	}

	status := http.StatusOK
	if clientDisconnected {
		status = 499
	}
	serviceID := "unknown"
	if tenantCtx != nil && tenantCtx.ServiceID != "" {
		serviceID = tenantCtx.ServiceID
	}
	p.metrics.RecordRequest(reqObj.Model, true, status, totalDuration, serviceID)
	p.metrics.RecordTokens(reqObj.Model, promptTokens, completionTokens, totalTokens, cost, serviceID)
	return false
}

func (p *LLMProxy) tryNonStreaming(
	w http.ResponseWriter,
	r *http.Request,
	targetReq *http.Request,
	tenantCtx *entity.TenantContext,
	reqObj *entity.ChatCompletionRequest,
	adapter service.Adapter,
	gatewayStartTime time.Time,
	requestID string,
	cand *entity.EndpointConfig,
	cb *entity.CircuitBreaker,
	hasNext bool,
) bool {
	clientCtx := r.Context()
	reqCtx, cancelReq := context.WithCancel(clientCtx)
	defer cancelReq()

	targetReq = targetReq.WithContext(reqCtx)

	vendorStartTime := time.Now()
	resp, err := p.transport.RoundTrip(targetReq)
	if err != nil {
		if errors.Is(reqCtx.Err(), context.Canceled) {
			log.Printf("[INFO] Client canceled non-streaming request before response headers received. RequestID: %s", requestID)
			return false
		}
		log.Printf("[ERROR] Vendor connection error for %s (RequestID: %s): %v", cand.Name, requestID, err)
		if hasNext {
			if cb != nil {
				cb.MarkCooldown(entity.EndpointIdentifier(cand), 15*time.Second)
			}
			return true // 次の候補へフェイルオーバー
		}
		sendError(w, http.StatusBadGateway, entity.ErrorTypeVendorError, "Vendor connection error", "")
		return false
	}
	defer resp.Body.Close()

	// 429 / 503 / 504 の場合はフェイルオーバー判定
	if isThrottledOrUnavailable(resp.StatusCode) {
		cooldown := parseRetryAfter(resp.Header.Get("Retry-After"))
		if cb != nil {
			cb.MarkCooldown(entity.EndpointIdentifier(cand), cooldown)
		}
		if hasNext {
			return true // 次の候補へフェイルオーバー
		}
	}

	stopMonitor := make(chan struct{})
	defer close(stopMonitor)
	go func() {
		select {
		case <-reqCtx.Done():
			_ = resp.Body.Close()
		case <-stopMonitor:
		}
	}()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		if errors.Is(reqCtx.Err(), context.Canceled) {
			log.Printf("[INFO] Client canceled non-streaming request while reading body. RequestID: %s", requestID)
			return false
		}
		sendError(w, http.StatusInternalServerError, entity.ErrorTypeInternalError, "Failed to read vendor response", "")
		return false
	}

	vendorDuration := time.Since(vendorStartTime)
	totalDuration := time.Since(gatewayStartTime)
	gatewayLatencyMs := (totalDuration - vendorDuration).Milliseconds()
	if gatewayLatencyMs < 0 {
		gatewayLatencyMs = 0
	}

	// エラーハンドリング (4xx/5xx)
	if resp.StatusCode >= 400 {
		p.handleVendorErrorWithBody(w, resp.StatusCode, respBody)
		return false
	}

	var promptTokens, completionTokens, totalTokens int64
	if usage, _ := adapter.ExtractUsageFromResponse(respBody); usage != nil {
		promptTokens = int64(usage.PromptTokens)
		completionTokens = int64(usage.CompletionTokens)
		totalTokens = int64(usage.TotalTokens)
	} else {
		log.Printf("[WARN] No usage information returned from vendor for non-streaming request %s", requestID)
	}

	var cost float64
	if totalTokens > 0 {
		engine := p.pricingEngine
		if engine == nil {
			engine = entity.DefaultEngine()
		}
		cost, _ = engine.CalculateCost(reqObj.Model, promptTokens, completionTokens, 0, 0)
	}

	p.recordUsage(tenantCtx, reqObj.Model, promptTokens, completionTokens, totalTokens, cost)

	log.Printf("[OBSERVABILITY] Non-Streaming Finished -> RequestID: %s, Total: %dms, Vendor: %dms, Gateway: %dms, Tokens: %d, Cost: $%.6f\n",
		requestID, totalDuration.Milliseconds(), vendorDuration.Milliseconds(), gatewayLatencyMs, totalTokens, cost)

	normalizedBody, err := adapter.NormalizeResponse(resp.StatusCode, respBody)
	if err != nil {
		normalizedBody = respBody
	}

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Request-ID", requestID)
	w.WriteHeader(resp.StatusCode)
	if _, err := w.Write(normalizedBody); err != nil {
		log.Printf("[INFO] Failed to write response to client. RequestID: %s, Err: %v", requestID, err)
	}

	serviceID := "unknown"
	if tenantCtx != nil && tenantCtx.ServiceID != "" {
		serviceID = tenantCtx.ServiceID
	}
	p.metrics.RecordRequest(reqObj.Model, false, resp.StatusCode, totalDuration, serviceID)
	p.metrics.RecordTokens(reqObj.Model, promptTokens, completionTokens, totalTokens, cost, serviceID)
	return false
}

func isThrottledOrUnavailable(statusCode int) bool {
	return statusCode == http.StatusTooManyRequests ||
		statusCode == http.StatusServiceUnavailable ||
		statusCode == http.StatusGatewayTimeout
}

func parseRetryAfter(header string) time.Duration {
	if header == "" {
		return 20 * time.Second // デフォルト冷却時間 20 秒
	}
	if seconds, err := strconv.Atoi(header); err == nil && seconds > 0 {
		return time.Duration(seconds) * time.Second
	}
	return 20 * time.Second
}

func (p *LLMProxy) recordUsage(
	tenantCtx *entity.TenantContext,
	model string,
	promptTokens, completionTokens, totalTokens int64,
	cost float64,
) {
	currentMonth := entity.CurrentMonthJST()

	var serviceID, tenantID string
	if tenantCtx != nil {
		serviceID = tenantCtx.ServiceID
		tenantID = tenantCtx.TenantID
	}

	pricingVersion := "2026-09-24"
	if p.pricingEngine != nil {
		pricingVersion = p.pricingEngine.Version()
	}

	// 1 & 2. CostStore / UsageStore への非同期合算フラッシュ (有界ワーカーによる Goroutine 爆発防止)
	if (p.costStore != nil || p.usageStore != nil) && totalTokens > 0 && serviceID != "" {
		key := usageAggregateKey{
			serviceID:      serviceID,
			tenantID:       tenantID,
			month:          currentMonth,
			model:          model,
			pricingVersion: pricingVersion,
		}
		p.usageMu.Lock()
		if !p.usageClosed {
			if p.pendingUsage == nil {
				p.pendingUsage = make(map[usageAggregateKey]*usageAggregateVal)
			}
			if agg, ok := p.pendingUsage[key]; ok {
				agg.promptTokens += promptTokens
				agg.completionTokens += completionTokens
				agg.cost += cost
			} else {
				p.pendingUsage[key] = &usageAggregateVal{
					promptTokens:     promptTokens,
					completionTokens: completionTokens,
					cost:             cost,
				}
			}
			if !p.usageStarted {
				p.usageStarted = true
				p.usageDone = make(chan struct{})
				go p.usageFlushWorker()
			}
			select {
			case p.usageNotify <- struct{}{}:
			default:
			}
		}
		p.usageMu.Unlock()
	}

	// 3. UsageLogger への記録
	if p.usageLogger != nil {
		event := entity.UsageLogEvent{
			TeamID:           serviceID,
			Model:            model,
			PromptTokens:     int(promptTokens),
			CompletionTokens: int(completionTokens),
			TotalTokens:      int(totalTokens),
			Cost:             cost,
			Timestamp:        time.Now().UTC(),
		}
		if tenantCtx != nil {
			event.TenantID = tenantCtx.TenantID
			event.KeyID = tenantCtx.KeyID
			event.KeyPrefix = tenantCtx.KeyPrefix
			event.IsProxied = tenantCtx.IsProxied
			event.Environment = tenantCtx.Environment
			event.Feature = tenantCtx.Feature
			event.Tags = tenantCtx.Tags
		}
		p.usageLogger.Log(context.Background(), event)
	}
}

func (p *LLMProxy) usageFlushWorker() {
	defer close(p.usageDone)
	for {
		select {
		case <-p.usageNotify:
			p.flushPendingUsage()
		case <-p.usageStop:
			p.flushPendingUsage()
			return
		}
	}
}

func (p *LLMProxy) flushPendingUsage() {
	p.usageMu.Lock()
	if len(p.pendingUsage) == 0 {
		p.usageMu.Unlock()
		return
	}
	batch := p.pendingUsage
	p.pendingUsage = nil
	p.usageMu.Unlock()

	if len(batch) == 1 {
		for k, v := range batch {
			p.flushUsageItem(k, v)
		}
		return
	}

	const maxConcurrentFlushes = 8
	sem := make(chan struct{}, maxConcurrentFlushes)
	var wg sync.WaitGroup
	for k, v := range batch {
		sem <- struct{}{}
		wg.Add(1)
		go func(key usageAggregateKey, val *usageAggregateVal) {
			defer wg.Done()
			defer func() { <-sem }()
			p.flushUsageItem(key, val)
		}(k, v)
	}
	wg.Wait()
}

func (p *LLMProxy) flushUsageItem(k usageAggregateKey, v *usageAggregateVal) {
	if p.costStore != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := p.costStore.IncrementCost(ctx, k.serviceID, k.tenantID, k.month, v.promptTokens, v.completionTokens, v.cost); err != nil {
			log.Printf("[ERROR] Failed to increment cost in CostStore: %v", err)
		}
		cancel()
	}
	if p.usageStore != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if err := p.usageStore.RecordUsage(ctx, k.serviceID, k.tenantID, k.month, k.model, v.promptTokens, v.completionTokens, v.cost, k.pricingVersion); err != nil {
			log.Printf("[ERROR] Failed to record usage in UsageStore: %v", err)
		}
		cancel()
	}
}

func (p *LLMProxy) handleVendorError(w http.ResponseWriter, resp *http.Response) {
	body, _ := io.ReadAll(resp.Body)
	p.handleVendorErrorWithBody(w, resp.StatusCode, body)
}

func (p *LLMProxy) handleVendorErrorWithBody(w http.ResponseWriter, statusCode int, body []byte) {
	var originalCode string
	var message string = string(body)

	// ⚡ Bolt Optimization: Use a fast anonymous struct instead of unmarshaling into map[string]any
	// This avoids expensive memory allocations and recursive parsing when the vendor returns large
	// error payloads with extra metadata, significantly speeding up error handling.
	var fastErr struct {
		Error struct {
			Message string `json:"message"`
			Code    string `json:"code"`
		} `json:"error"`
	}

	if err := json.Unmarshal(body, &fastErr); err == nil {
		if fastErr.Error.Message != "" {
			message = fastErr.Error.Message
		}
		if fastErr.Error.Code != "" {
			originalCode = fastErr.Error.Code
		}
	}

	sendError(w, statusCode, entity.ErrorTypeVendorError, message, originalCode)
}

func sendError(w http.ResponseWriter, statusCode int, errType, message, vendorCode string) {
	errResp := entity.NewStandardError(statusCode, errType, message, vendorCode)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(statusCode)
	_, _ = w.Write(errResp.ToJSON())
}

// ServeMessagesForward は Anthropic Messages API 形式のリクエストを Amazon Bedrock へ劣化なしでパススルーする
func (p *LLMProxy) ServeMessagesForward(
	w http.ResponseWriter,
	r *http.Request,
	tenantCtx *entity.TenantContext,
	bodyBytes []byte,
) {
	p.metrics.IncActive()
	defer p.metrics.DecActive()

	ctx := r.Context()
	gatewayStartTime := time.Now()

	requestID := r.Header.Get("X-Request-ID")
	if requestID == "" {
		requestID = uuid.New().String()
	}
	traceParent := r.Header.Get("traceparent")

	var reqMsg entity.MessagesRequest
	if err := json.Unmarshal(bodyBytes, &reqMsg); err != nil {
		sendError(w, http.StatusBadRequest, entity.ErrorTypeInvalidRequest, "Invalid JSON in messages request: "+err.Error(), "")
		return
	}

	if reqMsg.Model == "" {
		sendError(w, http.StatusBadRequest, entity.ErrorTypeInvalidRequest, "model field is required in messages request", "")
		return
	}

	// 1. モデルエイリアス解決 (planner, rules, light, etc.)
	resolvedModel := entity.ResolveModelAlias(reqMsg.Model)

	// 2. 許可モデル制限の検証
	if tenantCtx != nil && len(tenantCtx.AllowedModels) > 0 {
		if !entity.ValidateModelAccess(tenantCtx.AllowedModels, resolvedModel) &&
			!entity.ValidateModelAccess(tenantCtx.AllowedModels, reqMsg.Model) {
			errResp := entity.NewStandardError(
				http.StatusForbidden,
				entity.ErrorTypeInvalidRequest,
				fmt.Sprintf("Model '%s' is not allowed for this API Key. Allowed models: %v", reqMsg.Model, tenantCtx.AllowedModels),
				"model_not_allowed",
			)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write(errResp.ToJSON())
			return
		}
	}

	// 3. 宛先 URL および認証
	region := p.bedrockRegion
	if region == "" {
		region = "ap-northeast-1"
	}
	apiKey := p.bedrockAPIKey
	baseEndpoint := strings.TrimRight(p.bedrockEndpoint, "/")
	if baseEndpoint == "" {
		baseEndpoint = fmt.Sprintf("https://bedrock-mantle.%s.api.aws", region)
	}

	var targetURL string
	if strings.HasSuffix(baseEndpoint, "/messages") {
		targetURL = baseEndpoint
	} else if strings.HasSuffix(baseEndpoint, "/v1") {
		targetURL = fmt.Sprintf("%s/messages", baseEndpoint)
	} else {
		targetURL = fmt.Sprintf("%s/v1/messages", baseEndpoint)
	}

	// 4. 生 JSON 内の model フィールドを解決後のモデル名に置換 (tools, thinking, messages 等は完全保持)
	forwardBody, err := entity.RewriteMessagesModel(bodyBytes, resolvedModel)
	if err != nil {
		forwardBody = bodyBytes
	}

	// 5. アップストリームリクエストの作成
	targetReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(forwardBody))
	if err != nil {
		sendError(w, http.StatusInternalServerError, entity.ErrorTypeInternalError, "Failed to create upstream request", "")
		return
	}

	targetReq.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		targetReq.Header.Set("Authorization", "Bearer "+apiKey)
		targetReq.Header.Set("x-api-key", apiKey)
	}

	// Anthropic 固有ヘッダー
	anthropicVersion := r.Header.Get("anthropic-version")
	if anthropicVersion == "" {
		anthropicVersion = "2023-06-01"
	}
	targetReq.Header.Set("anthropic-version", anthropicVersion)

	if beta := r.Header.Get("anthropic-beta"); beta != "" {
		targetReq.Header.Set("anthropic-beta", beta)
	}

	targetReq.Header.Set("X-Request-ID", requestID)
	if traceParent != "" {
		targetReq.Header.Set("traceparent", traceParent)
	}

	// クライアントからの x-* カスタムヘッダーを透過
	for k, v := range r.Header {
		if strings.HasPrefix(strings.ToLower(k), "x-") {
			targetReq.Header[k] = v
		}
	}

	// 6. 送信実行
	if reqMsg.Stream {
		p.forwardMessagesStreaming(w, r, targetReq, tenantCtx, resolvedModel, gatewayStartTime, requestID)
	} else {
		p.forwardMessagesNonStreaming(w, r, targetReq, tenantCtx, resolvedModel, gatewayStartTime, requestID)
	}
}

func (p *LLMProxy) forwardMessagesStreaming(
	w http.ResponseWriter,
	r *http.Request,
	targetReq *http.Request,
	tenantCtx *entity.TenantContext,
	model string,
	gatewayStartTime time.Time,
	requestID string,
) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		sendError(w, http.StatusInternalServerError, entity.ErrorTypeInternalError, "Streaming not supported by server", "")
		return
	}

	clientCtx := r.Context()
	streamCtx, cancelStream := context.WithCancel(clientCtx)
	defer cancelStream()

	targetReq = targetReq.WithContext(streamCtx)

	vendorStartTime := time.Now()
	resp, err := p.transport.RoundTrip(targetReq)
	if err != nil {
		if errors.Is(streamCtx.Err(), context.Canceled) {
			log.Printf("[INFO] Client canceled messages stream before headers. RequestID: %s", requestID)
			return
		}
		log.Printf("[ERROR] Bedrock connection error (RequestID: %s): %v", requestID, err)
		sendError(w, http.StatusBadGateway, entity.ErrorTypeVendorError, "Bedrock connection error", "")
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		p.handleVendorError(w, resp)
		return
	}

	stopMonitor := make(chan struct{})
	defer close(stopMonitor)
	go func() {
		select {
		case <-streamCtx.Done():
			_ = resp.Body.Close()
		case <-stopMonitor:
		}
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.Header().Set("X-Request-ID", requestID)
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	reader := bufio.NewReader(resp.Body)
	var accumUsage entity.AnthropicUsage
	var ttftRecorded bool
	var ttftMs int64
	var clientDisconnected bool

	for {
		select {
		case <-streamCtx.Done():
			clientDisconnected = true
			break
		default:
		}
		if clientDisconnected {
			break
		}

		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			if !ttftRecorded {
				ttftMs = time.Since(vendorStartTime).Milliseconds()
				ttftRecorded = true
				p.metrics.RecordTTFT(model, time.Since(vendorStartTime))
			}

			// Anthropic SSE から usage を抽出
			_, _ = entity.ExtractAnthropicStreamUsage(line, &accumUsage)

			// クライアントへチャンクを無劣化で即時転送
			if _, writeErr := w.Write(line); writeErr != nil {
				log.Printf("[INFO] Client disconnected during messages streaming (RequestID: %s): %v", requestID, writeErr)
				clientDisconnected = true
				cancelStream()
				break
			}
			flusher.Flush()
		}

		if err != nil {
			if errors.Is(streamCtx.Err(), context.Canceled) {
				clientDisconnected = true
			} else if err != io.EOF {
				log.Printf("[WARN] Bedrock messages streaming read error: %v (RequestID: %s)", err, requestID)
			}
			break
		}
	}

	totalDuration := time.Since(gatewayStartTime)
	vendorDuration := time.Since(vendorStartTime)
	gatewayLatencyMs := (totalDuration - vendorDuration).Milliseconds()
	if gatewayLatencyMs < 0 {
		gatewayLatencyMs = 0
	}

	totalTokens := accumUsage.TotalTokens()
	promptTokens := int64(accumUsage.InputTokens + accumUsage.CacheReadInputTokens + accumUsage.CacheCreationInputTokens)
	completionTokens := int64(accumUsage.OutputTokens)

	var cost float64
	engine := p.pricingEngine
	if engine == nil {
		engine = entity.DefaultEngine()
	}
	cost, _ = engine.CalculateAnthropicCost(model, &accumUsage)

	if totalTokens > 0 {
		p.recordUsage(tenantCtx, model, promptTokens, completionTokens, totalTokens, cost)
	}

	log.Printf("[OBSERVABILITY] Messages Streaming Finished -> RequestID: %s, Total: %dms, Vendor: %dms, Gateway: %dms, TTFT: %dms, Tokens: %d, Cost: $%.6f\n",
		requestID, totalDuration.Milliseconds(), vendorDuration.Milliseconds(), gatewayLatencyMs, ttftMs, totalTokens, cost)

	status := http.StatusOK
	if clientDisconnected {
		status = 499
	}
	serviceID := "unknown"
	if tenantCtx != nil && tenantCtx.ServiceID != "" {
		serviceID = tenantCtx.ServiceID
	}
	p.metrics.RecordRequest(model, true, status, totalDuration, serviceID)
	p.metrics.RecordTokens(model, promptTokens, completionTokens, totalTokens, cost, serviceID)
}

func (p *LLMProxy) forwardMessagesNonStreaming(
	w http.ResponseWriter,
	r *http.Request,
	targetReq *http.Request,
	tenantCtx *entity.TenantContext,
	model string,
	gatewayStartTime time.Time,
	requestID string,
) {
	clientCtx := r.Context()
	reqCtx, cancelReq := context.WithCancel(clientCtx)
	defer cancelReq()

	targetReq = targetReq.WithContext(reqCtx)

	vendorStartTime := time.Now()
	resp, err := p.transport.RoundTrip(targetReq)
	if err != nil {
		if errors.Is(reqCtx.Err(), context.Canceled) {
			log.Printf("[INFO] Client canceled messages request before headers. RequestID: %s", requestID)
			return
		}
		log.Printf("[ERROR] Bedrock connection error (RequestID: %s): %v", requestID, err)
		sendError(w, http.StatusBadGateway, entity.ErrorTypeVendorError, "Bedrock connection error", "")
		return
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		sendError(w, http.StatusInternalServerError, entity.ErrorTypeInternalError, "Failed to read Bedrock response", "")
		return
	}

	vendorDuration := time.Since(vendorStartTime)
	totalDuration := time.Since(gatewayStartTime)
	gatewayLatencyMs := (totalDuration - vendorDuration).Milliseconds()
	if gatewayLatencyMs < 0 {
		gatewayLatencyMs = 0
	}

	if resp.StatusCode >= 400 {
		p.handleVendorErrorWithBody(w, resp.StatusCode, respBody)
		return
	}

	var msgResp entity.MessagesResponse
	var totalTokens, promptTokens, completionTokens int64
	var cost float64
	if err := json.Unmarshal(respBody, &msgResp); err == nil {
		totalTokens = msgResp.Usage.TotalTokens()
		promptTokens = int64(msgResp.Usage.InputTokens + msgResp.Usage.CacheReadInputTokens + msgResp.Usage.CacheCreationInputTokens)
		completionTokens = int64(msgResp.Usage.OutputTokens)

		engine := p.pricingEngine
		if engine == nil {
			engine = entity.DefaultEngine()
		}
		cost, _ = engine.CalculateAnthropicCost(model, &msgResp.Usage)

		if totalTokens > 0 {
			p.recordUsage(tenantCtx, model, promptTokens, completionTokens, totalTokens, cost)
		}
	} else {
		log.Printf("[WARN] Failed to parse messages response JSON for usage extraction: %v", err)
	}

	log.Printf("[OBSERVABILITY] Messages Non-Streaming Finished -> RequestID: %s, Total: %dms, Vendor: %dms, Gateway: %dms, Tokens: %d, Cost: $%.6f\n",
		requestID, totalDuration.Milliseconds(), vendorDuration.Milliseconds(), gatewayLatencyMs, totalTokens, cost)

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Request-ID", requestID)
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(respBody)

	serviceID := "unknown"
	if tenantCtx != nil && tenantCtx.ServiceID != "" {
		serviceID = tenantCtx.ServiceID
	}
	p.metrics.RecordRequest(model, false, resp.StatusCode, totalDuration, serviceID)
	p.metrics.RecordTokens(model, promptTokens, completionTokens, totalTokens, cost, serviceID)
}

// ServeEmbeddingsForward は Embeddings API リクエストをプロバイダへ転送し、予算ガード・ログ制御・リージョン制御を実行する (K-4 / ADR-04)
func (p *LLMProxy) ServeEmbeddingsForward(
	w http.ResponseWriter,
	r *http.Request,
	tenantCtx *entity.TenantContext,
	bodyBytes []byte,
) {
	p.metrics.IncActive()
	defer p.metrics.DecActive()

	ctx := r.Context()
	gatewayStartTime := time.Now()

	requestID := r.Header.Get("X-Request-ID")
	if requestID == "" {
		requestID = uuid.New().String()
	}
	traceParent := r.Header.Get("traceparent")

	var req entity.EmbeddingRequest
	if err := json.Unmarshal(bodyBytes, &req); err != nil {
		sendError(w, http.StatusBadRequest, entity.ErrorTypeInvalidRequest, "Invalid JSON in embedding request: "+err.Error(), "")
		return
	}

	if req.Model == "" {
		sendError(w, http.StatusBadRequest, entity.ErrorTypeInvalidRequest, "model field is required in embedding request", "")
		return
	}

	// 1. モデルエイリアス解決
	resolvedModel := entity.ResolveModelAlias(req.Model)

	// 2. 許可モデル制限の検証
	if tenantCtx != nil && len(tenantCtx.AllowedModels) > 0 {
		if !entity.ValidateModelAccess(tenantCtx.AllowedModels, resolvedModel) &&
			!entity.ValidateModelAccess(tenantCtx.AllowedModels, req.Model) {
			errResp := entity.NewStandardError(
				http.StatusForbidden,
				entity.ErrorTypeInvalidRequest,
				fmt.Sprintf("Model '%s' is not allowed for this API Key. Allowed models: %v", req.Model, tenantCtx.AllowedModels),
				"model_not_allowed",
			)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write(errResp.ToJSON())
			return
		}
	}

	// 3. リージョン制御 (Data Residency)
	dataResidency := ""
	if tenantCtx != nil && tenantCtx.DataResidency != "" {
		dataResidency = tenantCtx.DataResidency
	} else if r != nil {
		dataResidency = r.Header.Get("X-Data-Residency")
	}

	// 4. 候補エンドポイントの解決 (ルーターがある場合は優先)
	var candidates []entity.EndpointConfig
	if p.router != nil {
		candidates = p.router.ResolveCandidates(resolvedModel, dataResidency)
	}

	// 候補が未定義の場合のフォールバックプール構築
	if len(candidates) == 0 {
		cand := entity.EndpointConfig{
			Name:          "azure-embeddings-fallback",
			Provider:      "azure",
			URL:           p.azureEndpoint,
			Key:           p.azureAPIKey,
			APIVersion:    p.azureAPIVersion,
			DataResidency: "global",
			Priority:      1,
		}
		if strings.EqualFold(dataResidency, "japan") && p.azureEndpointJapan != "" {
			cand.URL = p.azureEndpointJapan
			cand.DataResidency = "japan"
			cand.Region = "japaneast"
		}
		candidates = append(candidates, cand)
	}

	// 5. 候補エンドポイント順次試行（フェイルオーバー）
	for i, cand := range candidates {
		targetReq, err := p.buildEmbeddingsRequest(ctx, &req, r, bodyBytes, resolvedModel, &cand, dataResidency)
		if err != nil {
			log.Printf("[WARN] Failed to prepare embeddings request for %s: %v", cand.Name, err)
			continue
		}
		if targetReq == nil {
			continue
		}

		targetReq.Header.Set("X-Request-ID", requestID)
		if traceParent != "" {
			targetReq.Header.Set("traceparent", traceParent)
		}

		hasNext := i < len(candidates)-1
		retryNext := p.tryEmbeddings(w, r, targetReq, tenantCtx, resolvedModel, gatewayStartTime, requestID, &cand, hasNext)
		if !retryNext {
			return
		}
	}

	sendError(w, http.StatusServiceUnavailable, entity.ErrorTypeVendorError, "All upstream embedding candidates failed or are unavailable", "")
}

func (p *LLMProxy) buildEmbeddingsRequest(
	ctx context.Context,
	req *entity.EmbeddingRequest,
	httpReq *http.Request,
	bodyBytes []byte,
	resolvedModel string,
	cand *entity.EndpointConfig,
	dataResidency string,
) (*http.Request, error) {
	baseEndpoint := p.azureEndpoint
	apiKey := p.azureAPIKey
	apiVersion := p.azureAPIVersion
	if apiVersion == "" {
		apiVersion = "2024-02-15-preview"
	}

	if cand != nil {
		if cand.URL != "" {
			baseEndpoint = cand.URL
		}
		if key := cand.GetResolvedKey(); key != "" {
			apiKey = key
		}
		if cand.APIVersion != "" {
			apiVersion = cand.APIVersion
		}
	}

	if strings.EqualFold(dataResidency, "japan") && p.azureEndpointJapan != "" && (cand == nil || cand.DataResidency != "japan") {
		baseEndpoint = p.azureEndpointJapan
	}

	cleanBase := strings.TrimRight(baseEndpoint, "/")
	if cleanBase == "" {
		return nil, fmt.Errorf("no upstream endpoint configured for embeddings")
	}

	deploymentID := strings.TrimPrefix(resolvedModel, "azure/")
	deploymentID = strings.TrimPrefix(deploymentID, "openai/")

	var targetURL string
	if strings.HasSuffix(cleanBase, "/openai/v1") || strings.HasSuffix(cleanBase, "/v1") {
		targetURL = fmt.Sprintf("%s/embeddings", cleanBase)
	} else if strings.Contains(cleanBase, "/openai/deployments/") {
		if !strings.Contains(cleanBase, "api-version=") {
			targetURL = fmt.Sprintf("%s?api-version=%s", cleanBase, apiVersion)
		} else {
			targetURL = cleanBase
		}
	} else if strings.HasSuffix(cleanBase, "/embeddings") {
		targetURL = cleanBase
	} else {
		cleanRoot := strings.TrimSuffix(cleanBase, "/openai")
		targetURL = fmt.Sprintf("%s/openai/deployments/%s/embeddings?api-version=%s", cleanRoot, deploymentID, apiVersion)
	}

	// 生 JSON 内の model フィールドを置換
	forwardBody, err := entity.RewriteMessagesModel(bodyBytes, deploymentID)
	if err != nil {
		forwardBody = bodyBytes
	}

	newReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(forwardBody))
	if err != nil {
		return nil, err
	}

	newReq.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		newReq.Header.Set("api-key", apiKey)
		newReq.Header.Set("Authorization", "Bearer "+apiKey)
	}

	for k, v := range httpReq.Header {
		if strings.HasPrefix(strings.ToLower(k), "x-") {
			newReq.Header[k] = v
		}
	}

	return newReq, nil
}

func (p *LLMProxy) tryEmbeddings(
	w http.ResponseWriter,
	r *http.Request,
	targetReq *http.Request,
	tenantCtx *entity.TenantContext,
	model string,
	gatewayStartTime time.Time,
	requestID string,
	cand *entity.EndpointConfig,
	hasNext bool,
) bool {
	clientCtx := r.Context()
	reqCtx, cancelReq := context.WithCancel(clientCtx)
	defer cancelReq()

	targetReq = targetReq.WithContext(reqCtx)

	vendorStartTime := time.Now()
	resp, err := p.transport.RoundTrip(targetReq)
	if err != nil {
		if errors.Is(reqCtx.Err(), context.Canceled) {
			log.Printf("[INFO] Client canceled embeddings request before headers. RequestID: %s", requestID)
			return false
		}
		log.Printf("[ERROR] Vendor connection error for embeddings %s (RequestID: %s): %v", cand.Name, requestID, err)
		if hasNext {
			return true
		}
		sendError(w, http.StatusBadGateway, entity.ErrorTypeVendorError, "Vendor connection error", "")
		return false
	}
	defer resp.Body.Close()

	if isThrottledOrUnavailable(resp.StatusCode) && hasNext {
		return true
	}

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		sendError(w, http.StatusInternalServerError, entity.ErrorTypeInternalError, "Failed to read vendor embedding response", "")
		return false
	}

	vendorDuration := time.Since(vendorStartTime)
	totalDuration := time.Since(gatewayStartTime)
	gatewayLatencyMs := (totalDuration - vendorDuration).Milliseconds()
	if gatewayLatencyMs < 0 {
		gatewayLatencyMs = 0
	}

	if resp.StatusCode >= 400 {
		p.handleVendorErrorWithBody(w, resp.StatusCode, respBody)
		return false
	}

	var embResp entity.EmbeddingResponse
	var totalTokens, promptTokens int64
	var cost float64
	if err := json.Unmarshal(respBody, &embResp); err == nil {
		promptTokens = int64(embResp.Usage.PromptTokens)
		totalTokens = int64(embResp.Usage.TotalTokens)
		if totalTokens == 0 && promptTokens > 0 {
			totalTokens = promptTokens
		}

		engine := p.pricingEngine
		if engine == nil {
			engine = entity.DefaultEngine()
		}
		cost, _ = engine.CalculateCost(model, totalTokens, 0, 0, 0)

		if totalTokens > 0 {
			p.recordUsage(tenantCtx, model, promptTokens, 0, totalTokens, cost)
		}
	} else {
		log.Printf("[WARN] Failed to parse embeddings response JSON for usage extraction: %v", err)
	}

	// K-6: 本文（input や embedding ベクトル）は一切出力せず、メタデータのみをログ記録
	log.Printf("[OBSERVABILITY] Embeddings Finished -> RequestID: %s, Total: %dms, Vendor: %dms, Gateway: %dms, Tokens: %d, Cost: $%.6f\n",
		requestID, totalDuration.Milliseconds(), vendorDuration.Milliseconds(), gatewayLatencyMs, totalTokens, cost)

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Request-ID", requestID)
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(respBody)

	serviceID := "unknown"
	if tenantCtx != nil && tenantCtx.ServiceID != "" {
		serviceID = tenantCtx.ServiceID
	}
	p.metrics.RecordRequest(model, false, resp.StatusCode, totalDuration, serviceID)
	p.metrics.RecordTokens(model, promptTokens, 0, totalTokens, cost, serviceID)
	return false
}
