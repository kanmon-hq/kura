package dynamodb

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/kanmon-hq/kura/internal/domain/entity"
)

func TestMemoryQuotaRepository_GetAndIncrementTenantUsage(t *testing.T) {
	ctx := context.Background()
	repo := newMemoryQuotaRepository(1000)

	serviceID := "svc-1"
	tenantID := "tenant-1"
	month := "2023-10"
	model := "gpt-4"

	// Initial Get
	usage, err := repo.GetTenantUsage(ctx, serviceID, tenantID, month)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if usage == nil {
		t.Fatalf("expected usage to be not nil")
	}
	if usage.TotalTokens != 0 || usage.TotalCost != 0 {
		t.Fatalf("expected initial usage to be 0, got tokens %d, cost %f", usage.TotalTokens, usage.TotalCost)
	}

	// Increment
	err = repo.IncrementTenantUsage(ctx, serviceID, tenantID, month, model, 100, 50, 0.5)
	if err != nil {
		t.Fatalf("unexpected error during increment: %v", err)
	}

	// Get after increment
	usage, err = repo.GetTenantUsage(ctx, serviceID, tenantID, month)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if usage.TotalTokens != 150 {
		t.Fatalf("expected 150 total tokens, got %d", usage.TotalTokens)
	}
	if usage.TotalCost != 0.5 {
		t.Fatalf("expected 0.5 total cost, got %f", usage.TotalCost)
	}

	if len(usage.Models) != 1 {
		t.Fatalf("expected 1 model, got %d", len(usage.Models))
	}

	modelUsage, ok := usage.Models["gpt-4"]
	if !ok {
		t.Fatalf("expected gpt-4 model usage to exist")
	}
	if modelUsage.TotalTokens != 150 {
		t.Fatalf("expected 150 tokens for gpt-4, got %d", modelUsage.TotalTokens)
	}

	// Increment again
	err = repo.IncrementTenantUsage(ctx, serviceID, tenantID, month, model, 200, 100, 1.0)
	if err != nil {
		t.Fatalf("unexpected error during increment: %v", err)
	}

	// Get after second increment
	usage, err = repo.GetTenantUsage(ctx, serviceID, tenantID, month)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if usage.TotalTokens != 450 {
		t.Fatalf("expected 450 total tokens, got %d", usage.TotalTokens)
	}
	if usage.TotalCost != 1.5 {
		t.Fatalf("expected 1.5 total cost, got %f", usage.TotalCost)
	}
}

func TestMemoryQuotaRepository_ServiceConfig(t *testing.T) {
	ctx := context.Background()
	repo := newMemoryQuotaRepository(1000)

	serviceID := "svc-1"

	// Initial Get should return nil
	cfg, err := repo.GetServiceConfig(ctx, serviceID)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg != nil {
		t.Fatalf("expected initial config to be nil")
	}

	// Set config

	newCfg := &entity.ServiceConfig{
		ServiceID: serviceID,
		CostLimit: 500.0,
		BillingType: "prepaid",
	}
	err = repo.SetServiceConfig(ctx, newCfg)
	if err != nil {
		t.Fatalf("unexpected error setting config: %v", err)
	}

	// Get config
	cfg, err = repo.GetServiceConfig(ctx, serviceID)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg == nil {
		t.Fatalf("expected config to be not nil")
	}
	if cfg.CostLimit != 500.0 {
		t.Fatalf("expected cost limit 500.0, got %f", cfg.CostLimit)
	}
	if cfg.BillingType != "prepaid" {
		t.Fatalf("expected billing type prepaid, got %s", cfg.BillingType)
	}
}

func TestMemoryQuotaRepository_TenantConfig(t *testing.T) {
	ctx := context.Background()
	repo := newMemoryQuotaRepository(1000)

	serviceID := "svc-1"
	tenantID := "tenant-1"

	// Initial Get should return nil
	cfg, err := repo.GetTenantConfig(ctx, serviceID, tenantID)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg != nil {
		t.Fatalf("expected initial config to be nil")
	}

	// Set config
	newCfg := &entity.TenantConfig{
		ServiceID: serviceID,
		TenantID: tenantID,
		CostLimit: 100.0,
		BillingType: "postpaid",
	}
	err = repo.SetTenantConfig(ctx, newCfg)
	if err != nil {
		t.Fatalf("unexpected error setting config: %v", err)
	}

	// Get config
	cfg, err = repo.GetTenantConfig(ctx, serviceID, tenantID)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg == nil {
		t.Fatalf("expected config to be not nil")
	}
	if cfg.CostLimit != 100.0 {
		t.Fatalf("expected cost limit 100.0, got %f", cfg.CostLimit)
	}
	if cfg.BillingType != "postpaid" {
		t.Fatalf("expected billing type postpaid, got %s", cfg.BillingType)
	}
}

func TestMemoryQuotaRepository_LimitsAndUsage(t *testing.T) {
	ctx := context.Background()
	repo := newMemoryQuotaRepository(1000)

	serviceID := "svc-limits"
	tenantID1 := "tenant-l1"
	tenantID2 := "tenant-l2"
	month := "2023-11"

	// Set Service Limit
	err := repo.SetServiceLimit(ctx, serviceID, 1000.0, "postpaid")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Set Tenant Limit
	err = repo.SetTenantLimit(ctx, serviceID, tenantID1, 200.0, "prepaid")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Increment Usage (with 2 named tenants and 1 empty tenant)
	_ = repo.IncrementTenantUsage(ctx, serviceID, tenantID1, month, "gpt-4", 10, 5, 0.1)
	_ = repo.IncrementTenantUsage(ctx, serviceID, tenantID2, month, "gpt-3.5", 20, 10, 0.05)
	_ = repo.IncrementTenantUsage(ctx, serviceID, "", month, "gpt-4", 10, 5, 0.05) // テナント未指定

	// GetServiceMonthlyUsage
	report, err := repo.GetServiceMonthlyUsage(ctx, serviceID, month)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if report == nil {
		t.Fatalf("expected report to not be nil")
	}
	if report.TotalTokens != 60 {
		t.Fatalf("expected 60 total tokens, got %d", report.TotalTokens)
	}
	if report.TotalCostUSD < 0.199 || report.TotalCostUSD > 0.201 {
		t.Fatalf("expected 0.20 total cost, got %f", report.TotalCostUSD)
	}
	if report.CostLimit != 1000.0 {
		t.Fatalf("expected service cost limit 1000.0, got %f", report.CostLimit)
	}
	// テナント未指定の利用はサービス合計に計上され、report.Tenants には "default" 等のフォールバックで混入しない
	if len(report.Tenants) != 2 {
		t.Fatalf("expected 2 named tenants in report, got %d", len(report.Tenants))
	}
	if _, hasDefault := report.Tenants["default"]; hasDefault {
		t.Fatalf("report.Tenants should not have 'default' entry for omitted tenantID")
	}
	if len(report.Models) != 2 {
		t.Fatalf("expected 2 models in report, got %d", len(report.Models))
	}

	// GetAllTenantsUsageByMonth
	usages, err := repo.GetAllTenantsUsageByMonth(ctx, month)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(usages) != 3 {
		t.Fatalf("expected 3 tenant usages (including empty tenant), got %d", len(usages))
	}
}

func TestMemoryQuotaRepository_Lock(t *testing.T) {
	ctx := context.Background()
	repo := newMemoryQuotaRepository(1000)

	lockKey := "test-lock"

	// Acquire lock successfully
	acquired, err := repo.AcquireLock(ctx, lockKey, 2)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !acquired {
		t.Fatalf("expected to acquire lock")
	}

	// Try to acquire again, should fail
	acquired, err = repo.AcquireLock(ctx, lockKey, 2)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if acquired {
		t.Fatalf("expected to not acquire lock while it is active")
	}
}

func TestMemoryQuotaRepository_Notifications(t *testing.T) {
	ctx := context.Background()
	repo := newMemoryQuotaRepository(1000)

	// List empty notifications
	ntfs, err := repo.ListNotifications(ctx, 10)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(ntfs) != 0 {
		t.Fatalf("expected 0 notifications, got %d", len(ntfs))
	}

	// Save notification
	ntf1 := &entity.Notification{Title: "Title1", Message: "Message1"}
	err = repo.SaveNotification(ctx, ntf1)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	ntf2 := &entity.Notification{Title: "Title2", Message: "Message2"}
	err = repo.SaveNotification(ctx, ntf2)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// List notifications (should be prepended, so ntf2 is first)
	ntfs, err = repo.ListNotifications(ctx, 1)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(ntfs) != 1 {
		t.Fatalf("expected 1 notification, got %d", len(ntfs))
	}
	if ntfs[0].Title != "Title2" {
		t.Fatalf("expected Title2 to be first, got %s", ntfs[0].Title)
	}

	ntfs, err = repo.ListNotifications(ctx, 10)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(ntfs) != 2 {
		t.Fatalf("expected 2 notifications, got %d", len(ntfs))
	}
}

func TestMemoryQuotaRepository_Ping(t *testing.T) {
	ctx := context.Background()
	repo := newMemoryQuotaRepository(1000)

	err := repo.Ping(ctx)
	if err != nil {
		t.Fatalf("expected ping to succeed, got error: %v", err)
	}
}

func TestDynamoDBQuotaRepository_AllMethods(t *testing.T) {
	ctx := context.Background()
	repo := newMemoryQuotaRepository(1000000)

	// Config
	_ = repo.SetServiceLimit(ctx, "svc-wrap", 200.0, "payg")
	sCfg, _ := repo.GetServiceConfig(ctx, "svc-wrap")
	if sCfg == nil || sCfg.CostLimit != 200.0 {
		t.Errorf("unexpected service config")
	}

	_ = repo.SetTenantLimit(ctx, "svc-wrap", "t-wrap", 100.0, "capped")
	tCfg, _ := repo.GetTenantConfig(ctx, "svc-wrap", "t-wrap")
	if tCfg == nil || tCfg.CostLimit != 100.0 {
		t.Errorf("unexpected tenant config")
	}

	// Cost & Usage
	_ = repo.IncrementCost(ctx, "svc-wrap", "t-wrap", "2026-09", 100, 100, 0.02)
	cost, tokens, _ := repo.GetServiceCost(ctx, "svc-wrap", "2026-09")
	if tokens != 200 || cost != 0.02 {
		t.Errorf("unexpected service cost/tokens: %f, %d", cost, tokens)
	}
	tCost, tTokens, _ := repo.GetTenantCost(ctx, "svc-wrap", "t-wrap", "2026-09")
	if tTokens != 200 || tCost != 0.02 {
		t.Errorf("unexpected tenant cost/tokens: %f, %d", tCost, tTokens)
	}

	_ = repo.ResetCost(ctx, "svc-wrap", "t-wrap", "2026-09", 0.5, 500)
	_ = repo.RecordUsage(ctx, "svc-wrap", "t-wrap", "2026-09", "fast", 100, 100, 0.02, "v1")
	u, _ := repo.GetTenantUsage(ctx, "svc-wrap", "t-wrap", "2026-09")
	if u == nil || u.TotalTokens != 700 {
		t.Errorf("unexpected tenant usage, got tokens: %d", u.TotalTokens)
	}

	r, _ := repo.GetServiceMonthlyUsage(ctx, "svc-wrap", "2026-09")
	if r == nil || r.TotalTokens != 700 {
		t.Errorf("unexpected service monthly report, got tokens: %d", r.TotalTokens)
	}

	allU, _ := repo.GetAllTenantsUsageByMonth(ctx, "2026-09")
	if len(allU) != 1 {
		t.Errorf("unexpected all tenants usage")
	}

	// Lock & Notification & Ping
	ok, _ := repo.AcquireLock(ctx, "wrap-lock", 60)
	if !ok {
		t.Errorf("expected lock acquired")
	}
	_ = repo.ReleaseLock(ctx, "wrap-lock")

	ntf := &entity.Notification{Title: "WrapTitle", Message: "WrapMsg"}
	_ = repo.SaveNotification(ctx, ntf)
	ntfs, _ := repo.ListNotifications(ctx, 10)
	if len(ntfs) != 1 {
		t.Errorf("unexpected notifications length")
	}

	_ = repo.Ping(ctx)

	// DeleteTenantData
	if err := repo.DeleteTenantData(ctx, "svc-wrap", "t-wrap"); err != nil {
		t.Fatalf("failed to delete tenant data: %v", err)
	}
	delCfg, _ := repo.GetTenantConfig(ctx, "svc-wrap", "t-wrap")
	if delCfg != nil {
		t.Errorf("expected tenant config to be deleted, got %v", delCfg)
	}
	delCost, delTokens, _ := repo.GetTenantCost(ctx, "svc-wrap", "t-wrap", "2026-09")
	if delCost != 0 || delTokens != 0 {
		t.Errorf("expected zero cost and tokens after delete, got cost=%f, tokens=%d", delCost, delTokens)
	}

	// DeleteServiceData
	_ = repo.SetServiceLimit(ctx, "svc-wrap", 500.0, "payg")
	if err := repo.DeleteServiceData(ctx, "svc-wrap"); err != nil {
		t.Fatalf("failed to delete service data: %v", err)
	}
	delSvcCfg, _ := repo.GetServiceConfig(ctx, "svc-wrap")
	if delSvcCfg != nil {
		t.Errorf("expected service config to be deleted, got %v", delSvcCfg)
	}
}

func TestMemoryQuotaRepository_ConcurrencyIntegrity(t *testing.T) {
	ctx := context.Background()
	repo := newMemoryQuotaRepository(1000000)

	serviceID := "svc-concurrency"
	tenantID := "tenant-concurrency"
	month := "2026-10"
	model := "anthropic.claude-3-haiku-20240307-v1:0"

	const workers = 50
	const iterationsPerWorker = 20
	// 50 * 20 = 1000 回
	// 各回: prompt=10, completion=20 -> total=30 tokens, cost=0.005

	var wg sync.WaitGroup
	wg.Add(workers)

	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			for j := 0; j < iterationsPerWorker; j++ {
				err := repo.IncrementTenantUsage(ctx, serviceID, tenantID, month, model, 10, 20, 0.005)
				if err != nil {
					t.Errorf("IncrementTenantUsage error: %v", err)
				}
			}
		}()
	}

	wg.Wait()

	usage, err := repo.GetTenantUsage(ctx, serviceID, tenantID, month)
	if err != nil {
		t.Fatalf("unexpected error getting usage: %v", err)
	}

	expectedTokens := int64(workers * iterationsPerWorker * 30) // 30,000
	expectedCost := float64(workers*iterationsPerWorker) * 0.005 // 5.0

	if usage.TotalTokens != expectedTokens {
		t.Errorf("expected TotalTokens = %d, got %d", expectedTokens, usage.TotalTokens)
	}

	// 浮動小数点数誤差を許容
	diff := usage.TotalCost - expectedCost
	if diff < -0.0001 || diff > 0.0001 {
		t.Errorf("expected TotalCost = %f, got %f", expectedCost, usage.TotalCost)
	}

	// モデル別内訳も検証
	cleanModel := "anthropic_claude-3-haiku-20240307-v1:0"
	modelUsage, ok := usage.Models[cleanModel]
	if !ok {
		t.Fatalf("expected model %s in usage models", cleanModel)
	}
	if modelUsage.TotalTokens != expectedTokens {
		t.Errorf("expected model TotalTokens = %d, got %d", expectedTokens, modelUsage.TotalTokens)
	}
}

type mockDynamoClient struct {
	updateInputs []*dynamodb.UpdateItemInput
	deleteInputs []*dynamodb.DeleteItemInput
	queryInputs  []*dynamodb.QueryInput
	updateErrAt  int // 1-indexed call that returns an error (0 = never)
	queryHandler func(params *dynamodb.QueryInput) (*dynamodb.QueryOutput, error)
}

func (m *mockDynamoClient) GetItem(ctx context.Context, params *dynamodb.GetItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error) {
	return &dynamodb.GetItemOutput{}, nil
}

func (m *mockDynamoClient) PutItem(ctx context.Context, params *dynamodb.PutItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error) {
	return &dynamodb.PutItemOutput{}, nil
}

func (m *mockDynamoClient) UpdateItem(ctx context.Context, params *dynamodb.UpdateItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error) {
	m.updateInputs = append(m.updateInputs, params)
	if m.updateErrAt > 0 && len(m.updateInputs) == m.updateErrAt {
		return nil, errors.New("mock update error")
	}
	return &dynamodb.UpdateItemOutput{}, nil
}

func (m *mockDynamoClient) DeleteItem(ctx context.Context, params *dynamodb.DeleteItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.DeleteItemOutput, error) {
	m.deleteInputs = append(m.deleteInputs, params)
	return &dynamodb.DeleteItemOutput{}, nil
}

func (m *mockDynamoClient) Query(ctx context.Context, params *dynamodb.QueryInput, optFns ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error) {
	m.queryInputs = append(m.queryInputs, params)
	if m.queryHandler != nil {
		return m.queryHandler(params)
	}
	return &dynamodb.QueryOutput{}, nil
}

func (m *mockDynamoClient) Scan(ctx context.Context, params *dynamodb.ScanInput, optFns ...func(*dynamodb.Options)) (*dynamodb.ScanOutput, error) {
	return &dynamodb.ScanOutput{}, nil
}

func (m *mockDynamoClient) BatchGetItem(ctx context.Context, params *dynamodb.BatchGetItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.BatchGetItemOutput, error) {
	return &dynamodb.BatchGetItemOutput{}, nil
}

func (m *mockDynamoClient) DescribeTable(ctx context.Context, params *dynamodb.DescribeTableInput, optFns ...func(*dynamodb.Options)) (*dynamodb.DescribeTableOutput, error) {
	return &dynamodb.DescribeTableOutput{}, nil
}

func TestDynamoDBQuotaRepository_IncrementTenantUsage_Atomic(t *testing.T) {
	ctx := context.Background()
	mockClient := &mockDynamoClient{}
	repo := &dynamodbQuotaRepository{
		client:    mockClient,
		tableName: "kura-test-table",
		fallback:  newMemoryQuotaRepository(100000),
	}

	err := repo.IncrementTenantUsage(ctx, "svc-1", "tenant-1", "2026-10", "gpt-4o.mini", 100, 50, 0.015)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(mockClient.updateInputs) != 3 {
		t.Fatalf("expected 3 UpdateItem calls (top-level + model init + model add), got %d", len(mockClient.updateInputs))
	}

	topExpr := aws.ToString(mockClient.updateInputs[0].UpdateExpression)
	if !strings.Contains(topExpr, "ADD total_tokens :tokens, total_cost :cost") {
		t.Errorf("expected atomic ADD expression on top-level update, got: %s", topExpr)
	}

	initExpr := aws.ToString(mockClient.updateInputs[1].UpdateExpression)
	if !strings.Contains(initExpr, "if_not_exists(models.#model, :emptyModel)") {
		t.Errorf("expected model init if_not_exists expression, got: %s", initExpr)
	}
	if got := mockClient.updateInputs[1].ExpressionAttributeNames["#model"]; got != "gpt-4o_mini" {
		t.Errorf("expected sanitized model name gpt-4o_mini, got: %s", got)
	}

	addExpr := aws.ToString(mockClient.updateInputs[2].UpdateExpression)
	if !strings.Contains(addExpr, "models.#model.total_tokens = models.#model.total_tokens + :tTokens") {
		t.Errorf("expected atomic model increment expression, got: %s", addExpr)
	}

	// updateModelUsage 失敗時にエラーが握り潰されず返却されることを検証
	mockErrClient := &mockDynamoClient{updateErrAt: 3}
	errRepo := &dynamodbQuotaRepository{
		client:    mockErrClient,
		tableName: "kura-test-table",
		fallback:  newMemoryQuotaRepository(100000),
	}
	if err := errRepo.IncrementTenantUsage(ctx, "svc-1", "tenant-1", "2026-10", "gpt-4o", 10, 20, 0.001); err == nil {
		t.Errorf("expected error when updateModelUsage increment fails, got nil")
	}
}

func TestDynamoDBQuotaRepository_ResetCost_Atomic(t *testing.T) {
	ctx := context.Background()
	mockClient := &mockDynamoClient{}
	repo := &dynamodbQuotaRepository{
		client:    mockClient,
		tableName: "kura-test-table",
		fallback:  newMemoryQuotaRepository(100000),
	}

	if err := repo.ResetCost(ctx, "svc-1", "tenant-1", "2026-10", 1.25, 500); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(mockClient.updateInputs) != 1 {
		t.Fatalf("expected 1 UpdateItem call, got %d", len(mockClient.updateInputs))
	}
	expr := aws.ToString(mockClient.updateInputs[0].UpdateExpression)
	if !strings.Contains(expr, "SET total_cost = :cost, total_tokens = :tokens") {
		t.Errorf("expected atomic SET expression in ResetCost, got: %s", expr)
	}
}

func TestDynamoDBQuotaRepository_DeleteServiceData_DeletesCatalogAndTenantMetadata(t *testing.T) {
	ctx := context.Background()
	serviceID := "svc-cleanup"
	tenantsCatPK := entity.BuildTenantsCatalogPK(serviceID)

	mockClient := &mockDynamoClient{
		queryHandler: func(params *dynamodb.QueryInput) (*dynamodb.QueryOutput, error) {
			if aws.ToString(params.IndexName) == GSIServiceUsage {
				return &dynamodb.QueryOutput{
					Items: []map[string]types.AttributeValue{
						{
							"pk": &types.AttributeValueMemberS{Value: entity.BuildPK(serviceID, "tenant-a")},
							"sk": &types.AttributeValueMemberS{Value: entity.BuildSK("2026-10")},
						},
					},
				}, nil
			}
			if pkAttr, ok := params.ExpressionAttributeValues[":pk"].(*types.AttributeValueMemberS); ok && pkAttr.Value == tenantsCatPK {
				return &dynamodb.QueryOutput{
					Items: []map[string]types.AttributeValue{
						{
							"pk":        &types.AttributeValueMemberS{Value: tenantsCatPK},
							"sk":        &types.AttributeValueMemberS{Value: entity.BuildTenantsCatalogSK("tenant-a")},
							"tenant_id": &types.AttributeValueMemberS{Value: "tenant-a"},
						},
					},
				}, nil
			}
			return &dynamodb.QueryOutput{}, nil
		},
	}

	repo := &dynamodbQuotaRepository{
		client:    mockClient,
		tableName: "kura-test-table",
		fallback:  newMemoryQuotaRepository(100000),
	}

	if err := repo.DeleteServiceData(ctx, serviceID); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	deletedKeys := make(map[string]bool)
	for _, del := range mockClient.deleteInputs {
		pk := del.Key["pk"].(*types.AttributeValueMemberS).Value
		sk := del.Key["sk"].(*types.AttributeValueMemberS).Value
		deletedKeys[pk+"|"+sk] = true
	}

	expectedKeys := []string{
		entity.BuildServiceMetadataPK(serviceID) + "|" + entity.BuildServiceMetadataSK(),
		entity.BuildServicesCatalogPK() + "|" + entity.BuildServicesCatalogSK(serviceID),
		tenantsCatPK + "|" + entity.BuildTenantsCatalogSK("tenant-a"),
		entity.BuildTenantMetadataPK(serviceID, "tenant-a") + "|" + entity.BuildTenantMetadataSK(),
		entity.BuildPK(serviceID, "tenant-a") + "|" + entity.BuildSK("2026-10"),
	}
	for _, k := range expectedKeys {
		if !deletedKeys[k] {
			t.Errorf("expected DeleteItem for key %q, but not found in deleted keys: %v", k, deletedKeys)
		}
	}
}

