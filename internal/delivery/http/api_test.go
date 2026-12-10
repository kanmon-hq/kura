package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSetupHumaAPI_DocsAndOpenAPI(t *testing.T) {
	mux := http.NewServeMux()
	// ハンドラーやミドルウェアは nil であっても OpenAPI / Docs のメタデータは生成・配信可能
	SetupHumaAPI(mux, nil, nil, nil, "/docs", "/openapi")

	// 1. GET /openapi.json
	reqOpenAPI := httptest.NewRequest(http.MethodGet, "/openapi.json", nil)
	recOpenAPI := httptest.NewRecorder()
	mux.ServeHTTP(recOpenAPI, reqOpenAPI)

	if recOpenAPI.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for /openapi.json, got %d", recOpenAPI.Code)
	}

	var openAPISpec map[string]interface{}
	if err := json.Unmarshal(recOpenAPI.Body.Bytes(), &openAPISpec); err != nil {
		t.Fatalf("failed to parse generated openapi.json: %v", err)
	}

	if openAPISpec["openapi"] == nil {
		t.Errorf("expected openapi key in generated spec, got nil")
	}

	paths, ok := openAPISpec["paths"].(map[string]interface{})
	if !ok {
		t.Fatalf("expected paths object in openapi spec")
	}

	expectedPaths := []string{
		"/healthz",
		"/livez",
		"/readyz",
		"/metrics",
		"/v1/chat/completions",
		"/v1/messages",
		"/v1/embeddings",
		"/v1/realtime",
		"/v1/usage",
		"/v1/admin/usage",
		"/v1/admin/limits",
		"/v1/admin/jobs/run",
		"/v1/admin/notifications",
		"/v1/admin/services/{service_id}/tenants/{tenant_id}",
		"/v1/admin/services/{service_id}",
	}
	for _, p := range expectedPaths {
		if _, exists := paths[p]; !exists {
			t.Errorf("expected path %s in generated openapi.json, but was missing", p)
		}
	}
	if _, exists := paths["/v1/admin/keys"]; exists {
		t.Errorf("expected /v1/admin/keys to be removed, but was present in openapi.json")
	}

	// 2. GET /docs (Scalar Documentation)
	reqDocs := httptest.NewRequest(http.MethodGet, "/docs", nil)
	recDocs := httptest.NewRecorder()
	mux.ServeHTTP(recDocs, reqDocs)

	if recDocs.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for /docs, got %d", recDocs.Code)
	}

	bodyStr := recDocs.Body.String()
	if !strings.Contains(bodyStr, "scalar") && !strings.Contains(bodyStr, "@scalar/api-reference") {
		t.Errorf("expected Scalar documentation in HTML body, got: %s", bodyStr)
	}

	// 3. Verify Tags in Operation
	chatPath, ok := paths["/v1/chat/completions"].(map[string]interface{})
	if !ok {
		t.Fatalf("expected /v1/chat/completions path")
	}
	postOp, ok := chatPath["post"].(map[string]interface{})
	if !ok {
		t.Fatalf("expected post operation in /v1/chat/completions")
	}
	tags, ok := postOp["tags"].([]interface{})
	if !ok || len(tags) == 0 || tags[0] != "サービス向け API" {
		t.Errorf("expected tag 'サービス向け API', got %v", tags)
	}
}

func TestSetupHumaAPI_DocsDisabled(t *testing.T) {
	mux := http.NewServeMux()
	// docsPath = "" で初期化（ドキュメント無効化、OpenAPIは有効）
	SetupHumaAPI(mux, nil, nil, nil, "", "/openapi")

	// 1. GET /docs は 404 Not Found になること
	reqDocs := httptest.NewRequest(http.MethodGet, "/docs", nil)
	recDocs := httptest.NewRecorder()
	mux.ServeHTTP(recDocs, reqDocs)

	if recDocs.Code != http.StatusNotFound {
		t.Fatalf("expected 404 Not Found for /docs when docs disabled, got %d", recDocs.Code)
	}

	// 2. OpenAPI 仕様書自体は引き続き正常に取得できること
	reqOpenAPI := httptest.NewRequest(http.MethodGet, "/openapi.json", nil)
	recOpenAPI := httptest.NewRecorder()
	mux.ServeHTTP(recOpenAPI, reqOpenAPI)

	if recOpenAPI.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for /openapi.json even when docs disabled, got %d", recOpenAPI.Code)
	}
}

func TestSetupHumaAPI_CustomDocsPath(t *testing.T) {
	mux := http.NewServeMux()
	// docsPath = "/my-docs" で初期化
	SetupHumaAPI(mux, nil, nil, nil, "/my-docs", "/openapi")

	reqDocs := httptest.NewRequest(http.MethodGet, "/my-docs", nil)
	recDocs := httptest.NewRecorder()
	mux.ServeHTTP(recDocs, reqDocs)

	if recDocs.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for /my-docs when custom docs path configured, got %d", recDocs.Code)
	}
}

func TestSetupHumaAPI_OpenAPIDisabled(t *testing.T) {
	mux := http.NewServeMux()
	// openAPIPath = "" で初期化（OpenAPI無効化）
	SetupHumaAPI(mux, nil, nil, nil, "/docs", "")

	// 1. GET /openapi.json は 404 Not Found になること
	reqOpenAPI := httptest.NewRequest(http.MethodGet, "/openapi.json", nil)
	recOpenAPI := httptest.NewRecorder()
	mux.ServeHTTP(recOpenAPI, reqOpenAPI)

	if recOpenAPI.Code != http.StatusNotFound {
		t.Fatalf("expected 404 Not Found for /openapi.json when OpenAPI disabled, got %d", recOpenAPI.Code)
	}

	// 2. OpenAPI が無効な場合は Scalar UI も自動的に無効化されること
	reqDocs := httptest.NewRequest(http.MethodGet, "/docs", nil)
	recDocs := httptest.NewRecorder()
	mux.ServeHTTP(recDocs, reqDocs)

	if recDocs.Code != http.StatusNotFound {
		t.Fatalf("expected 404 Not Found for /docs when OpenAPI disabled, got %d", recDocs.Code)
	}
}

func TestSetupHumaAPI_CustomOpenAPIPath(t *testing.T) {
	mux := http.NewServeMux()
	// openAPIPath = "/custom-openapi" で初期化
	SetupHumaAPI(mux, nil, nil, nil, "", "/custom-openapi")

	reqOpenAPI := httptest.NewRequest(http.MethodGet, "/custom-openapi.json", nil)
	recOpenAPI := httptest.NewRecorder()
	mux.ServeHTTP(recOpenAPI, reqOpenAPI)

	if recOpenAPI.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for /custom-openapi.json, got %d", recOpenAPI.Code)
	}
}

func TestSetupHumaAPI_HealthAndMetricsEndpoints(t *testing.T) {
	mux := http.NewServeMux()
	SetupHumaAPI(mux, nil, nil, nil, "/docs", "/openapi")

	tests := []struct {
		path         string
		expectedCode int
		contentType  string
	}{
		{"/healthz", http.StatusOK, "application/json"},
		{"/livez", http.StatusOK, "application/json"},
		{"/readyz", http.StatusOK, "application/json"},
		{"/metrics", http.StatusOK, "text/plain"},
	}

	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)

			if rec.Code != tc.expectedCode {
				t.Errorf("path %s: expected status %d, got %d", tc.path, tc.expectedCode, rec.Code)
			}
			if tc.contentType != "" && !strings.Contains(rec.Header().Get("Content-Type"), tc.contentType) {
				t.Errorf("path %s: expected content-type containing %s, got %s", tc.path, tc.contentType, rec.Header().Get("Content-Type"))
			}
		})
	}
}

func TestSetupHumaAPI_DeleteTenant(t *testing.T) {
	mux := http.NewServeMux()
	deletedTenant := ""
	mockAdmin := &mockAdminUseCase{
		deleteTenantFn: func(ctx context.Context, serviceID, tenantID string) error {
			deletedTenant = serviceID + "/" + tenantID
			return nil
		},
	}
	adminHandler := NewAdminHandler(mockAdmin, nil, "admin-secret-key")
	authMW := NewAuthMiddleware(nil, GatewayAuthConfig{
		SharedSecret: "gw-secret-val",
	})

	SetupHumaAPI(mux, nil, authMW, adminHandler, "", "")

	// 1. 管理者キーで削除
	reqAdmin := httptest.NewRequest(http.MethodDelete, "/v1/admin/services/svc-alpha/tenants/tenant-bravo", nil)
	reqAdmin.Header.Set("Authorization", "Bearer admin-secret-key")
	recAdmin := httptest.NewRecorder()
	mux.ServeHTTP(recAdmin, reqAdmin)

	if recAdmin.Code != http.StatusOK {
		t.Fatalf("expected 200 OK with admin key, got %d (body: %s)", recAdmin.Code, recAdmin.Body.String())
	}
	if deletedTenant != "svc-alpha/tenant-bravo" {
		t.Errorf("expected deleted tenant svc-alpha/tenant-bravo, got %s", deletedTenant)
	}

	// 2. GatewaySecret 単体では管理者エンドポイントは 401 拒絶（サービス向けは DELETE /v1/service/tenants/{tenant_id} を使用）
	deletedTenant = ""
	reqGW := httptest.NewRequest(http.MethodDelete, "/v1/admin/services/svc-gamma/tenants/tenant-delta", nil)
	reqGW.Header.Set("X-Gateway-Secret", "gw-secret-val")
	recGW := httptest.NewRecorder()
	mux.ServeHTTP(recGW, reqGW)

	if recGW.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized with gateway secret only on admin endpoint, got %d (body: %s)", recGW.Code, recGW.Body.String())
	}
	if deletedTenant != "" {
		t.Errorf("expected no tenant deletion on unauthorized admin call, got %s", deletedTenant)
	}

	// 3. 認証なしは 401
	reqNoAuth := httptest.NewRequest(http.MethodDelete, "/v1/admin/services/svc-alpha/tenants/tenant-bravo", nil)
	recNoAuth := httptest.NewRecorder()
	mux.ServeHTTP(recNoAuth, reqNoAuth)

	if recNoAuth.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 Unauthorized without credentials, got %d", recNoAuth.Code)
	}
}

func TestSetupHumaAPI_DeleteService(t *testing.T) {
	mux := http.NewServeMux()
	deletedService := ""
	mockAdmin := &mockAdminUseCase{
		deleteServiceFn: func(ctx context.Context, serviceID string) error {
			deletedService = serviceID
			return nil
		},
	}
	adminHandler := NewAdminHandler(mockAdmin, nil, "admin-secret-key")
	authMW := NewAuthMiddleware(nil, GatewayAuthConfig{
		SharedSecret: "gw-secret-val",
	})

	SetupHumaAPI(mux, nil, authMW, adminHandler, "", "")

	// 1. 管理者キーで削除
	reqAdmin := httptest.NewRequest(http.MethodDelete, "/v1/admin/services/svc-alpha", nil)
	reqAdmin.Header.Set("Authorization", "Bearer admin-secret-key")
	recAdmin := httptest.NewRecorder()
	mux.ServeHTTP(recAdmin, reqAdmin)

	if recAdmin.Code != http.StatusOK {
		t.Fatalf("expected 200 OK with admin key, got %d (body: %s)", recAdmin.Code, recAdmin.Body.String())
	}
	if deletedService != "svc-alpha" {
		t.Errorf("expected deleted service svc-alpha, got %s", deletedService)
	}

	// 2. GatewaySecret 単体ではサービス全体削除不可（管理者権限のみ許可 -> 401）
	deletedService = ""
	reqGW := httptest.NewRequest(http.MethodDelete, "/v1/admin/services/svc-gamma", nil)
	reqGW.Header.Set("X-Gateway-Secret", "gw-secret-val")
	recGW := httptest.NewRecorder()
	mux.ServeHTTP(recGW, reqGW)

	if recGW.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 Unauthorized for service deletion via gateway secret, got %d (body: %s)", recGW.Code, recGW.Body.String())
	}
	if deletedService != "" {
		t.Errorf("expected no service deletion, got %s", deletedService)
	}

	// 3. 認証なしは 401
	reqNoAuth := httptest.NewRequest(http.MethodDelete, "/v1/admin/services/svc-alpha", nil)
	recNoAuth := httptest.NewRecorder()
	mux.ServeHTTP(recNoAuth, reqNoAuth)

	if recNoAuth.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 Unauthorized without credentials, got %d", recNoAuth.Code)
	}
}

func TestSetupHumaAPI_ServiceScopedEndpoints(t *testing.T) {
	mux := http.NewServeMux()
	deletedTenant := ""
	mockAdmin := &mockAdminUseCase{
		deleteTenantFn: func(ctx context.Context, serviceID, tenantID string) error {
			deletedTenant = serviceID + "/" + tenantID
			return nil
		},
	}
	adminHandler := NewAdminHandler(mockAdmin, nil, "admin-secret-key")
	authMW := NewAuthMiddleware(nil, GatewayAuthConfig{
		SharedSecret: "gw-secret-val",
	})

	SetupHumaAPI(mux, nil, authMW, adminHandler, "", "")

	// 1. GET /v1/service/usage: サービス権限 (X-Service-ID のみ) -> 200
	reqUsage := httptest.NewRequest(http.MethodGet, "/v1/service/usage?month=2026-12", nil)
	reqUsage.Header.Set("X-Gateway-Secret", "gw-secret-val")
	reqUsage.Header.Set("X-Service-ID", "svc-alpha")
	recUsage := httptest.NewRecorder()
	mux.ServeHTTP(recUsage, reqUsage)
	if recUsage.Code != http.StatusOK {
		t.Fatalf("GET /v1/service/usage expected 200, got %d (body: %s)", recUsage.Code, recUsage.Body.String())
	}

	// 1-2. GET /v1/service/usage: X-Tenant-ID 付き -> 403 Forbidden
	reqUsageTenant := httptest.NewRequest(http.MethodGet, "/v1/service/usage", nil)
	reqUsageTenant.Header.Set("X-Gateway-Secret", "gw-secret-val")
	reqUsageTenant.Header.Set("X-Service-ID", "svc-alpha")
	reqUsageTenant.Header.Set("X-Tenant-ID", "tenant-1")
	recUsageTenant := httptest.NewRecorder()
	mux.ServeHTTP(recUsageTenant, reqUsageTenant)
	if recUsageTenant.Code != http.StatusForbidden {
		t.Errorf("GET /v1/service/usage with X-Tenant-ID expected 403, got %d", recUsageTenant.Code)
	}

	// 1-3. GET /v1/service/usage: ゲートウェイシークレット不正 -> 401
	reqUsageNoAuth := httptest.NewRequest(http.MethodGet, "/v1/service/usage", nil)
	reqUsageNoAuth.Header.Set("X-Service-ID", "svc-alpha")
	recUsageNoAuth := httptest.NewRecorder()
	mux.ServeHTTP(recUsageNoAuth, reqUsageNoAuth)
	if recUsageNoAuth.Code != http.StatusUnauthorized {
		t.Errorf("GET /v1/service/usage without secret expected 401, got %d", recUsageNoAuth.Code)
	}

	// 2. GET /v1/service/tenants: サービス権限 -> 200
	reqTenants := httptest.NewRequest(http.MethodGet, "/v1/service/tenants", nil)
	reqTenants.Header.Set("X-Gateway-Secret", "gw-secret-val")
	reqTenants.Header.Set("X-Service-ID", "svc-alpha")
	recTenants := httptest.NewRecorder()
	mux.ServeHTTP(recTenants, reqTenants)
	if recTenants.Code != http.StatusOK {
		t.Fatalf("GET /v1/service/tenants expected 200, got %d (body: %s)", recTenants.Code, recTenants.Body.String())
	}

	// 2-2. GET /v1/service/tenants: X-Tenant-ID 付き -> 403 Forbidden
	reqTenantsAsTenant := httptest.NewRequest(http.MethodGet, "/v1/service/tenants", nil)
	reqTenantsAsTenant.Header.Set("X-Gateway-Secret", "gw-secret-val")
	reqTenantsAsTenant.Header.Set("X-Service-ID", "svc-alpha")
	reqTenantsAsTenant.Header.Set("X-Tenant-ID", "tenant-1")
	recTenantsAsTenant := httptest.NewRecorder()
	mux.ServeHTTP(recTenantsAsTenant, reqTenantsAsTenant)
	if recTenantsAsTenant.Code != http.StatusForbidden {
		t.Errorf("GET /v1/service/tenants with X-Tenant-ID expected 403, got %d", recTenantsAsTenant.Code)
	}

	// 3-1. DELETE /v1/service/tenants/{tenant_id}: サービス権限 (X-Tenant-ID なし) -> 200
	deletedTenant = ""
	reqDelSvc := httptest.NewRequest(http.MethodDelete, "/v1/service/tenants/tenant-bravo", nil)
	reqDelSvc.Header.Set("X-Gateway-Secret", "gw-secret-val")
	reqDelSvc.Header.Set("X-Service-ID", "svc-alpha")
	recDelSvc := httptest.NewRecorder()
	mux.ServeHTTP(recDelSvc, reqDelSvc)
	if recDelSvc.Code != http.StatusOK {
		t.Fatalf("DELETE /v1/service/tenants/tenant-bravo (service-level) expected 200, got %d (body: %s)", recDelSvc.Code, recDelSvc.Body.String())
	}
	if deletedTenant != "svc-alpha/tenant-bravo" {
		t.Errorf("expected deleted svc-alpha/tenant-bravo, got %s", deletedTenant)
	}

	// 3-2. DELETE /v1/service/tenants/{tenant_id}: テナント権限で自身と一致 -> 200
	deletedTenant = ""
	reqDelSelf := httptest.NewRequest(http.MethodDelete, "/v1/service/tenants/tenant-self", nil)
	reqDelSelf.Header.Set("X-Gateway-Secret", "gw-secret-val")
	reqDelSelf.Header.Set("X-Service-ID", "svc-alpha")
	reqDelSelf.Header.Set("X-Tenant-ID", "tenant-self")
	recDelSelf := httptest.NewRecorder()
	mux.ServeHTTP(recDelSelf, reqDelSelf)
	if recDelSelf.Code != http.StatusOK {
		t.Fatalf("DELETE /v1/service/tenants/tenant-self (matching X-Tenant-ID) expected 200, got %d (body: %s)", recDelSelf.Code, recDelSelf.Body.String())
	}
	if deletedTenant != "svc-alpha/tenant-self" {
		t.Errorf("expected deleted svc-alpha/tenant-self, got %s", deletedTenant)
	}

	// 3-3. DELETE /v1/service/tenants/{tenant_id}: テナント権限で別テナントを指定 -> 403 Forbidden (Fail-Fast)
	deletedTenant = ""
	reqDelConflict := httptest.NewRequest(http.MethodDelete, "/v1/service/tenants/tenant-victim", nil)
	reqDelConflict.Header.Set("X-Gateway-Secret", "gw-secret-val")
	reqDelConflict.Header.Set("X-Service-ID", "svc-alpha")
	reqDelConflict.Header.Set("X-Tenant-ID", "tenant-attacker")
	recDelConflict := httptest.NewRecorder()
	mux.ServeHTTP(recDelConflict, reqDelConflict)
	if recDelConflict.Code != http.StatusForbidden {
		t.Fatalf("DELETE /v1/service/tenants/tenant-victim with mismatched X-Tenant-ID expected 403, got %d", recDelConflict.Code)
	}
	if deletedTenant != "" {
		t.Errorf("expected no deletion on X-Tenant-ID conflict, got %s", deletedTenant)
	}

	// 3-4. DELETE /v1/service/tenants/{tenant_id}: シークレットなし -> 401
	reqDelNoAuth := httptest.NewRequest(http.MethodDelete, "/v1/service/tenants/tenant-bravo", nil)
	reqDelNoAuth.Header.Set("X-Service-ID", "svc-alpha")
	recDelNoAuth := httptest.NewRecorder()
	mux.ServeHTTP(recDelNoAuth, reqDelNoAuth)
	if recDelNoAuth.Code != http.StatusUnauthorized {
		t.Errorf("DELETE /v1/service/tenants/tenant-bravo without secret expected 401, got %d", recDelNoAuth.Code)
	}
}




