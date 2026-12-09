package usecase_test

import (
	"context"
	"testing"
	"time"

	"github.com/kanmon-hq/kura/internal/domain/entity"
	"github.com/kanmon-hq/kura/internal/infrastructure/memory"
	"github.com/kanmon-hq/kura/internal/usecase"
)

func TestAdminUseCase_AllMethods(t *testing.T) {
	ctx := context.Background()
	store := memory.NewMemoryStore()
	adminUC := usecase.NewAdminUseCase(store, store)

	// 1. GetMonthlyUsage - バリデーションエラー & 正常取得
	if _, err := adminUC.GetMonthlyUsage(ctx, "", "2026-09"); err == nil {
		t.Fatalf("expected error when service_id is empty")
	}

	report, err := adminUC.GetMonthlyUsage(ctx, "svc-1", "")
	if err != nil || report == nil {
		t.Fatalf("failed to get monthly usage: %v", err)
	}

	// 2. SetTenantLimit - サービス全体 & テナント個別
	if err := adminUC.SetTenantLimit(ctx, &usecase.SetLimitRequest{}); err == nil {
		t.Fatalf("expected error when service_id is empty")
	}

	if err := adminUC.SetTenantLimit(ctx, &usecase.SetLimitRequest{
		ServiceID: "svc-1",
		CostLimit: 100.0,
	}); err != nil {
		t.Fatalf("failed to set service limit: %v", err)
	}

	if err := adminUC.SetTenantLimit(ctx, &usecase.SetLimitRequest{
		ServiceID: "svc-1",
		TenantID:  "tenant-1",
		CostLimit: 50.0,
	}); err != nil {
		t.Fatalf("failed to set tenant limit: %v", err)
	}

	// 3. ListNotifications
	ntf := &entity.Notification{
		ID:        "ntf-1",
		Title:     "Title",
		Message:   "Body",
		CreatedAt: time.Now(),
	}
	_ = store.SaveNotification(ctx, ntf)

	list, err := adminUC.ListNotifications(ctx, 10)
	if err != nil || len(list) != 1 {
		t.Fatalf("failed to list notifications: %v", err)
	}

	// 4. DeleteTenant - バリデーション & 正常削除
	if err := adminUC.DeleteTenant(ctx, "", "tenant-1"); err == nil {
		t.Fatalf("expected error when service_id is empty")
	}
	if err := adminUC.DeleteTenant(ctx, "svc-1", ""); err == nil {
		t.Fatalf("expected error when tenant_id is empty")
	}
	if err := adminUC.DeleteTenant(ctx, "svc-1", "tenant-1"); err != nil {
		t.Fatalf("failed to delete tenant: %v", err)
	}
	tCfg, err := store.GetTenantConfig(ctx, "svc-1", "tenant-1")
	if err != nil || tCfg != nil {
		t.Fatalf("expected tenant config to be nil after deletion")
	}

	// 5. DeleteService - バリデーション & 正常削除
	if err := adminUC.DeleteService(ctx, ""); err == nil {
		t.Fatalf("expected error when service_id is empty")
	}
	if err := adminUC.DeleteService(ctx, "svc-1"); err != nil {
		t.Fatalf("failed to delete service: %v", err)
	}
	sCfg, err := store.GetServiceConfig(ctx, "svc-1")
	if err != nil || sCfg != nil {
		t.Fatalf("expected service config to be nil after deletion")
	}
}

