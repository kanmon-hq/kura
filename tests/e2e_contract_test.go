package tests

import (
	"bufio"
	"bytes"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

// resolveAdminKey はテスト実行時の Admin API キーを多層的に解決する
func resolveAdminKey() string {
	if k := os.Getenv("E2E_ADMIN_KEY"); k != "" {
		return k
	}
	if k := os.Getenv("ADMIN_API_KEY"); k != "" {
		return k
	}

	// .env ファイルの探索 (.env または ../.env)
	for _, envPath := range []string{".env", "../.env"} {
		f, err := os.Open(envPath)
		if err == nil {
			scanner := bufio.NewScanner(f)
			for scanner.Scan() {
				line := strings.TrimSpace(scanner.Text())
				if strings.HasPrefix(line, "ADMIN_API_KEY=") {
					val := strings.TrimPrefix(line, "ADMIN_API_KEY=")
					val = strings.Trim(val, "\"'")
					if val != "" {
						_ = f.Close()
						return val
					}
				}
			}
			_ = f.Close()
		}
	}

	return ""
}

// resolveGatewaySecret はテスト実行時のゲートウェイ共有シークレットを解決する
func resolveGatewaySecret() string {
	if k := os.Getenv("E2E_GATEWAY_SECRET"); k != "" {
		return k
	}
	if k := os.Getenv("GATEWAY_SHARED_SECRET"); k != "" {
		return k
	}

	for _, envPath := range []string{".env", "../.env"} {
		f, err := os.Open(envPath)
		if err == nil {
			scanner := bufio.NewScanner(f)
			for scanner.Scan() {
				line := strings.TrimSpace(scanner.Text())
				if strings.HasPrefix(line, "GATEWAY_SHARED_SECRET=") {
					val := strings.TrimPrefix(line, "GATEWAY_SHARED_SECRET=")
					val = strings.Trim(val, "\"'")
					if val != "" {
						_ = f.Close()
						return val
					}
				}
			}
			_ = f.Close()
		}
	}

	return ""
}

// TestE2E_ContractVerification
// Docker Compose またはステージング環境の実稼働コンテナを対象に、HTTP経由で契約を検証するE2E契約テスト
// 実行条件: 環境変数 E2E_BASE_URL (例: "http://localhost:8080") が設定されている場合のみ実行
func TestE2E_ContractVerification(t *testing.T) {
	baseURL := os.Getenv("E2E_BASE_URL")
	if baseURL == "" {
		t.Skip("Skipping E2E contract test: E2E_BASE_URL is not set (e.g. export E2E_BASE_URL=http://localhost:8080)")
	}

	adminKey := resolveAdminKey()
	gwSecret := resolveGatewaySecret()
	if adminKey == "" {
		t.Skip("Skipping E2E contract test: E2E_ADMIN_KEY / ADMIN_API_KEY is not configured")
	}

	client := &http.Client{
		Timeout: 5 * time.Second,
	}

	// 1. ヘルスチェック契約 (/livez, /readyz - C-1)
	t.Run("E2E 1: Healthcheck Endpoints", func(t *testing.T) {
		resLive, err := client.Get(baseURL + "/livez")
		if err != nil {
			t.Fatalf("failed to call /livez: %v", err)
		}
		defer resLive.Body.Close()
		if resLive.StatusCode != http.StatusOK {
			t.Errorf("expected /livez status 200, got %d", resLive.StatusCode)
		}

		resReady, err := client.Get(baseURL + "/readyz")
		if err != nil {
			t.Fatalf("failed to call /readyz: %v", err)
		}
		defer resReady.Body.Close()
		if resReady.StatusCode != http.StatusOK {
			t.Errorf("expected /readyz status 200, got %d", resReady.StatusCode)
		}
	})

	// 2. 共有シークレット不一致の即時拒絶 (401 - C-5)
	t.Run("E2E 2: Gateway Secret Mismatch Rejected", func(t *testing.T) {
		reqBody := `{"model":"gpt-4o","messages":[{"role":"user","content":"test"}]}`
		req, _ := http.NewRequest(http.MethodPost, baseURL+"/v1/chat/completions", bytes.NewReader([]byte(reqBody)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Gateway-Secret", "invalid-secret-attacker")
		req.Header.Set("X-Service-ID", "e2e-svc")
		req.Header.Set("X-Tenant-ID", "e2e-tenant")

		res, err := client.Do(req)
		if err != nil {
			t.Fatalf("failed to call /v1/chat/completions: %v", err)
		}
		defer res.Body.Close()

		if res.StatusCode != http.StatusUnauthorized {
			t.Errorf("expected 401 Unauthorized for invalid gateway secret, got %d", res.StatusCode)
		}
	})

	// 3. Admin API 認証契約 (401 / 200 - C-5)
	t.Run("E2E 3: Admin API Authentication", func(t *testing.T) {
		// 3-1: 不正な Admin キー -> 401
		reqInvalid, _ := http.NewRequest(http.MethodGet, baseURL+"/v1/admin/usage?service_id=e2e-svc", nil)
		reqInvalid.Header.Set("Authorization", "Bearer invalid-admin-key")
		resInvalid, err := client.Do(reqInvalid)
		if err != nil {
			t.Fatalf("failed to call admin api: %v", err)
		}
		defer resInvalid.Body.Close()
		if resInvalid.StatusCode != http.StatusUnauthorized {
			t.Errorf("expected 401 for invalid admin key, got %d", resInvalid.StatusCode)
		}

		// 3-2: 正しい Admin キー -> 200 または 404 (データ未存在)
		reqValid, _ := http.NewRequest(http.MethodGet, baseURL+"/v1/admin/usage?service_id=e2e-svc", nil)
		reqValid.Header.Set("Authorization", "Bearer "+adminKey)
		resValid, err := client.Do(reqValid)
		if err != nil {
			t.Fatalf("failed to call admin api: %v", err)
		}
		defer resValid.Body.Close()
		if resValid.StatusCode == http.StatusUnauthorized {
			t.Errorf("expected authorized access for valid admin key, got 401")
		}
	})

	// 4. 有効シークレットによるプロキシおよびコンテキスト伝達 (C-3, C-5)
	t.Run("E2E 4: Proxy Invocation and Context Headers with Valid Gateway Secret", func(t *testing.T) {
		reqBody := `{"model":"gpt-5.4-mini","messages":[{"role":"user","content":"ping e2e"}]}`
		req, _ := http.NewRequest(http.MethodPost, baseURL+"/v1/chat/completions", bytes.NewReader([]byte(reqBody)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Gateway-Secret", gwSecret)
		req.Header.Set("X-Service-ID", "e2e-svc")
		req.Header.Set("X-Tenant-ID", "e2e-tenant")
		req.Header.Set("X-Request-ID", "e2e-req-trace-001")

		res, err := client.Do(req)
		if err != nil {
			t.Fatalf("failed to call /v1/chat/completions: %v", err)
		}
		defer res.Body.Close()

		// 共有シークレットで 401 にならないこと
		if res.StatusCode == http.StatusUnauthorized {
			t.Errorf("valid gateway secret should not return 401 Unauthorized")
		}
		if res.Header.Get("X-Request-ID") != "" && res.Header.Get("X-Request-ID") != "e2e-req-trace-001" {
			t.Errorf("expected X-Request-ID e2e-req-trace-001, got %s", res.Header.Get("X-Request-ID"))
		}
	})

	// 5. データ削除・解約ライフサイクル契約 (C-4, K-9, C-5)
	t.Run("E2E 5: Admin Cleanup API Tenant and Service Deletion", func(t *testing.T) {
		svcID := fmt.Sprintf("e2e-del-svc-%d", time.Now().UnixNano())
		tenantID := fmt.Sprintf("e2e-del-tenant-%d", time.Now().UnixNano())

		// テナントデータ削除 API
		delTenantURL := fmt.Sprintf("%s/v1/admin/services/%s/tenants/%s", baseURL, svcID, tenantID)
		delTenantReq, _ := http.NewRequest(http.MethodDelete, delTenantURL, nil)
		delTenantReq.Header.Set("Authorization", "Bearer "+adminKey)

		delTenantResp, err := client.Do(delTenantReq)
		if err != nil {
			t.Fatalf("delete tenant failed: %v", err)
		}
		defer delTenantResp.Body.Close()
		if delTenantResp.StatusCode != http.StatusOK {
			t.Errorf("expected 200 for tenant deletion, got %d", delTenantResp.StatusCode)
		}

		// サービスデータ削除 API
		delSvcURL := fmt.Sprintf("%s/v1/admin/services/%s", baseURL, svcID)
		delSvcReq, _ := http.NewRequest(http.MethodDelete, delSvcURL, nil)
		delSvcReq.Header.Set("Authorization", "Bearer "+adminKey)

		delSvcResp, err := client.Do(delSvcReq)
		if err != nil {
			t.Fatalf("delete service failed: %v", err)
		}
		defer delSvcResp.Body.Close()
		if delSvcResp.StatusCode != http.StatusOK {
			t.Errorf("expected 200 for service deletion, got %d", delSvcResp.StatusCode)
		}
	})
}
