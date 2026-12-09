package proxy

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kanmon-hq/kura/internal/domain/entity"
)

func TestLLMProxy_ServeEmbeddingsForward(t *testing.T) {
	mockStore := &mockCostUsageStore{}
	pricingEngine := entity.DefaultEngine()

	var receivedModel string
	var receivedAuthHeader string
	var receivedURL string

	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedAuthHeader = r.Header.Get("api-key")
		receivedURL = r.URL.String()

		bodyBytes, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(bodyBytes, &parsed)
		if m, ok := parsed["model"].(string); ok {
			receivedModel = m
		}

		resp := entity.EmbeddingResponse{
			Object: "list",
			Data: []entity.EmbeddingData{
				{
					Object:    "embedding",
					Index:     0,
					Embedding: []float64{0.123, -0.456, 0.789},
				},
			},
			Model: receivedModel,
			Usage: entity.EmbeddingUsage{
				PromptTokens: 1000,
				TotalTokens:  1000,
			},
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer mockServer.Close()

	proxy := NewLLMProxy(nil, mockStore, nil, pricingEngine)
	proxy.SetAzureConfig(mockServer.URL, "test-azure-key", "2024-02-15-preview", "")

	reqBody := `{
		"model": "text-embedding-3-small",
		"input": "This is a test document to embed."
	}`

	req := httptest.NewRequest(http.MethodPost, "/v1/embeddings", strings.NewReader(reqBody))
	req.Header.Set("X-Request-ID", "req-emb-001")
	rec := httptest.NewRecorder()

	tenantCtx := &entity.TenantContext{
		ServiceID: "svc-alpha",
		TenantID:  "tenant-beta",
	}

	proxy.ServeEmbeddingsForward(rec, req, tenantCtx, []byte(reqBody))

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d. Body: %s", rec.Code, rec.Body.String())
	}

	// 1. モデル名の検証
	if receivedModel != "text-embedding-3-small" {
		t.Errorf("expected receivedModel text-embedding-3-small, got %s", receivedModel)
	}

	// 2. ヘッダーおよびURLの検証
	if receivedAuthHeader != "test-azure-key" {
		t.Errorf("expected api-key test-azure-key, got %s", receivedAuthHeader)
	}
	if !strings.Contains(receivedURL, "deployments/text-embedding-3-small/embeddings") {
		t.Errorf("expected URL to contain deployment path, got %s", receivedURL)
	}

	// 3. レスポンスの検証
	var embResp entity.EmbeddingResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &embResp); err != nil {
		t.Fatalf("failed to unmarshal response: %v", err)
	}
	if len(embResp.Data) != 1 || len(embResp.Data[0].Embedding) != 3 {
		t.Errorf("unexpected embedding data: %+v", embResp.Data)
	}

	// 4. 使用量・コスト集計の検証
	// text-embedding-3-small: 1,000 tokens * $0.02 / 1M = $0.000020
	time.Sleep(50 * time.Millisecond)
	mockStore.mu.Lock()
	tokens := mockStore.totalTokens
	cost := mockStore.totalCost
	mockStore.mu.Unlock()

	if tokens != 1000 {
		t.Errorf("expected 1000 tokens, got %d", tokens)
	}
	if cost < 0.000019 || cost > 0.000021 {
		t.Errorf("expected cost ~0.000020, got %f", cost)
	}
}

func TestLLMProxy_ServeEmbeddingsForward_JapanResidency(t *testing.T) {
	mockStore := &mockCostUsageStore{}
	pricingEngine := entity.DefaultEngine()

	var receivedOnJapanServer bool

	japanServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		receivedOnJapanServer = true
		resp := entity.EmbeddingResponse{
			Object: "list",
			Data: []entity.EmbeddingData{
				{Object: "embedding", Index: 0, Embedding: []float64{0.1}},
			},
			Model: "text-embedding-3-small",
			Usage: entity.EmbeddingUsage{PromptTokens: 10, TotalTokens: 10},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer japanServer.Close()

	globalServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("request should NOT go to globalServer when DataResidency is japan")
	}))
	defer globalServer.Close()

	proxy := NewLLMProxy(nil, mockStore, nil, pricingEngine)
	proxy.SetAzureConfig(globalServer.URL, "key-global", "2024-02-15-preview", japanServer.URL)

	reqBody := `{"model":"text-embedding-3-small","input":"Japan data residency test"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/embeddings", strings.NewReader(reqBody))
	req.Header.Set("X-Data-Residency", "japan")
	rec := httptest.NewRecorder()

	tenantCtx := &entity.TenantContext{
		ServiceID:     "svc-alpha",
		TenantID:      "tenant-beta",
		DataResidency: "japan",
	}

	proxy.ServeEmbeddingsForward(rec, req, tenantCtx, []byte(reqBody))

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d. Body: %s", rec.Code, rec.Body.String())
	}
	if !receivedOnJapanServer {
		t.Errorf("expected request to be routed to japanServer")
	}
}
