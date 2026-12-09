package proxy

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kanmon-hq/kura/internal/domain/entity"
)

type mockCostUsageStore struct {
	mu           sync.Mutex
	totalTokens  int64
	totalCost    float64
	recordedArgs []string
}

func (m *mockCostUsageStore) IncrementCost(ctx context.Context, serviceID, tenantID, month string, promptTokens, completionTokens int64, cost float64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.totalTokens += promptTokens + completionTokens
	m.totalCost += cost
	m.recordedArgs = append(m.recordedArgs, fmt.Sprintf("%s:%s tokens=%d cost=%.6f", serviceID, tenantID, promptTokens+completionTokens, cost))
	return nil
}

func (m *mockCostUsageStore) GetServiceCost(ctx context.Context, serviceID, month string) (float64, int64, error) {
	return 0, 0, nil
}
func (m *mockCostUsageStore) GetTenantCost(ctx context.Context, serviceID, tenantID, month string) (float64, int64, error) {
	return 0, 0, nil
}
func (m *mockCostUsageStore) ResetCost(ctx context.Context, serviceID, tenantID, month string, cost float64, tokens int64) error {
	return nil
}
func (m *mockCostUsageStore) SetServiceLimit(ctx context.Context, serviceID string, costLimit float64, billingType string) error {
	return nil
}
func (m *mockCostUsageStore) SetTenantLimit(ctx context.Context, serviceID, tenantID string, costLimit float64, billingType string) error {
	return nil
}
func (m *mockCostUsageStore) GetServiceConfig(ctx context.Context, serviceID string) (*entity.ServiceConfig, error) {
	return nil, nil
}
func (m *mockCostUsageStore) GetTenantConfig(ctx context.Context, serviceID, tenantID string) (*entity.TenantConfig, error) {
	return nil, nil
}
func (m *mockCostUsageStore) DeleteTenantData(ctx context.Context, serviceID, tenantID string) error {
	return nil
}
func (m *mockCostUsageStore) DeleteServiceData(ctx context.Context, serviceID string) error {
	return nil
}
func (m *mockCostUsageStore) ListServices(ctx context.Context) ([]*entity.ServiceSummary, error) {
	return nil, nil
}
func (m *mockCostUsageStore) ListTenants(ctx context.Context, serviceID string) ([]*entity.TenantSummary, error) {
	return nil, nil
}
func (m *mockCostUsageStore) Ping(ctx context.Context) error {
	return nil
}

func TestLLMProxy_ServeMessagesForward_NonStreaming(t *testing.T) {
	mockStore := &mockCostUsageStore{}
	pricingEngine := entity.DefaultEngine()

	var receivedModel string
	var receivedAuthHeader string
	var receivedAnthropicVersion string

	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedAuthHeader = r.Header.Get("Authorization")
		receivedAnthropicVersion = r.Header.Get("anthropic-version")

		bodyBytes, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(bodyBytes, &parsed)
		if m, ok := parsed["model"].(string); ok {
			receivedModel = m
		}

		resp := entity.MessagesResponse{
			ID:    "msg_test123",
			Type:  "message",
			Role:  "assistant",
			Model: receivedModel,
			Usage: entity.AnthropicUsage{
				InputTokens:              100000, // $0.30
				OutputTokens:             20000,  // $0.30
				CacheReadInputTokens:     500000, // $0.15
				CacheCreationInputTokens: 200000, // $0.75
			},
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer mockServer.Close()

	proxy := NewLLMProxy(nil, mockStore, nil, pricingEngine)
	proxy.SetBedrockConfig("ap-northeast-1", mockServer.URL, "test-bedrock-key")

	reqBody := `{
		"model": "planner",
		"messages": [{"role": "user", "content": "Hello Bedrock"}],
		"max_tokens": 1024,
		"tools": [{"name": "calculator"}]
	}`

	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(reqBody))
	req.Header.Set("X-Request-ID", "req-msg-001")
	req.Header.Set("anthropic-version", "2023-06-01")
	rec := httptest.NewRecorder()

	tenantCtx := &entity.TenantContext{
		ServiceID: "svc-alpha",
		TenantID:  "tenant-beta",
	}

	proxy.ServeMessagesForward(rec, req, tenantCtx, []byte(reqBody))

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d. Body: %s", rec.Code, rec.Body.String())
	}

	// 1. モデルエイリアス解決の検証 (planner -> global.anthropic.claude-3-7-sonnet-20250219-v1:0)
	expectedModel := "global.anthropic.claude-3-7-sonnet-20250219-v1:0"
	if receivedModel != expectedModel {
		t.Errorf("expected receivedModel %s, got %s", expectedModel, receivedModel)
	}

	// 2. ヘッダーの検証
	if receivedAuthHeader != "Bearer test-bedrock-key" {
		t.Errorf("expected Authorization Bearer test-bedrock-key, got %s", receivedAuthHeader)
	}
	if receivedAnthropicVersion != "2023-06-01" {
		t.Errorf("expected anthropic-version 2023-06-01, got %s", receivedAnthropicVersion)
	}

	// 3. コストおよび使用量の非同期集計完了を待機
	time.Sleep(50 * time.Millisecond)
	mockStore.mu.Lock()
	cost := mockStore.totalCost
	mockStore.mu.Unlock()

	// 期待コスト = 0.30 + 0.30 + 0.15 + 0.75 = 1.50
	if cost < 1.49 || cost > 1.51 {
		t.Errorf("expected total cost ~1.50, got %f", cost)
	}
}

func TestLLMProxy_ServeMessagesForward_Streaming(t *testing.T) {
	mockStore := &mockCostUsageStore{}
	pricingEngine := entity.DefaultEngine()

	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		flusher := w.(http.Flusher)

		// 1. message_start
		_, _ = w.Write([]byte("event: message_start\n"))
		_, _ = w.Write([]byte(`data: {"type":"message_start","message":{"id":"msg_stream","model":"global.anthropic.claude-3-5-sonnet-20241022-v2:0","usage":{"input_tokens":50000,"output_tokens":1,"cache_creation_input_tokens":0,"cache_read_input_tokens":100000}}}` + "\n\n"))
		flusher.Flush()

		// 2. content_block_delta
		_, _ = w.Write([]byte("event: content_block_delta\n"))
		_, _ = w.Write([]byte(`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Streaming from Claude"}}` + "\n\n"))
		flusher.Flush()

		// 3. message_delta
		_, _ = w.Write([]byte("event: message_delta\n"))
		_, _ = w.Write([]byte(`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":10000}}` + "\n\n"))
		flusher.Flush()

		// 4. message_stop
		_, _ = w.Write([]byte("event: message_stop\n"))
		_, _ = w.Write([]byte(`data: {"type":"message_stop"}` + "\n\n"))
		flusher.Flush()
	}))
	defer mockServer.Close()

	proxy := NewLLMProxy(nil, mockStore, nil, pricingEngine)
	proxy.SetBedrockConfig("ap-northeast-1", mockServer.URL, "key-streaming")

	reqBody := `{
		"model": "rules",
		"messages": [{"role": "user", "content": "Stream please"}],
		"stream": true
	}`

	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(reqBody))
	req.Header.Set("X-Request-ID", "req-msg-stream")
	rec := httptest.NewRecorder()

	tenantCtx := &entity.TenantContext{
		ServiceID: "svc-alpha",
		TenantID:  "tenant-stream",
	}

	proxy.ServeMessagesForward(rec, req, tenantCtx, []byte(reqBody))

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d. Body: %s", rec.Code, rec.Body.String())
	}

	bodyStr := rec.Body.String()
	if !strings.Contains(bodyStr, "Streaming from Claude") {
		t.Errorf("expected streamed text in response, got: %s", bodyStr)
	}

	time.Sleep(50 * time.Millisecond)
	mockStore.mu.Lock()
	tokens := mockStore.totalTokens
	cost := mockStore.totalCost
	mockStore.mu.Unlock()

	// rules -> Claude 3.5 Sonnet v2: Input $3.00, Output $15.00, Cached $0.30
	// input: 50,000 ($0.15), cached: 100,000 ($0.03), output: 10,000 ($0.15)
	// total cost = 0.15 + 0.03 + 0.15 = 0.33
	// tokens = 50,000 + 100,000 + 10,000 = 160,000
	if tokens != 160000 {
		t.Errorf("expected 160000 total tokens, got %d", tokens)
	}
	if cost < 0.329 || cost > 0.331 {
		t.Errorf("expected cost ~0.33, got %f", cost)
	}
}
