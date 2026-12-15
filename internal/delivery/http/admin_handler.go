package http

import (
	"crypto/subtle"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/kanmon-hq/kura/internal/domain/entity"
	"github.com/kanmon-hq/kura/internal/usecase"
)


// AdminHandler は管理者向け API ハンドラ群
type AdminHandler struct {
	adminUseCase   usecase.AdminUseCase
	batchUseCase   usecase.BatchUseCase
	validAdminKeys []string
}

func parseAdminKeys(rawKeys ...string) []string {
	seen := make(map[string]struct{})
	var out []string
	for _, raw := range rawKeys {
		for _, part := range strings.Split(raw, ",") {
			k := strings.TrimSpace(part)
			if k == "" {
				continue
			}
			if _, exists := seen[k]; exists {
				continue
			}
			seen[k] = struct{}{}
			out = append(out, k)
		}
	}
	return out
}

// NewAdminHandler は AdminHandler インスタンスを生成する
func NewAdminHandler(adminUseCase usecase.AdminUseCase, batchUseCase usecase.BatchUseCase, adminAPIKey string) *AdminHandler {
	return NewAdminHandlerWithKeys(adminUseCase, batchUseCase, parseAdminKeys(adminAPIKey))
}

// NewAdminHandlerWithKeys は複数の有効な管理者 API キー (ローテーション対応) を持つ AdminHandler を生成する
func NewAdminHandlerWithKeys(adminUseCase usecase.AdminUseCase, batchUseCase usecase.BatchUseCase, validKeys []string) *AdminHandler {
	return &AdminHandler{
		adminUseCase:   adminUseCase,
		batchUseCase:   batchUseCase,
		validAdminKeys: parseAdminKeys(validKeys...),
	}
}

// BatchUseCase は BatchUseCase を返す
func (h *AdminHandler) BatchUseCase() usecase.BatchUseCase {
	return h.batchUseCase
}

// UseCase は AdminUseCase を返す
func (h *AdminHandler) UseCase() usecase.AdminUseCase {
	return h.adminUseCase
}

// VerifyKey は渡されたキー文字列が有効な管理者キーのいずれかと一致するか定数時間で検証する
func (h *AdminHandler) VerifyKey(key string) bool {
	if len(h.validAdminKeys) == 0 {
		return false // 未設定時はアクセス拒否 (Fail-Fast)
	}
	trimmed := strings.TrimSpace(key)
	if strings.HasPrefix(trimmed, "Bearer ") {
		trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, "Bearer "))
	}
	if trimmed == "" {
		return false
	}
	providedBytes := []byte(trimmed)
	matched := 0
	for _, expected := range h.validAdminKeys {
		expectedBytes := []byte(expected)
		candidate := providedBytes
		lengthMatch := 1
		if len(candidate) != len(expectedBytes) {
			lengthMatch = 0
			candidate = expectedBytes
		}
		if subtle.ConstantTimeCompare(candidate, expectedBytes) == 1 && lengthMatch == 1 {
			matched = 1
		}
	}
	return matched == 1
}

// verifyAdminAuth は管理者キーを検証する (Authorization: Bearer <ADMIN_KEY> または X-Admin-Secret)
func (h *AdminHandler) verifyAdminAuth(r *http.Request) bool {
	if len(h.validAdminKeys) == 0 {
		return false // 未設定時はアクセス拒否
	}

	authHeader := r.Header.Get("Authorization")
	if strings.HasPrefix(authHeader, "Bearer ") {
		return h.VerifyKey(authHeader)
	}
	if adminSecret := strings.TrimSpace(r.Header.Get("X-Admin-Secret")); adminSecret != "" {
		return h.VerifyKey(adminSecret)
	}

	return false
}

// GetUsage は指定サービスの月次利用実績およびモデル別内訳を取得する (GET /v1/admin/usage)
func (h *AdminHandler) GetUsage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteError(w, entity.NewStandardError(http.StatusMethodNotAllowed, entity.ErrorTypeInvalidRequest, "Method not allowed", ""))
		return
	}

	if !h.verifyAdminAuth(r) {
		WriteError(w, entity.NewStandardError(http.StatusUnauthorized, entity.ErrorTypeUnauthorized, "Invalid or missing admin API key", "admin_unauthorized"))
		return
	}

	serviceID := r.URL.Query().Get("service_id")
	month := r.URL.Query().Get("month")

	report, err := h.adminUseCase.GetMonthlyUsage(r.Context(), serviceID, month)
	if err != nil {
		WriteError(w, entity.NewStandardError(http.StatusBadRequest, entity.ErrorTypeInvalidRequest, err.Error(), ""))
		return
	}

	WriteJSON(w, http.StatusOK, report)
}

// SetLimits はテナントのリミット設定を登録・更新する (POST /v1/admin/limits)
func (h *AdminHandler) SetLimits(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		WriteError(w, entity.NewStandardError(http.StatusMethodNotAllowed, entity.ErrorTypeInvalidRequest, "Method not allowed", ""))
		return
	}

	if !h.verifyAdminAuth(r) {
		WriteError(w, entity.NewStandardError(http.StatusUnauthorized, entity.ErrorTypeUnauthorized, "Invalid or missing admin API key", "admin_unauthorized"))
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		WriteError(w, entity.NewStandardError(http.StatusBadRequest, entity.ErrorTypeInvalidRequest, "Failed to read body", ""))
		return
	}
	defer r.Body.Close()

	var req usecase.SetLimitRequest
	if err := json.Unmarshal(body, &req); err != nil {
		WriteError(w, entity.NewStandardError(http.StatusBadRequest, entity.ErrorTypeInvalidRequest, "Invalid JSON: "+err.Error(), ""))
		return
	}

	if err := h.adminUseCase.SetTenantLimit(r.Context(), &req); err != nil {
		WriteError(w, entity.NewStandardError(http.StatusBadRequest, entity.ErrorTypeInvalidRequest, err.Error(), ""))
		return
	}

	WriteJSON(w, http.StatusOK, map[string]string{
		"status":  "ok",
		"message": "Tenant limit updated successfully",
	})
}

// ListNotifications は保存されたアプリ内通知一覧を取得する (GET /v1/admin/notifications)
func (h *AdminHandler) ListNotifications(w http.ResponseWriter, r *http.Request) {
	if !h.verifyAdminAuth(r) {
		WriteError(w, entity.NewStandardError(http.StatusUnauthorized, entity.ErrorTypeUnauthorized, "Invalid or missing admin API key", "admin_unauthorized"))
		return
	}

	limit := 20
	if limitStr := r.URL.Query().Get("limit"); limitStr != "" {
		if val, err := strconv.ParseInt(limitStr, 10, 32); err == nil && val > 0 {
			limit = int(val)
		}
	}

	notifications, err := h.adminUseCase.ListNotifications(r.Context(), limit)
	if err != nil {
		WriteError(w, entity.NewStandardError(http.StatusBadRequest, entity.ErrorTypeInvalidRequest, err.Error(), ""))
		return
	}

	WriteJSON(w, http.StatusOK, map[string]any{
		"notifications": notifications,
	})
}

// DeleteTenant はテナントの全データ（設定・利用実績・カウンター）を物理削除する (DELETE /v1/admin/services/{service_id}/tenants/{tenant_id})
func (h *AdminHandler) DeleteTenant(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		WriteError(w, entity.NewStandardError(http.StatusMethodNotAllowed, entity.ErrorTypeInvalidRequest, "Method not allowed", ""))
		return
	}

	if !h.verifyAdminAuth(r) {
		WriteError(w, entity.NewStandardError(http.StatusUnauthorized, entity.ErrorTypeUnauthorized, "Invalid or missing admin API key", "admin_unauthorized"))
		return
	}

	serviceID := r.PathValue("service_id")
	if serviceID == "" {
		serviceID = r.URL.Query().Get("service_id")
	}
	tenantID := r.PathValue("tenant_id")
	if tenantID == "" {
		tenantID = r.URL.Query().Get("tenant_id")
	}

	if serviceID == "" || tenantID == "" {
		WriteError(w, entity.NewStandardError(http.StatusBadRequest, entity.ErrorTypeInvalidRequest, "service_id and tenant_id are required", ""))
		return
	}

	if err := h.adminUseCase.DeleteTenant(r.Context(), serviceID, tenantID); err != nil {
		WriteError(w, entity.NewStandardError(http.StatusInternalServerError, entity.ErrorTypeInternalError, err.Error(), ""))
		return
	}

	WriteJSON(w, http.StatusOK, map[string]any{
		"status":     "ok",
		"message":    "Tenant data deleted successfully",
		"service_id": serviceID,
		"tenant_id":  tenantID,
	})
}

// DeleteService はサービスの全データ（設定・配下テナント・利用実績・カウンター）を物理削除する (DELETE /v1/admin/services/{service_id})
func (h *AdminHandler) DeleteService(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		WriteError(w, entity.NewStandardError(http.StatusMethodNotAllowed, entity.ErrorTypeInvalidRequest, "Method not allowed", ""))
		return
	}

	if !h.verifyAdminAuth(r) {
		WriteError(w, entity.NewStandardError(http.StatusUnauthorized, entity.ErrorTypeUnauthorized, "Invalid or missing admin API key", "admin_unauthorized"))
		return
	}

	serviceID := r.PathValue("service_id")
	if serviceID == "" {
		serviceID = r.URL.Query().Get("service_id")
	}

	if serviceID == "" {
		WriteError(w, entity.NewStandardError(http.StatusBadRequest, entity.ErrorTypeInvalidRequest, "service_id is required", ""))
		return
	}

	if err := h.adminUseCase.DeleteService(r.Context(), serviceID); err != nil {
		WriteError(w, entity.NewStandardError(http.StatusInternalServerError, entity.ErrorTypeInternalError, err.Error(), ""))
		return
	}

	WriteJSON(w, http.StatusOK, map[string]any{
		"status":     "ok",
		"message":    "Service data deleted successfully",
		"service_id": serviceID,
	})
}

// ListServices は登録済みサービス一覧を取得する (GET /v1/admin/services)
func (h *AdminHandler) ListServices(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteError(w, entity.NewStandardError(http.StatusMethodNotAllowed, entity.ErrorTypeInvalidRequest, "Method not allowed", ""))
		return
	}

	if !h.verifyAdminAuth(r) {
		WriteError(w, entity.NewStandardError(http.StatusUnauthorized, entity.ErrorTypeUnauthorized, "Invalid or missing admin API key", "admin_unauthorized"))
		return
	}

	services, err := h.adminUseCase.ListServices(r.Context())
	if err != nil {
		WriteError(w, entity.NewStandardError(http.StatusInternalServerError, entity.ErrorTypeInternalError, err.Error(), ""))
		return
	}

	if services == nil {
		services = []*entity.ServiceSummary{}
	}

	WriteJSON(w, http.StatusOK, map[string]any{
		"services": services,
	})
}

// ListTenants は指定サービス配下の登録済みテナント一覧を取得する (GET /v1/admin/services/{service_id}/tenants)
func (h *AdminHandler) ListTenants(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteError(w, entity.NewStandardError(http.StatusMethodNotAllowed, entity.ErrorTypeInvalidRequest, "Method not allowed", ""))
		return
	}

	if !h.verifyAdminAuth(r) {
		WriteError(w, entity.NewStandardError(http.StatusUnauthorized, entity.ErrorTypeUnauthorized, "Invalid or missing admin API key", "admin_unauthorized"))
		return
	}

	serviceID := r.PathValue("service_id")
	if serviceID == "" {
		serviceID = r.URL.Query().Get("service_id")
	}

	if serviceID == "" {
		WriteError(w, entity.NewStandardError(http.StatusBadRequest, entity.ErrorTypeInvalidRequest, "service_id is required", ""))
		return
	}

	tenants, err := h.adminUseCase.ListTenants(r.Context(), serviceID)
	if err != nil {
		WriteError(w, entity.NewStandardError(http.StatusInternalServerError, entity.ErrorTypeInternalError, err.Error(), ""))
		return
	}

	if tenants == nil {
		tenants = []*entity.TenantSummary{}
	}

	WriteJSON(w, http.StatusOK, map[string]any{
		"service_id": serviceID,
		"tenants":    tenants,
	})
}


