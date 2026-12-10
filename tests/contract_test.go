package tests

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	delivery "github.com/kanmon-hq/kura/internal/delivery/http"
	"github.com/kanmon-hq/kura/internal/domain/entity"
	"github.com/kanmon-hq/kura/internal/infrastructure/adapter"
	"github.com/kanmon-hq/kura/internal/infrastructure/config"
	"github.com/kanmon-hq/kura/internal/infrastructure/memory"
	"github.com/kanmon-hq/kura/internal/infrastructure/proxy"
	"github.com/kanmon-hq/kura/internal/usecase"
)

const (
	currentSecret  = "gw_secret_current_v2_202610"
	previousSecret = "gw_secret_previous_v1_202609"
	adminMasterKey = "adm_master_key_secret_12345"
)

// setupContractTestServer は自己完結型のインメモリストアとモック上流を用いた契約テスト用サーバーを初期化する
func setupContractTestServer(t *testing.T, mockUpstreamURL string) (*httptest.Server, *memory.MemoryStore) {
	t.Helper()

	store := memory.NewMemoryStore()
	pricingEngine := entity.DefaultEngine()

	llmProxy := proxy.NewLLMProxy(nil, store, store, pricingEngine)
	llmProxy.SetAzureConfig(mockUpstreamURL, "mock-azure-key", "2024-02-15-preview", "")
	llmProxy.SetBedrockConfig("ap-northeast-1", mockUpstreamURL, "mock-bedrock-key")

	mockCfg := &config.Config{
		AzureOpenAIEndpoint: mockUpstreamURL,
		AzureOpenAIAPIKey:   "mock-azure-key",
		AzureAPIVersion:     "2024-02-15-preview",
	}
	openAIAdapter := adapter.NewOpenAIAdapter(mockCfg)

	routingCfg := &entity.RoutingConfig{
		Default: []entity.EndpointConfig{
			{
				Name:          "azure-default",
				Provider:      "azure",
				URL:           mockUpstreamURL,
				Key:           "mock-azure-key",
				DataResidency: "global",
				Priority:      1,
			},
		},
	}
	router := entity.NewRouter(routingCfg, entity.NewCircuitBreaker())
	llmProxy.SetRouter(router)

	authUC := usecase.NewAuthUseCase(store, store)
	adminUC := usecase.NewAdminUseCase(store, store)
	chatUC := usecase.NewChatUseCase(openAIAdapter, llmProxy)
	chatUC.SetRouter(router)
	chatUC.RegisterProviderAdapter("azure", openAIAdapter)
	chatUC.RegisterProviderAdapter("openai", openAIAdapter)

	gwAuthConfig := delivery.GatewayAuthConfig{
		SharedSecret:         currentSecret,
		SharedSecretPrevious: previousSecret,
		HeaderName:           "X-Gateway-Secret",
		InsecureNoAuth:       false,
	}
	authMiddleware := delivery.NewAuthMiddleware(authUC, gwAuthConfig)

	handler := delivery.NewHandler(chatUC, nil, store, store, authUC)
	adminHandler := delivery.NewAdminHandler(adminUC, nil, adminMasterKey)

	mux := http.NewServeMux()
	delivery.SetupHumaAPI(mux, handler, authMiddleware, adminHandler, "/docs", "/openapi")

	ts := httptest.NewServer(mux)
	return ts, store
}

// TestContract_SecurityAndMultiTenant (要件 C-5)
// Kura と API Gateway (Tollgate / Kong 等) 間、およびマルチテナント・データ分離の契約を包括検証する
func TestContract_SecurityAndMultiTenant(t *testing.T) {
	ctx := context.Background()

	var lastReceivedHeaders http.Header
	mockUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastReceivedHeaders = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{
			"id": "chatcmpl-contract-1",
			"object": "chat.completion",
			"created": 1712000000,
			"model": "gpt-4o",
			"choices": [{"index":0,"message":{"role":"assistant","content":"contract-ok"},"finish_reason":"stop"}],
			"usage": {"prompt_tokens":10,"completion_tokens":20,"total_tokens":30}
		}`))
	}))
	defer mockUpstream.Close()

	ts, store := setupContractTestServer(t, mockUpstream.URL)
	defer ts.Close()

	client := ts.Client()
	reqBody := `{"model":"gpt-4o","messages":[{"role":"user","content":"hello contract"}]}`

	// ─── シナリオ 1: 共有シークレット不一致の拒否 (401 Unauthorized - C-5) ───
	t.Run("Scenario 1: Shared Secret mismatch rejected with 401 Unauthorized (C-5)", func(t *testing.T) {
		// 1-1: ヘッダー欠落
		req1, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/chat/completions", bytes.NewReader([]byte(reqBody)))
		req1.Header.Set("Content-Type", "application/json")
		req1.Header.Set("X-Service-ID", "svc-1")
		req1.Header.Set("X-Tenant-ID", "tenant-1")

		resp1, err := client.Do(req1)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		defer resp1.Body.Close()
		if resp1.StatusCode != http.StatusUnauthorized {
			t.Errorf("expected 401 for missing gateway secret, got %d", resp1.StatusCode)
		}

		// 1-2: 不正なシークレット
		req2, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/chat/completions", bytes.NewReader([]byte(reqBody)))
		req2.Header.Set("Content-Type", "application/json")
		req2.Header.Set("X-Gateway-Secret", "invalid_attacker_secret")
		req2.Header.Set("X-Service-ID", "svc-1")
		req2.Header.Set("X-Tenant-ID", "tenant-1")

		resp2, err := client.Do(req2)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		defer resp2.Body.Close()
		if resp2.StatusCode != http.StatusUnauthorized {
			t.Errorf("expected 401 for invalid gateway secret, got %d", resp2.StatusCode)
		}
	})

	// ─── シナリオ 2: ゼロダウンタイムシークレットローテーション新旧併用 (CURRENT / PREVIOUS) (C-5) ───
	t.Run("Scenario 2: Zero-downtime secret rotation dual-validity (T-1, C-5)", func(t *testing.T) {
		// 2-1: CURRENT シークレットでのアクセス -> 200 OK
		reqCur, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/chat/completions", bytes.NewReader([]byte(reqBody)))
		reqCur.Header.Set("Content-Type", "application/json")
		reqCur.Header.Set("X-Gateway-Secret", currentSecret)
		reqCur.Header.Set("X-Service-ID", "svc-rot")
		reqCur.Header.Set("X-Tenant-ID", "tenant-rot")

		respCur, err := client.Do(reqCur)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		defer respCur.Body.Close()
		if respCur.StatusCode != http.StatusOK {
			t.Errorf("expected 200 for current secret, got %d", respCur.StatusCode)
		}

		// 2-2: PREVIOUS シークレットでのアクセス -> 200 OK (移行期間の猶予)
		reqPrev, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/chat/completions", bytes.NewReader([]byte(reqBody)))
		reqPrev.Header.Set("Content-Type", "application/json")
		reqPrev.Header.Set("X-Gateway-Secret", previousSecret)
		reqPrev.Header.Set("X-Service-ID", "svc-rot")
		reqPrev.Header.Set("X-Tenant-ID", "tenant-rot")

		respPrev, err := client.Do(reqPrev)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		defer respPrev.Body.Close()
		if respPrev.StatusCode != http.StatusOK {
			t.Errorf("expected 200 for previous secret during rotation, got %d", respPrev.StatusCode)
		}
	})

	// ─── シナリオ 3: ヘッダー信頼・コンテキスト解決・Request ID 透過 (C-3, C-5) ───
	t.Run("Scenario 3: Header trust, trace ID pass-through and context propagation (C-3, C-5)", func(t *testing.T) {
		_ = store.SetTenantLimit(ctx, "svc-trust", "tenant-corp-a", 50.0, "capped")

		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/chat/completions", bytes.NewReader([]byte(reqBody)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Gateway-Secret", currentSecret)
		req.Header.Set("X-Service-ID", "svc-trust")
		req.Header.Set("X-Tenant-ID", "tenant-corp-a")
		req.Header.Set("X-Request-ID", "req-trace-uuid-12345")

		resp, err := client.Do(req)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			t.Fatalf("expected 200 OK, got %d", resp.StatusCode)
		}

		// レスポンスヘッダーの信頼性検証
		if resp.Header.Get("X-Billing-Type") != "capped" {
			t.Errorf("expected X-Billing-Type capped, got %s", resp.Header.Get("X-Billing-Type"))
		}
		if resp.Header.Get("X-Request-ID") != "req-trace-uuid-12345" {
			t.Errorf("expected X-Request-ID req-trace-uuid-12345, got %s", resp.Header.Get("X-Request-ID"))
		}
		if resp.Header.Get("X-Quota-Remaining-Tokens") == "" {
			t.Errorf("expected X-Quota-Remaining-Tokens to be set")
		}

		// 上流へのリクエストヘッダー検証 (X-Request-ID が正しく伝播)
		if gotTrace := lastReceivedHeaders.Get("X-Request-Id"); gotTrace != "req-trace-uuid-12345" {
			t.Errorf("expected upstream X-Request-Id 'req-trace-uuid-12345', got %q", gotTrace)
		}
	})

	// ─── シナリオ 4: テナント越境遮断・クォータ分離 & AllowedModels アクセス制御 (K-7, C-5) ───
	t.Run("Scenario 4: Multi-tenant isolation and access control (K-7, C-5)", func(t *testing.T) {
		currentMonth := entity.CurrentMonthJST()

		// テナント A: コスト上限 10 USD に対し 10 USD 消費済 (クォータ超過)
		_ = store.SetTenantLimit(ctx, "svc-iso", "tenant-exhausted", 10.0, "capped")
		_ = store.IncrementCost(ctx, "svc-iso", "tenant-exhausted", currentMonth, 1000, 1000, 10.0)

		// テナント B: コスト上限 50 USD に対し 0 USD 消費 (健全)
		_ = store.SetTenantLimit(ctx, "svc-iso", "tenant-healthy", 50.0, "capped")

		// 4-1: テナント A はクォータ超過により 429 Too Many Requests で遮断
		reqA, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/chat/completions", bytes.NewReader([]byte(reqBody)))
		reqA.Header.Set("Content-Type", "application/json")
		reqA.Header.Set("X-Gateway-Secret", currentSecret)
		reqA.Header.Set("X-Service-ID", "svc-iso")
		reqA.Header.Set("X-Tenant-ID", "tenant-exhausted")

		respA, err := client.Do(reqA)
		if err != nil {
			t.Fatalf("request A failed: %v", err)
		}
		defer respA.Body.Close()
		if respA.StatusCode != http.StatusTooManyRequests {
			t.Errorf("expected 429 for quota exhausted tenant, got %d", respA.StatusCode)
		}

		// 4-2: テナント B は同一サービス配下でもテナント A の影響を受けず 200 OK で正常疎通
		reqB, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/chat/completions", bytes.NewReader([]byte(reqBody)))
		reqB.Header.Set("Content-Type", "application/json")
		reqB.Header.Set("X-Gateway-Secret", currentSecret)
		reqB.Header.Set("X-Service-ID", "svc-iso")
		reqB.Header.Set("X-Tenant-ID", "tenant-healthy")

		respB, err := client.Do(reqB)
		if err != nil {
			t.Fatalf("request B failed: %v", err)
		}
		defer respB.Body.Close()
		if respB.StatusCode != http.StatusOK {
			t.Errorf("expected 200 for healthy tenant, got %d", respB.StatusCode)
		}

		// 4-3: 認可外モデル指定時の 403 Forbidden 遮断 (AllowedModels 制御)
		reqRestricted, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/chat/completions", bytes.NewReader([]byte(reqBody)))
		reqRestricted.Header.Set("Content-Type", "application/json")
		reqRestricted.Header.Set("X-Gateway-Secret", currentSecret)
		reqRestricted.Header.Set("X-Service-ID", "svc-iso")
		reqRestricted.Header.Set("X-Tenant-ID", "tenant-restricted")
		reqRestricted.Header.Set("X-Allowed-Models", "gpt-5.4-mini") // gpt-4o は不許可

		respRestricted, err := client.Do(reqRestricted)
		if err != nil {
			t.Fatalf("restricted model request failed: %v", err)
		}
		defer respRestricted.Body.Close()
		if respRestricted.StatusCode != http.StatusForbidden {
			t.Errorf("expected 403 for disallowed model request, got %d", respRestricted.StatusCode)
		}
	})

	// ─── シナリオ 5: 解約・テナント/サービス全データ物理削除 API (C-4, K-9, C-5) ───
	t.Run("Scenario 5: Admin cleanup API tenant and service data deletion (C-4, K-9, C-5)", func(t *testing.T) {
		currentMonth := entity.CurrentMonthJST()

		// データ投入
		_ = store.IncrementCost(ctx, "svc-del", "tenant-1", currentMonth, 100, 200, 0.05)
		_ = store.IncrementCost(ctx, "svc-del", "tenant-2", currentMonth, 100, 200, 0.05)

		// 5-1: テナント単位削除 API (DELETE /v1/admin/services/{service_id}/tenants/{tenant_id})
		delTenantURL := fmt.Sprintf("%s/v1/admin/services/svc-del/tenants/tenant-1", ts.URL)
		delTenantReq, _ := http.NewRequest(http.MethodDelete, delTenantURL, nil)
		delTenantReq.Header.Set("Authorization", "Bearer "+adminMasterKey)

		delTenantResp, err := client.Do(delTenantReq)
		if err != nil {
			t.Fatalf("delete tenant failed: %v", err)
		}
		defer delTenantResp.Body.Close()
		if delTenantResp.StatusCode != http.StatusOK {
			t.Errorf("expected 200 for tenant deletion, got %d", delTenantResp.StatusCode)
		}

		// tenant-1 のデータが消去されたこと
		cost1, _, _ := store.GetTenantCost(ctx, "svc-del", "tenant-1", currentMonth)
		if cost1 != 0 {
			t.Errorf("expected tenant-1 cost 0, got %f", cost1)
		}

		// tenant-2 のデータは残存していること
		cost2, _, _ := store.GetTenantCost(ctx, "svc-del", "tenant-2", currentMonth)
		if cost2 <= 0 {
			t.Errorf("expected tenant-2 cost > 0, got %f", cost2)
		}

		// 5-2: サービス単位全データ削除 API (DELETE /v1/admin/services/{service_id})
		delSvcURL := fmt.Sprintf("%s/v1/admin/services/svc-del", ts.URL)
		delSvcReq, _ := http.NewRequest(http.MethodDelete, delSvcURL, nil)
		delSvcReq.Header.Set("Authorization", "Bearer "+adminMasterKey)

		delSvcResp, err := client.Do(delSvcReq)
		if err != nil {
			t.Fatalf("delete service failed: %v", err)
		}
		defer delSvcResp.Body.Close()
		if delSvcResp.StatusCode != http.StatusOK {
			t.Errorf("expected 200 for service deletion, got %d", delSvcResp.StatusCode)
		}

		// サービス全体のデータが完全消去されていること
		svcCost, _, _ := store.GetServiceCost(ctx, "svc-del", currentMonth)
		if svcCost != 0 {
			t.Errorf("expected service cost 0, got %f", svcCost)
		}
	})

	// ─── シナリオ 6: サービス向け自己管理 API (/v1/service/*) のスコープ制約 (Fail-Fast) ───
	t.Run("Scenario 6: Service-scoped self-management APIs and Fail-Fast isolation", func(t *testing.T) {
		currentMonth := entity.CurrentMonthJST()
		_ = store.SetServiceLimit(ctx, "svc-self", 100.0, "capped")
		_ = store.SetTenantLimit(ctx, "svc-self", "tenant-owner", 20.0, "capped")
		_ = store.SetTenantLimit(ctx, "svc-self", "tenant-other", 20.0, "capped")
		_ = store.IncrementCost(ctx, "svc-self", "tenant-owner", currentMonth, 100, 50, 0.01)

		// 6-1: GET /v1/service/usage (サービス権限) -> 200 OK
		reqSvcUsage, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/service/usage", nil)
		reqSvcUsage.Header.Set("X-Gateway-Secret", currentSecret)
		reqSvcUsage.Header.Set("X-Service-ID", "svc-self")
		respSvcUsage, err := client.Do(reqSvcUsage)
		if err != nil {
			t.Fatalf("GET /v1/service/usage failed: %v", err)
		}
		defer respSvcUsage.Body.Close()
		if respSvcUsage.StatusCode != http.StatusOK {
			t.Errorf("expected 200 for GET /v1/service/usage, got %d", respSvcUsage.StatusCode)
		}

		// 6-2: GET /v1/service/usage (テナント権限) -> 403 Forbidden
		reqSvcUsageTenant, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/service/usage", nil)
		reqSvcUsageTenant.Header.Set("X-Gateway-Secret", currentSecret)
		reqSvcUsageTenant.Header.Set("X-Service-ID", "svc-self")
		reqSvcUsageTenant.Header.Set("X-Tenant-ID", "tenant-owner")
		respSvcUsageTenant, err := client.Do(reqSvcUsageTenant)
		if err != nil {
			t.Fatalf("GET /v1/service/usage (tenant) failed: %v", err)
		}
		defer respSvcUsageTenant.Body.Close()
		if respSvcUsageTenant.StatusCode != http.StatusForbidden {
			t.Errorf("expected 403 for tenant-scoped GET /v1/service/usage, got %d", respSvcUsageTenant.StatusCode)
		}

		// 6-3: GET /v1/service/tenants (サービス権限 -> 200 / テナント権限 -> 403)
		reqListTenants, _ := http.NewRequest(http.MethodGet, ts.URL+"/v1/service/tenants", nil)
		reqListTenants.Header.Set("X-Gateway-Secret", currentSecret)
		reqListTenants.Header.Set("X-Service-ID", "svc-self")
		respListTenants, err := client.Do(reqListTenants)
		if err != nil {
			t.Fatalf("GET /v1/service/tenants failed: %v", err)
		}
		defer respListTenants.Body.Close()
		if respListTenants.StatusCode != http.StatusOK {
			t.Errorf("expected 200 for GET /v1/service/tenants, got %d", respListTenants.StatusCode)
		}

		// 6-4: DELETE /v1/service/tenants/{tenant_id} (X-Tenant-ID 不一致 -> 403 Fail-Fast)
		reqDelMismatch, _ := http.NewRequest(http.MethodDelete, ts.URL+"/v1/service/tenants/tenant-owner", nil)
		reqDelMismatch.Header.Set("X-Gateway-Secret", currentSecret)
		reqDelMismatch.Header.Set("X-Service-ID", "svc-self")
		reqDelMismatch.Header.Set("X-Tenant-ID", "tenant-other")
		respDelMismatch, err := client.Do(reqDelMismatch)
		if err != nil {
			t.Fatalf("DELETE /v1/service/tenants mismatch failed: %v", err)
		}
		defer respDelMismatch.Body.Close()
		if respDelMismatch.StatusCode != http.StatusForbidden {
			t.Errorf("expected 403 for mismatched X-Tenant-ID delete, got %d", respDelMismatch.StatusCode)
		}
		// 誤削除されていないこと
		ownerCost, _, _ := store.GetTenantCost(ctx, "svc-self", "tenant-owner", currentMonth)
		if ownerCost <= 0 {
			t.Errorf("expected tenant-owner data preserved after 403, got cost=%f", ownerCost)
		}

		// 6-5: DELETE /v1/service/tenants/{tenant_id} (サービス権限 -> 200 OK で物理削除)
		reqDelOwn, _ := http.NewRequest(http.MethodDelete, ts.URL+"/v1/service/tenants/tenant-owner", nil)
		reqDelOwn.Header.Set("X-Gateway-Secret", currentSecret)
		reqDelOwn.Header.Set("X-Service-ID", "svc-self")
		respDelOwn, err := client.Do(reqDelOwn)
		if err != nil {
			t.Fatalf("DELETE /v1/service/tenants failed: %v", err)
		}
		defer respDelOwn.Body.Close()
		if respDelOwn.StatusCode != http.StatusOK {
			t.Errorf("expected 200 for service-scoped tenant deletion, got %d", respDelOwn.StatusCode)
		}
		ownerCostAfter, _, _ := store.GetTenantCost(ctx, "svc-self", "tenant-owner", currentMonth)
		if ownerCostAfter != 0 {
			t.Errorf("expected tenant-owner cost 0 after deletion, got %f", ownerCostAfter)
		}

		// 6-6: DELETE /v1/admin/services/{id} は GatewaySecret 単体では 401 拒絶（管理者専用）
		reqAdminDelByGW, _ := http.NewRequest(http.MethodDelete, ts.URL+"/v1/admin/services/svc-self", nil)
		reqAdminDelByGW.Header.Set("X-Gateway-Secret", currentSecret)
		respAdminDelByGW, err := client.Do(reqAdminDelByGW)
		if err != nil {
			t.Fatalf("DELETE /v1/admin/services with gw secret failed: %v", err)
		}
		defer respAdminDelByGW.Body.Close()
		if respAdminDelByGW.StatusCode != http.StatusUnauthorized {
			t.Errorf("expected 401 for admin service delete via gateway secret, got %d", respAdminDelByGW.StatusCode)
		}
	})
}
