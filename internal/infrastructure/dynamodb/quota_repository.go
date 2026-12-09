package dynamodb

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/kanmon-hq/kura/internal/domain/entity"
	"github.com/kanmon-hq/kura/internal/domain/repository"
)

type dynamoClientAPI interface {
	GetItem(ctx context.Context, params *dynamodb.GetItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error)
	PutItem(ctx context.Context, params *dynamodb.PutItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error)
	UpdateItem(ctx context.Context, params *dynamodb.UpdateItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.UpdateItemOutput, error)
	DeleteItem(ctx context.Context, params *dynamodb.DeleteItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.DeleteItemOutput, error)
	Query(ctx context.Context, params *dynamodb.QueryInput, optFns ...func(*dynamodb.Options)) (*dynamodb.QueryOutput, error)
	Scan(ctx context.Context, params *dynamodb.ScanInput, optFns ...func(*dynamodb.Options)) (*dynamodb.ScanOutput, error)
	BatchGetItem(ctx context.Context, params *dynamodb.BatchGetItemInput, optFns ...func(*dynamodb.Options)) (*dynamodb.BatchGetItemOutput, error)
	DescribeTable(ctx context.Context, params *dynamodb.DescribeTableInput, optFns ...func(*dynamodb.Options)) (*dynamodb.DescribeTableOutput, error)
}

type dynamodbQuotaRepository struct {
	client    dynamoClientAPI
	tableName string
	fallback  *memoryQuotaRepository
}

type memoryQuotaRepository struct {
	mu             sync.RWMutex
	tenantUsages   map[string]*entity.TenantMonthlyUsage // pk:sk -> TenantMonthlyUsage
	locks          map[string]time.Time                  // lockKey -> expiration
	serviceConfigs map[string]*entity.ServiceConfig      // serviceID -> ServiceConfig
	tenantConfigs  map[string]*entity.TenantConfig       // serviceID:tenantID -> TenantConfig
	notifications  []*entity.Notification                // アプリ内通知リスト
	defaultQuota   int64
}

// NewQuotaRepository は DynamoDB クライアントを初期化し、QuotaRepository 実装を返す。
// 認証情報は環境変数（AWS_ACCESS_KEY_ID等）または IAM ロール（ECS TaskRole / IRSA）から
// AWS SDK 標準チェーンにより自動解決される。
func NewQuotaRepository(endpoint, region, tableName string, defaultQuota int64) repository.QuotaRepository {
	memRepo := newMemoryQuotaRepository(defaultQuota)

	if region == "" {
		region = "ap-northeast-1"
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	if err != nil {
		log.Printf("[WARN] Failed to load AWS config: %v. Falling back to in-memory store.", err)
		return memRepo
	}

	clientOpts := []func(*dynamodb.Options){}
	if endpoint != "" {
		clientOpts = append(clientOpts, func(o *dynamodb.Options) {
			o.BaseEndpoint = aws.String(endpoint)
		})
	}
	client := dynamodb.NewFromConfig(cfg, clientOpts...)

	log.Printf("[INFO] Initialized DynamoDB Quota Repository (Endpoint: %s, Region: %s, Table: %s)", endpoint, region, tableName)
	return &dynamodbQuotaRepository{
		client:    client,
		tableName: tableName,
		fallback:  memRepo,
	}
}

// GSIServiceUsage はサービス別月次集計用グローバルセカンダリインデックス名
const GSIServiceUsage = "GSI_ServiceUsage"

// --- DynamoDB Implementation ---



func (r *dynamodbQuotaRepository) GetTenantUsage(ctx context.Context, serviceID, tenantID, month string) (*entity.TenantMonthlyUsage, error) {
	pk := entity.BuildPK(serviceID, tenantID)
	sk := entity.BuildSK(month)

	out, err := r.client.GetItem(ctx, &dynamodb.GetItemInput{
		TableName: aws.String(r.tableName),
		Key: map[string]types.AttributeValue{
			"pk": &types.AttributeValueMemberS{Value: pk},
			"sk": &types.AttributeValueMemberS{Value: sk},
		},
	})
	if err != nil {
		log.Printf("[WARN] DynamoDB GetItem error, fallback to memory: %v", err)
		return r.fallback.GetTenantUsage(ctx, serviceID, tenantID, month)
	}

	if out.Item == nil {
		return &entity.TenantMonthlyUsage{
			PK:          pk,
			SK:          sk,
			ServiceID:   serviceID,
			TenantID:    tenantID,
			Month:       month,
			TotalTokens: 0,
			TotalCost:   0,
			Models:      make(map[string]*entity.ModelUsage),
		}, nil
	}

	var usage entity.TenantMonthlyUsage
	if err := attributevalue.UnmarshalMap(out.Item, &usage); err != nil {
		return nil, fmt.Errorf("failed to unmarshal DynamoDB item: %w", err)
	}
	if usage.Models == nil {
		usage.Models = make(map[string]*entity.ModelUsage)
	}
	return &usage, nil
}

func (r *dynamodbQuotaRepository) IncrementTenantUsage(
	ctx context.Context,
	serviceID, tenantID, month string,
	model string,
	promptTokens, completionTokens int64,
	cost float64,
) error {
	pk := entity.BuildPK(serviceID, tenantID)
	sk := entity.BuildSK(month)
	totalTokens := promptTokens + completionTokens
	ttl := time.Now().AddDate(0, 0, 90).Unix()
	now := time.Now().UTC().Format(time.RFC3339)
	cleanModel := strings.ReplaceAll(model, ".", "_")

	// 1. トップレベルのトークン数・コストのアトミック加算 (UpdateItem)
	updateInput := &dynamodb.UpdateItemInput{
		TableName: aws.String(r.tableName),
		Key: map[string]types.AttributeValue{
			"pk": &types.AttributeValueMemberS{Value: pk},
			"sk": &types.AttributeValueMemberS{Value: sk},
		},
		UpdateExpression: aws.String("SET updated_at = :now, #ttl = :ttl, service_id = if_not_exists(service_id, :serviceID), tenant_id = if_not_exists(tenant_id, :tenantID), #month = if_not_exists(#month, :month), models = if_not_exists(models, :emptyMap) ADD total_tokens :tokens, total_cost :cost"),
		ExpressionAttributeNames: map[string]string{
			"#ttl":   "ttl",
			"#month": "month",
		},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":now":       &types.AttributeValueMemberS{Value: now},
			":ttl":       &types.AttributeValueMemberN{Value: strconv.FormatInt(ttl, 10)},
			":serviceID": &types.AttributeValueMemberS{Value: serviceID},
			":tenantID":  &types.AttributeValueMemberS{Value: tenantID},
			":month":     &types.AttributeValueMemberS{Value: month},
			":tokens":    &types.AttributeValueMemberN{Value: strconv.FormatInt(totalTokens, 10)},
			":cost":      &types.AttributeValueMemberN{Value: strconv.FormatFloat(cost, 'f', -1, 64)},
			":emptyMap":  &types.AttributeValueMemberM{Value: make(map[string]types.AttributeValue)},
		},
	}

	_, err := r.client.UpdateItem(ctx, updateInput)
	if err != nil {
		log.Printf("[WARN] DynamoDB UpdateItem atomic counter error, fallback to memory: %v", err)
		return r.fallback.IncrementTenantUsage(ctx, serviceID, tenantID, month, model, promptTokens, completionTokens, cost)
	}

	// 2. モデル別内訳の安全なアトミック加算
	var modelErr error
	if cleanModel != "" && cleanModel != "total" {
		modelErr = r.updateModelUsage(ctx, pk, sk, cleanModel, promptTokens, completionTokens, totalTokens, cost)
	}

	// フォールバックインメモリにも同期反映
	_ = r.fallback.IncrementTenantUsage(ctx, serviceID, tenantID, month, model, promptTokens, completionTokens, cost)
	return modelErr
}

func (r *dynamodbQuotaRepository) updateModelUsage(
	ctx context.Context,
	pk, sk, cleanModel string,
	promptTokens, completionTokens, totalTokens int64,
	cost float64,
) error {
	// モデル個別オブジェクトが未初期化の場合はゼロ値で初期化
	initInput := &dynamodb.UpdateItemInput{
		TableName: aws.String(r.tableName),
		Key: map[string]types.AttributeValue{
			"pk": &types.AttributeValueMemberS{Value: pk},
			"sk": &types.AttributeValueMemberS{Value: sk},
		},
		UpdateExpression: aws.String("SET models.#model = if_not_exists(models.#model, :emptyModel)"),
		ExpressionAttributeNames: map[string]string{
			"#model": cleanModel,
		},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":emptyModel": &types.AttributeValueMemberM{
				Value: map[string]types.AttributeValue{
					"prompt_tokens":     &types.AttributeValueMemberN{Value: "0"},
					"completion_tokens": &types.AttributeValueMemberN{Value: "0"},
					"total_tokens":      &types.AttributeValueMemberN{Value: "0"},
					"cost":              &types.AttributeValueMemberN{Value: "0"},
				},
			},
		},
	}
	if _, err := r.client.UpdateItem(ctx, initInput); err != nil {
		log.Printf("[WARN] DynamoDB updateModelUsage init error (pk=%s, model=%s): %v", pk, cleanModel, err)
		return fmt.Errorf("failed to initialize model usage in dynamodb: %w", err)
	}

	// モデル別数値をアトミック加算
	addInput := &dynamodb.UpdateItemInput{
		TableName: aws.String(r.tableName),
		Key: map[string]types.AttributeValue{
			"pk": &types.AttributeValueMemberS{Value: pk},
			"sk": &types.AttributeValueMemberS{Value: sk},
		},
		UpdateExpression: aws.String("SET models.#model.prompt_tokens = models.#model.prompt_tokens + :pTokens, models.#model.completion_tokens = models.#model.completion_tokens + :cTokens, models.#model.total_tokens = models.#model.total_tokens + :tTokens, models.#model.cost = models.#model.cost + :cost"),
		ExpressionAttributeNames: map[string]string{
			"#model": cleanModel,
		},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":pTokens": &types.AttributeValueMemberN{Value: strconv.FormatInt(promptTokens, 10)},
			":cTokens": &types.AttributeValueMemberN{Value: strconv.FormatInt(completionTokens, 10)},
			":tTokens": &types.AttributeValueMemberN{Value: strconv.FormatInt(totalTokens, 10)},
			":cost":    &types.AttributeValueMemberN{Value: strconv.FormatFloat(cost, 'f', -1, 64)},
		},
	}
	if _, err := r.client.UpdateItem(ctx, addInput); err != nil {
		log.Printf("[WARN] DynamoDB updateModelUsage increment error (pk=%s, model=%s): %v", pk, cleanModel, err)
		return fmt.Errorf("failed to increment model usage in dynamodb: %w", err)
	}
	return nil
}

func (r *dynamodbQuotaRepository) GetServiceConfigs(ctx context.Context, serviceIDs []string) (map[string]*entity.ServiceConfig, error) {
	if len(serviceIDs) == 0 {
		return make(map[string]*entity.ServiceConfig), nil
	}

	// Deduplicate serviceIDs
	uniqueIDs := make(map[string]bool)
	for _, id := range serviceIDs {
		uniqueIDs[id] = true
	}
	var dedupedIDs []string
	for id := range uniqueIDs {
		dedupedIDs = append(dedupedIDs, id)
	}

	result := make(map[string]*entity.ServiceConfig)

	// BatchGetItem max is 100 items per request
	const maxBatchSize = 100
	for i := 0; i < len(dedupedIDs); i += maxBatchSize {
		end := i + maxBatchSize
		if end > len(dedupedIDs) {
			end = len(dedupedIDs)
		}
		chunk := dedupedIDs[i:end]

		keys := make([]map[string]types.AttributeValue, 0, len(chunk))
		for _, id := range chunk {
			keys = append(keys, map[string]types.AttributeValue{
				"pk": &types.AttributeValueMemberS{Value: entity.BuildServiceMetadataPK(id)},
				"sk": &types.AttributeValueMemberS{Value: entity.BuildServiceMetadataSK()},
			})
		}

		out, err := r.client.BatchGetItem(ctx, &dynamodb.BatchGetItemInput{
			RequestItems: map[string]types.KeysAndAttributes{
				r.tableName: {
					Keys: keys,
				},
			},
		})
		if err != nil {
			log.Printf("[WARN] DynamoDB GetServiceConfigs error in batch, fallback to memory: %v", err)
			memConfigs, _ := r.fallback.GetServiceConfigs(ctx, chunk)
			for k, v := range memConfigs {
				result[k] = v
			}
			continue
		}

		items := out.Responses[r.tableName]
		for _, item := range items {
			var cfg entity.ServiceConfig
			if err := attributevalue.UnmarshalMap(item, &cfg); err == nil {
				result[cfg.ServiceID] = &cfg
			}
		}

		// Handle unprocessed keys robustly by falling back to memory for those specific keys
		if len(out.UnprocessedKeys) > 0 {
			if keysAttr, ok := out.UnprocessedKeys[r.tableName]; ok {
				var unprocessedIDs []string
				for _, keyMap := range keysAttr.Keys {
					if pkAttr, pkOk := keyMap["pk"]; pkOk {
						if pkStr, pkIsStr := pkAttr.(*types.AttributeValueMemberS); pkIsStr {
							// pk format is "SERVICE#" + serviceID
							if strings.HasPrefix(pkStr.Value, "SERVICE#") {
								unprocessedIDs = append(unprocessedIDs, strings.TrimPrefix(pkStr.Value, "SERVICE#"))
							}
						}
					}
				}
				if len(unprocessedIDs) > 0 {
					log.Printf("[WARN] DynamoDB GetServiceConfigs had %d unprocessed keys, fallback to memory", len(unprocessedIDs))
					memConfigs, _ := r.fallback.GetServiceConfigs(ctx, unprocessedIDs)
					for k, v := range memConfigs {
						result[k] = v
					}
				}
			}
		}
	}

	return result, nil
}

func (r *dynamodbQuotaRepository) GetServiceConfig(ctx context.Context, serviceID string) (*entity.ServiceConfig, error) {
	out, err := r.client.GetItem(ctx, &dynamodb.GetItemInput{
		TableName: aws.String(r.tableName),
		Key: map[string]types.AttributeValue{
			"pk": &types.AttributeValueMemberS{Value: entity.BuildServiceMetadataPK(serviceID)},
			"sk": &types.AttributeValueMemberS{Value: entity.BuildServiceMetadataSK()},
		},
	})
	if err != nil {
		log.Printf("[WARN] DynamoDB GetServiceConfig error, fallback to memory: %v", err)
		return r.fallback.GetServiceConfig(ctx, serviceID)
	}
	if len(out.Item) == 0 {
		return r.fallback.GetServiceConfig(ctx, serviceID)
	}

	var cfg entity.ServiceConfig
	if err := attributevalue.UnmarshalMap(out.Item, &cfg); err != nil {
		return nil, fmt.Errorf("failed to unmarshal service config: %w", err)
	}
	return &cfg, nil
}

func (r *dynamodbQuotaRepository) SetServiceConfig(ctx context.Context, cfg *entity.ServiceConfig) error {
	cfg.PK = entity.BuildServiceMetadataPK(cfg.ServiceID)
	cfg.SK = entity.BuildServiceMetadataSK()
	cfg.UpdatedAt = time.Now().UTC()

	item, err := attributevalue.MarshalMap(cfg)
	if err != nil {
		return fmt.Errorf("failed to marshal service config: %w", err)
	}

	_, err = r.client.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: aws.String(r.tableName),
		Item:      item,
	})
	if err != nil {
		log.Printf("[WARN] DynamoDB SetServiceConfig error, fallback to memory: %v", err)
		return r.fallback.SetServiceConfig(ctx, cfg)
	}

	// サービスカタログレコード (PK: SERVICES, SK: SERVICE#<serviceID>) も保存 (Query で O(1) 取得用)
	catalogSummary := &entity.ServiceSummary{
		ServiceID:   cfg.ServiceID,
		BillingType: cfg.BillingType,
		CostLimit:   cfg.CostLimit,
		UpdatedAt:   cfg.UpdatedAt,
	}
	catalogItem, _ := attributevalue.MarshalMap(catalogSummary)
	if catalogItem != nil {
		catalogItem["pk"] = &types.AttributeValueMemberS{Value: entity.BuildServicesCatalogPK()}
		catalogItem["sk"] = &types.AttributeValueMemberS{Value: entity.BuildServicesCatalogSK(cfg.ServiceID)}
		_, _ = r.client.PutItem(ctx, &dynamodb.PutItemInput{
			TableName: aws.String(r.tableName),
			Item:      catalogItem,
		})
	}

	_ = r.fallback.SetServiceConfig(ctx, cfg)
	return nil
}

func (r *dynamodbQuotaRepository) SetServiceLimit(
	ctx context.Context,
	serviceID string,
	costLimit float64,
	billingType string,
) error {
	// 1. 永続マスター設定 (SERVICE#<service_id> / METADATA) を保存
	svcConfig := &entity.ServiceConfig{
		ServiceID:   serviceID,
		BillingType: billingType,
		CostLimit:   costLimit,
	}
	_ = r.SetServiceConfig(ctx, svcConfig)

	// 注: TenantMonthlyUsage は純粋な使用量集計レコードのため、不要な上限値カラムは書き込まない

	// インメモリフォールバックにも反映
	return r.fallback.SetServiceLimit(ctx, serviceID, costLimit, billingType)
}

func (r *dynamodbQuotaRepository) GetTenantConfig(ctx context.Context, serviceID, tenantID string) (*entity.TenantConfig, error) {
	pk := entity.BuildTenantMetadataPK(serviceID, tenantID)
	sk := entity.BuildTenantMetadataSK()

	out, err := r.client.GetItem(ctx, &dynamodb.GetItemInput{
		TableName: aws.String(r.tableName),
		Key: map[string]types.AttributeValue{
			"pk": &types.AttributeValueMemberS{Value: pk},
			"sk": &types.AttributeValueMemberS{Value: sk},
		},
	})
	if err != nil {
		log.Printf("[WARN] DynamoDB GetTenantConfig error, fallback to memory: %v", err)
		return r.fallback.GetTenantConfig(ctx, serviceID, tenantID)
	}
	if len(out.Item) == 0 {
		return r.fallback.GetTenantConfig(ctx, serviceID, tenantID)
	}

	var cfg entity.TenantConfig
	if err := attributevalue.UnmarshalMap(out.Item, &cfg); err != nil {
		return nil, fmt.Errorf("failed to unmarshal tenant config: %w", err)
	}
	return &cfg, nil
}

func (r *dynamodbQuotaRepository) SetTenantConfig(ctx context.Context, cfg *entity.TenantConfig) error {
	cfg.PK = entity.BuildTenantMetadataPK(cfg.ServiceID, cfg.TenantID)
	cfg.SK = entity.BuildTenantMetadataSK()
	cfg.UpdatedAt = time.Now().UTC()

	item, err := attributevalue.MarshalMap(cfg)
	if err != nil {
		return fmt.Errorf("failed to marshal tenant config: %w", err)
	}

	_, err = r.client.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: aws.String(r.tableName),
		Item:      item,
	})
	if err != nil {
		log.Printf("[WARN] DynamoDB SetTenantConfig error, fallback to memory: %v", err)
		return r.fallback.SetTenantConfig(ctx, cfg)
	}

	// テナントカタログレコード (PK: SERVICE#<svc>#TENANTS, SK: TENANT#<tenantID>) も保存
	tenantSummary := &entity.TenantSummary{
		ServiceID:   cfg.ServiceID,
		TenantID:    cfg.TenantID,
		BillingType: cfg.BillingType,
		CostLimit:   cfg.CostLimit,
		UpdatedAt:   cfg.UpdatedAt,
	}
	tItem, _ := attributevalue.MarshalMap(tenantSummary)
	if tItem != nil {
		tItem["pk"] = &types.AttributeValueMemberS{Value: entity.BuildTenantsCatalogPK(cfg.ServiceID)}
		tItem["sk"] = &types.AttributeValueMemberS{Value: entity.BuildTenantsCatalogSK(cfg.TenantID)}
		_, _ = r.client.PutItem(ctx, &dynamodb.PutItemInput{
			TableName: aws.String(r.tableName),
			Item:      tItem,
		})
	}

	// 親サービスのカタログも存在を担保
	svcSummary := &entity.ServiceSummary{
		ServiceID:   cfg.ServiceID,
		BillingType: "capped",
		CostLimit:   0,
		UpdatedAt:   cfg.UpdatedAt,
	}
	svcItem, _ := attributevalue.MarshalMap(svcSummary)
	if svcItem != nil {
		svcItem["pk"] = &types.AttributeValueMemberS{Value: entity.BuildServicesCatalogPK()}
		svcItem["sk"] = &types.AttributeValueMemberS{Value: entity.BuildServicesCatalogSK(cfg.ServiceID)}
		_, _ = r.client.PutItem(ctx, &dynamodb.PutItemInput{
			TableName:           aws.String(r.tableName),
			Item:                svcItem,
			ConditionExpression: aws.String("attribute_not_exists(pk)"),
		})
	}

	_ = r.fallback.SetTenantConfig(ctx, cfg)
	return nil
}

func (r *dynamodbQuotaRepository) SetTenantLimit(
	ctx context.Context,
	serviceID, tenantID string,
	costLimit float64,
	billingType string,
) error {
	if tenantID == "" {
		return r.SetServiceLimit(ctx, serviceID, costLimit, billingType)
	}
	cfg := &entity.TenantConfig{
		ServiceID:   serviceID,
		TenantID:    tenantID,
		BillingType: billingType,
		CostLimit:   costLimit,
	}
	return r.SetTenantConfig(ctx, cfg)
}

func (r *dynamodbQuotaRepository) GetServiceMonthlyUsage(ctx context.Context, serviceID, month string) (*entity.ServiceMonthlyReport, error) {
	keyCond := "service_id = :svc AND #m = :month"
	exprAttrNames := map[string]string{
		"#m": "month",
	}
	exprAttrVals := map[string]types.AttributeValue{
		":svc":   &types.AttributeValueMemberS{Value: serviceID},
		":month": &types.AttributeValueMemberS{Value: month},
	}

	// GSI_ServiceUsage に対する高効率な Query を実行 (Scan による全件走査コストを完全撤廃)
	out, err := r.client.Query(ctx, &dynamodb.QueryInput{
		TableName:                 aws.String(r.tableName),
		IndexName:                 aws.String(GSIServiceUsage),
		KeyConditionExpression:    aws.String(keyCond),
		ExpressionAttributeNames:  exprAttrNames,
		ExpressionAttributeValues: exprAttrVals,
	})
	if err != nil {
		log.Printf("[WARN] DynamoDB Query via GSI error (falling back to Scan/Memory): %v", err)
		// GSI 未作成・更新中のフェイルセーフとして Scan を試行
		scanOut, scanErr := r.client.Scan(ctx, &dynamodb.ScanInput{
			TableName:                 aws.String(r.tableName),
			FilterExpression:          aws.String("service_id = :svc AND #m = :month"),
			ExpressionAttributeNames:  exprAttrNames,
			ExpressionAttributeValues: exprAttrVals,
		})
		if scanErr != nil {
			return r.fallback.GetServiceMonthlyUsage(ctx, serviceID, month)
		}
		out = &dynamodb.QueryOutput{
			Items: scanOut.Items,
		}
	}

	report := &entity.ServiceMonthlyReport{
		ServiceID: serviceID,
		Month:     month,
		Models:    make(map[string]*entity.ServiceReportModel),
		Tenants:   make(map[string]*entity.TenantReportItem),
	}

	for _, item := range out.Items {
		var usage entity.TenantMonthlyUsage
		if err := attributevalue.UnmarshalMap(item, &usage); err == nil {
			aggregateUsageIntoReport(report, &usage)
		}
	}

	// サービスマスター設定から CostLimit と BillingType を反映
	if svcConfig, _ := r.GetServiceConfig(ctx, serviceID); svcConfig != nil {
		report.CostLimit = svcConfig.CostLimit
		report.BillingType = svcConfig.BillingType
	}

	return report, nil
}

func (r *dynamodbQuotaRepository) AcquireLock(ctx context.Context, lockKey string, ttlSeconds int64) (bool, error) {
	pk := "LOCK#" + lockKey
	sk := "LOCK"
	now := time.Now()
	ttl := now.Add(time.Duration(ttlSeconds) * time.Second).Unix()

	item := map[string]types.AttributeValue{
		"pk":         &types.AttributeValueMemberS{Value: pk},
		"sk":         &types.AttributeValueMemberS{Value: sk},
		"lock_key":   &types.AttributeValueMemberS{Value: lockKey},
		"created_at": &types.AttributeValueMemberS{Value: now.UTC().Format(time.RFC3339)},
		"ttl":        &types.AttributeValueMemberN{Value: strconv.FormatInt(ttl, 10)},
	}

	_, err := r.client.PutItem(ctx, &dynamodb.PutItemInput{
		TableName:           aws.String(r.tableName),
		Item:                item,
		ConditionExpression: aws.String("attribute_not_exists(pk)"),
	})
	if err != nil {
		var condErr *types.ConditionalCheckFailedException
		if errors.As(err, &condErr) {
			// 既に他コンテナによってロック獲得済み（正常なスキップ）
			return false, nil
		}
		log.Printf("[WARN] DynamoDB AcquireLock error: %v, trying fallback", err)
		return r.fallback.AcquireLock(ctx, lockKey, ttlSeconds)
	}

	// フォールバックインメモリにも登録
	_, _ = r.fallback.AcquireLock(ctx, lockKey, ttlSeconds)
	return true, nil
}

func (r *dynamodbQuotaRepository) GetAllTenantsUsageByMonth(ctx context.Context, month string) ([]*entity.TenantMonthlyUsage, error) {
	out, err := r.client.Scan(ctx, &dynamodb.ScanInput{
		TableName:        aws.String(r.tableName),
		FilterExpression: aws.String("#m = :month AND begins_with(pk, :pk_prefix)"),
		ExpressionAttributeNames: map[string]string{
			"#m": "month",
		},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":month":     &types.AttributeValueMemberS{Value: month},
			":pk_prefix": &types.AttributeValueMemberS{Value: "TENANT#"},
		},
	})
	if err != nil {
		log.Printf("[WARN] DynamoDB GetAllTenantsUsageByMonth error: %v, fallback to memory", err)
		return r.fallback.GetAllTenantsUsageByMonth(ctx, month)
	}

	var results []*entity.TenantMonthlyUsage
	for _, item := range out.Items {
		var usage entity.TenantMonthlyUsage
		if err := attributevalue.UnmarshalMap(item, &usage); err == nil {
			results = append(results, &usage)
		}
	}
	return results, nil
}

func (r *dynamodbQuotaRepository) SaveNotification(ctx context.Context, ntf *entity.Notification) error {
	if ntf.CreatedAt.IsZero() {
		ntf.CreatedAt = time.Now().UTC()
	}
	if ntf.ID == "" {
		ntf.ID = fmt.Sprintf("ntf-%d", time.Now().UnixNano())
	}
	ntf.PK = entity.BuildNotificationPK()
	ntf.SK = entity.BuildNotificationSK(ntf.CreatedAt, ntf.ID)

	item, err := attributevalue.MarshalMap(ntf)
	if err != nil {
		return fmt.Errorf("failed to marshal notification: %w", err)
	}

	_, err = r.client.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: aws.String(r.tableName),
		Item:      item,
	})
	if err != nil {
		log.Printf("[WARN] DynamoDB PutItem for Notification failed, fallback to memory: %v", err)
		return r.fallback.SaveNotification(ctx, ntf)
	}
	return nil
}

func (r *dynamodbQuotaRepository) ListNotifications(ctx context.Context, limit int) ([]*entity.Notification, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}

	out, err := r.client.Query(ctx, &dynamodb.QueryInput{
		TableName:              aws.String(r.tableName),
		KeyConditionExpression: aws.String("pk = :pk"),
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":pk": &types.AttributeValueMemberS{Value: entity.BuildNotificationPK()},
		},
		ScanIndexForward: aws.Bool(false), // 降順 (最新が先頭)
		Limit:            aws.Int32(int32(limit)),
	})
	if err != nil {
		log.Printf("[WARN] DynamoDB Query for Notifications failed, fallback to memory: %v", err)
		return r.fallback.ListNotifications(ctx, limit)
	}

	var results []*entity.Notification
	for _, item := range out.Items {
		var ntf entity.Notification
		if err := attributevalue.UnmarshalMap(item, &ntf); err == nil {
			results = append(results, &ntf)
		}
	}
	return results, nil
}

func (r *dynamodbQuotaRepository) DeleteTenantData(ctx context.Context, serviceID, tenantID string) error {
	pk := entity.BuildPK(serviceID, tenantID)

	input := &dynamodb.QueryInput{
		TableName:              aws.String(r.tableName),
		KeyConditionExpression: aws.String("pk = :pk"),
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":pk": &types.AttributeValueMemberS{Value: pk},
		},
	}

	for {
		out, err := r.client.Query(ctx, input)
		if err != nil {
			log.Printf("[WARN] DynamoDB Query error during DeleteTenantData, fallback to memory: %v", err)
			return r.fallback.DeleteTenantData(ctx, serviceID, tenantID)
		}

		for _, item := range out.Items {
			skVal, ok := item["sk"].(*types.AttributeValueMemberS)
			if !ok {
				continue
			}
			_, delErr := r.client.DeleteItem(ctx, &dynamodb.DeleteItemInput{
				TableName: aws.String(r.tableName),
				Key: map[string]types.AttributeValue{
					"pk": &types.AttributeValueMemberS{Value: pk},
					"sk": skVal,
				},
			})
			if delErr != nil {
				log.Printf("[WARN] DynamoDB DeleteItem error during DeleteTenantData: %v", delErr)
				return delErr
			}
		}

		if out.LastEvaluatedKey == nil {
			break
		}
		input.ExclusiveStartKey = out.LastEvaluatedKey
	}

	// 2. テナントカタログからも削除
	_, _ = r.client.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName: aws.String(r.tableName),
		Key: map[string]types.AttributeValue{
			"pk": &types.AttributeValueMemberS{Value: entity.BuildTenantsCatalogPK(serviceID)},
			"sk": &types.AttributeValueMemberS{Value: entity.BuildTenantsCatalogSK(tenantID)},
		},
	})

	_ = r.fallback.DeleteTenantData(ctx, serviceID, tenantID)
	return nil
}

func (r *dynamodbQuotaRepository) DeleteServiceData(ctx context.Context, serviceID string) error {
	// 1. サービス設定マスター削除
	svcPK := entity.BuildServiceMetadataPK(serviceID)
	svcSK := entity.BuildServiceMetadataSK()
	_, _ = r.client.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName: aws.String(r.tableName),
		Key: map[string]types.AttributeValue{
			"pk": &types.AttributeValueMemberS{Value: svcPK},
			"sk": &types.AttributeValueMemberS{Value: svcSK},
		},
	})

	// 2. サービスカタログ削除
	_, _ = r.client.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName: aws.String(r.tableName),
		Key: map[string]types.AttributeValue{
			"pk": &types.AttributeValueMemberS{Value: entity.BuildServicesCatalogPK()},
			"sk": &types.AttributeValueMemberS{Value: entity.BuildServicesCatalogSK(serviceID)},
		},
	})

	// 2.5 配下のテナントカタログおよびテナント設定マスターを削除
	tenantsCatPK := entity.BuildTenantsCatalogPK(serviceID)
	tenantsCatInput := &dynamodb.QueryInput{
		TableName:              aws.String(r.tableName),
		KeyConditionExpression: aws.String("pk = :pk"),
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":pk": &types.AttributeValueMemberS{Value: tenantsCatPK},
		},
	}
	for {
		catOut, catErr := r.client.Query(ctx, tenantsCatInput)
		if catErr != nil {
			log.Printf("[WARN] DynamoDB Query tenants catalog error during DeleteServiceData: %v", catErr)
			break
		}
		for _, item := range catOut.Items {
			skVal, ok := item["sk"].(*types.AttributeValueMemberS)
			if !ok {
				continue
			}
			_, _ = r.client.DeleteItem(ctx, &dynamodb.DeleteItemInput{
				TableName: aws.String(r.tableName),
				Key: map[string]types.AttributeValue{
					"pk": &types.AttributeValueMemberS{Value: tenantsCatPK},
					"sk": skVal,
				},
			})

			tenantID := ""
			if tidAttr, hasTID := item["tenant_id"].(*types.AttributeValueMemberS); hasTID {
				tenantID = tidAttr.Value
			} else if strings.HasPrefix(skVal.Value, "TENANT#") {
				tenantID = strings.TrimPrefix(skVal.Value, "TENANT#")
			}
			if tenantID != "" {
				_, _ = r.client.DeleteItem(ctx, &dynamodb.DeleteItemInput{
					TableName: aws.String(r.tableName),
					Key: map[string]types.AttributeValue{
						"pk": &types.AttributeValueMemberS{Value: entity.BuildTenantMetadataPK(serviceID, tenantID)},
						"sk": &types.AttributeValueMemberS{Value: entity.BuildTenantMetadataSK()},
					},
				})
			}
		}
		if catOut.LastEvaluatedKey == nil {
			break
		}
		tenantsCatInput.ExclusiveStartKey = catOut.LastEvaluatedKey
	}

	// 3. GSI_ServiceUsage から配下の月次利用実績をクエリして削除
	gsiInput := &dynamodb.QueryInput{
		TableName:              aws.String(r.tableName),
		IndexName:              aws.String(GSIServiceUsage),
		KeyConditionExpression: aws.String("service_id = :serviceID"),
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":serviceID": &types.AttributeValueMemberS{Value: serviceID},
		},
	}
	for {
		out, err := r.client.Query(ctx, gsiInput)
		if err != nil {
			log.Printf("[WARN] DynamoDB Query GSI error during DeleteServiceData, fallback to memory: %v", err)
			return r.fallback.DeleteServiceData(ctx, serviceID)
		}
		for _, item := range out.Items {
			pkVal, ok1 := item["pk"].(*types.AttributeValueMemberS)
			skVal, ok2 := item["sk"].(*types.AttributeValueMemberS)
			if ok1 && ok2 {
				_, _ = r.client.DeleteItem(ctx, &dynamodb.DeleteItemInput{
					TableName: aws.String(r.tableName),
					Key: map[string]types.AttributeValue{
						"pk": pkVal,
						"sk": skVal,
					},
				})
			}
		}
		if out.LastEvaluatedKey == nil {
			break
		}
		gsiInput.ExclusiveStartKey = out.LastEvaluatedKey
	}

	_ = r.fallback.DeleteServiceData(ctx, serviceID)
	return nil
}

func (r *dynamodbQuotaRepository) ListServices(ctx context.Context) ([]*entity.ServiceSummary, error) {
	out, err := r.client.Query(ctx, &dynamodb.QueryInput{
		TableName:              aws.String(r.tableName),
		KeyConditionExpression: aws.String("pk = :pk"),
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":pk": &types.AttributeValueMemberS{Value: entity.BuildServicesCatalogPK()},
		},
	})
	if err != nil {
		log.Printf("[WARN] DynamoDB Query for Services catalog failed, fallback to memory: %v", err)
		return r.fallback.ListServices(ctx)
	}

	var results []*entity.ServiceSummary
	for _, item := range out.Items {
		var s entity.ServiceSummary
		if err := attributevalue.UnmarshalMap(item, &s); err == nil && s.ServiceID != "" {
			results = append(results, &s)
		}
	}

	// カタログが空の場合の自己補正 (既存データの METADATA を Scan して自動バックフィル)
	if len(results) == 0 {
		scanOut, scanErr := r.client.Scan(ctx, &dynamodb.ScanInput{
			TableName:        aws.String(r.tableName),
			FilterExpression: aws.String("sk = :metadata AND begins_with(pk, :prefix)"),
			ExpressionAttributeValues: map[string]types.AttributeValue{
				":metadata": &types.AttributeValueMemberS{Value: "METADATA"},
				":prefix":   &types.AttributeValueMemberS{Value: "SERVICE#"},
			},
		})
		if scanErr == nil {
			for _, item := range scanOut.Items {
				var cfg entity.ServiceConfig
				if err := attributevalue.UnmarshalMap(item, &cfg); err == nil && cfg.ServiceID != "" {
					summary := &entity.ServiceSummary{
						ServiceID:   cfg.ServiceID,
						BillingType: cfg.BillingType,
						CostLimit:   cfg.CostLimit,
						UpdatedAt:   cfg.UpdatedAt,
					}
					results = append(results, summary)
					// カタログに自動保存
					catItem, _ := attributevalue.MarshalMap(summary)
					if catItem != nil {
						catItem["pk"] = &types.AttributeValueMemberS{Value: entity.BuildServicesCatalogPK()}
						catItem["sk"] = &types.AttributeValueMemberS{Value: entity.BuildServicesCatalogSK(cfg.ServiceID)}
						_, _ = r.client.PutItem(ctx, &dynamodb.PutItemInput{
							TableName: aws.String(r.tableName),
							Item:      catItem,
						})
					}
				}
			}
		}
	}

	if len(results) == 0 {
		return r.fallback.ListServices(ctx)
	}
	return results, nil
}

func (r *dynamodbQuotaRepository) ListTenants(ctx context.Context, serviceID string) ([]*entity.TenantSummary, error) {
	out, err := r.client.Query(ctx, &dynamodb.QueryInput{
		TableName:              aws.String(r.tableName),
		KeyConditionExpression: aws.String("pk = :pk"),
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":pk": &types.AttributeValueMemberS{Value: entity.BuildTenantsCatalogPK(serviceID)},
		},
	})
	if err != nil {
		log.Printf("[WARN] DynamoDB Query for Tenants catalog failed, fallback to memory: %v", err)
		return r.fallback.ListTenants(ctx, serviceID)
	}

	var results []*entity.TenantSummary
	for _, item := range out.Items {
		var t entity.TenantSummary
		if err := attributevalue.UnmarshalMap(item, &t); err == nil && t.TenantID != "" {
			results = append(results, &t)
		}
	}

	// カタログが空の場合の自己補正
	if len(results) == 0 {
		prefix := fmt.Sprintf("SVC#%s#TENANT#", serviceID)
		scanOut, scanErr := r.client.Scan(ctx, &dynamodb.ScanInput{
			TableName:        aws.String(r.tableName),
			FilterExpression: aws.String("sk = :metadata AND begins_with(pk, :prefix)"),
			ExpressionAttributeValues: map[string]types.AttributeValue{
				":metadata": &types.AttributeValueMemberS{Value: "METADATA"},
				":prefix":   &types.AttributeValueMemberS{Value: prefix},
			},
		})
		if scanErr == nil {
			for _, item := range scanOut.Items {
				var cfg entity.TenantConfig
				if err := attributevalue.UnmarshalMap(item, &cfg); err == nil && cfg.TenantID != "" {
					summary := &entity.TenantSummary{
						ServiceID:   cfg.ServiceID,
						TenantID:    cfg.TenantID,
						BillingType: cfg.BillingType,
						CostLimit:   cfg.CostLimit,
						UpdatedAt:   cfg.UpdatedAt,
					}
					results = append(results, summary)
					// カタログに自動保存
					catItem, _ := attributevalue.MarshalMap(summary)
					if catItem != nil {
						catItem["pk"] = &types.AttributeValueMemberS{Value: entity.BuildTenantsCatalogPK(serviceID)}
						catItem["sk"] = &types.AttributeValueMemberS{Value: entity.BuildTenantsCatalogSK(cfg.TenantID)}
						_, _ = r.client.PutItem(ctx, &dynamodb.PutItemInput{
							TableName: aws.String(r.tableName),
							Item:      catItem,
						})
					}
				}
			}
		}
	}

	if len(results) == 0 {
		return r.fallback.ListTenants(ctx, serviceID)
	}
	return results, nil
}

func (r *dynamodbQuotaRepository) Ping(ctx context.Context) error {
	_, err := r.client.DescribeTable(ctx, &dynamodb.DescribeTableInput{
		TableName: aws.String(r.tableName),
	})
	if err != nil {
		return fmt.Errorf("dynamodb ping failed: %w", err)
	}
	return nil
}

// --- Memory Implementation ---

// NewMemoryQuotaRepository はテストやスタンドアロン環境向けの完全インメモリ QuotaRepository を生成する
func NewMemoryQuotaRepository(defaultQuota int64) repository.QuotaRepository {
	return newMemoryQuotaRepository(defaultQuota)
}

func newMemoryQuotaRepository(defaultQuota int64) *memoryQuotaRepository {
	// 本番用初期化: テスト用テナントやダミーデータは一切ハードコードせず空のマップで初期化
	return &memoryQuotaRepository{
		tenantUsages:   make(map[string]*entity.TenantMonthlyUsage),
		locks:          make(map[string]time.Time),
		serviceConfigs: make(map[string]*entity.ServiceConfig),
		tenantConfigs:  make(map[string]*entity.TenantConfig),
	}
}

func (m *memoryQuotaRepository) GetTenantUsage(ctx context.Context, serviceID, tenantID, month string) (*entity.TenantMonthlyUsage, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	pk := entity.BuildPK(serviceID, tenantID)
	sk := entity.BuildSK(month)
	key := pk + ":" + sk

	usage, ok := m.tenantUsages[key]
	if !ok {
		usage := &entity.TenantMonthlyUsage{
			PK:          pk,
			SK:          sk,
			ServiceID:   serviceID,
			TenantID:    tenantID,
			Month:       month,
			TotalTokens: 0,
			TotalCost:   0,
			Models:      make(map[string]*entity.ModelUsage),
		}
		return usage, nil
	}

	// クローンして返却
	clone := *usage
	clone.Models = make(map[string]*entity.ModelUsage)
	for k, v := range usage.Models {
		clone.Models[k] = &entity.ModelUsage{
			PromptTokens:     v.PromptTokens,
			CompletionTokens: v.CompletionTokens,
			TotalTokens:      v.TotalTokens,
			Cost:             v.Cost,
		}
	}
	return &clone, nil
}

func (m *memoryQuotaRepository) IncrementTenantUsage(
	ctx context.Context,
	serviceID, tenantID, month string,
	model string,
	promptTokens, completionTokens int64,
	cost float64,
) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	pk := entity.BuildPK(serviceID, tenantID)
	sk := entity.BuildSK(month)
	key := pk + ":" + sk

	usage, ok := m.tenantUsages[key]
	if !ok {
		usage = &entity.TenantMonthlyUsage{
			PK:        pk,
			SK:        sk,
			ServiceID: serviceID,
			TenantID:  tenantID,
			Month:     month,
			Models:    make(map[string]*entity.ModelUsage),
		}
		m.tenantUsages[key] = usage
	}

	totalTokens := promptTokens + completionTokens
	usage.TotalTokens += totalTokens
	usage.TotalCost += cost
	usage.UpdatedAt = time.Now().UTC()

	if usage.Models == nil {
		usage.Models = make(map[string]*entity.ModelUsage)
	}
	cleanModel := strings.ReplaceAll(model, ".", "_")
	mUsage, ok := usage.Models[cleanModel]
	if !ok {
		mUsage = &entity.ModelUsage{}
		usage.Models[cleanModel] = mUsage
	}
	mUsage.PromptTokens += promptTokens
	mUsage.CompletionTokens += completionTokens
	mUsage.TotalTokens += totalTokens
	mUsage.Cost += cost

	return nil
}

func (m *memoryQuotaRepository) SetServiceLimit(
	ctx context.Context,
	serviceID string,
	costLimit float64,
	billingType string,
) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now().UTC()
	// 1. サービスマスター設定
	m.serviceConfigs[serviceID] = &entity.ServiceConfig{
		PK:          entity.BuildServiceMetadataPK(serviceID),
		SK:          entity.BuildServiceMetadataSK(),
		ServiceID:   serviceID,
		BillingType: billingType,
		CostLimit:   costLimit,
		UpdatedAt:   now,
	}



	return nil
}

func (m *memoryQuotaRepository) SetTenantLimit(
	ctx context.Context,
	serviceID, tenantID string,
	costLimit float64,
	billingType string,
) error {
	if tenantID == "" {
		return m.SetServiceLimit(ctx, serviceID, costLimit, billingType)
	}
	cfg := &entity.TenantConfig{
		ServiceID:   serviceID,
		TenantID:    tenantID,
		BillingType: billingType,
		CostLimit:   costLimit,
	}
	return m.SetTenantConfig(ctx, cfg)
}

func (m *memoryQuotaRepository) GetTenantConfig(ctx context.Context, serviceID, tenantID string) (*entity.TenantConfig, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	key := serviceID + ":" + tenantID
	cfg, ok := m.tenantConfigs[key]
	if !ok {
		return nil, nil
	}
	clone := *cfg
	return &clone, nil
}

func (m *memoryQuotaRepository) SetTenantConfig(ctx context.Context, cfg *entity.TenantConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	clone := *cfg
	clone.PK = entity.BuildTenantMetadataPK(cfg.ServiceID, cfg.TenantID)
	clone.SK = entity.BuildTenantMetadataSK()
	clone.UpdatedAt = time.Now().UTC()
	key := cfg.ServiceID + ":" + cfg.TenantID
	m.tenantConfigs[key] = &clone

	return nil
}

func (m *memoryQuotaRepository) GetServiceConfigs(ctx context.Context, serviceIDs []string) (map[string]*entity.ServiceConfig, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	result := make(map[string]*entity.ServiceConfig)
	for _, id := range serviceIDs {
		if cfg, ok := m.serviceConfigs[id]; ok {
			clone := *cfg
			result[id] = &clone
		}
	}
	return result, nil
}

func (m *memoryQuotaRepository) GetServiceConfig(ctx context.Context, serviceID string) (*entity.ServiceConfig, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	cfg, ok := m.serviceConfigs[serviceID]
	if !ok {
		return nil, nil
	}
	clone := *cfg
	return &clone, nil
}

func (m *memoryQuotaRepository) SetServiceConfig(ctx context.Context, cfg *entity.ServiceConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	clone := *cfg
	clone.PK = entity.BuildServiceMetadataPK(cfg.ServiceID)
	clone.SK = entity.BuildServiceMetadataSK()
	clone.UpdatedAt = time.Now().UTC()
	m.serviceConfigs[cfg.ServiceID] = &clone

	return nil
}

func (m *memoryQuotaRepository) GetServiceMonthlyUsage(ctx context.Context, serviceID, month string) (*entity.ServiceMonthlyReport, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	report := &entity.ServiceMonthlyReport{
		ServiceID:    serviceID,
		Month:        month,
		TotalTokens:  0,
		TotalCostUSD: 0,
		Models:       make(map[string]*entity.ServiceReportModel),
		Tenants:      make(map[string]*entity.TenantReportItem),
	}

	if cfg, ok := m.serviceConfigs[serviceID]; ok {
		report.CostLimit = cfg.CostLimit
		report.BillingType = cfg.BillingType
	}

	sk := entity.BuildSK(month)
	for _, usage := range m.tenantUsages {
		if usage.ServiceID == serviceID && usage.SK == sk {
			aggregateUsageIntoReport(report, usage)
		}
	}

	return report, nil
}

func aggregateUsageIntoReport(report *entity.ServiceMonthlyReport, usage *entity.TenantMonthlyUsage) {
	report.TotalTokens += usage.TotalTokens
	report.TotalCostUSD += usage.TotalCost

	// テナント別集計 (ショーバック・請求内訳用: TenantID が指定されている場合のみ記録)
	if usage.TenantID != "" {
		tID := usage.TenantID
		if _, ok := report.Tenants[tID]; !ok {
			report.Tenants[tID] = &entity.TenantReportItem{
				TenantID: tID,
			}
		}
		report.Tenants[tID].TotalTokens += usage.TotalTokens
		report.Tenants[tID].TotalCostUSD += usage.TotalCost
	}

	for mName, mVal := range usage.Models {
		origName := strings.ReplaceAll(mName, "_", ".")
		if _, ok := report.Models[origName]; !ok {
			report.Models[origName] = &entity.ServiceReportModel{}
		}
		report.Models[origName].Tokens += mVal.TotalTokens
		report.Models[origName].CostUSD += mVal.Cost
	}
}



func (m *memoryQuotaRepository) AcquireLock(ctx context.Context, lockKey string, ttlSeconds int64) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	now := time.Now()
	if exp, exists := m.locks[lockKey]; exists && now.Before(exp) {
		return false, nil // 有効なロックが存在する（他コンテナが実行中）
	}

	m.locks[lockKey] = now.Add(time.Duration(ttlSeconds) * time.Second)
	return true, nil
}

func (m *memoryQuotaRepository) GetAllTenantsUsageByMonth(ctx context.Context, month string) ([]*entity.TenantMonthlyUsage, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var results []*entity.TenantMonthlyUsage
	for _, usage := range m.tenantUsages {
		if usage.Month == month {
			clone := *usage
			results = append(results, &clone)
		}
	}
	return results, nil
}

func (m *memoryQuotaRepository) SaveNotification(ctx context.Context, ntf *entity.Notification) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if ntf.CreatedAt.IsZero() {
		ntf.CreatedAt = time.Now().UTC()
	}
	if ntf.ID == "" {
		ntf.ID = fmt.Sprintf("ntf-%d", time.Now().UnixNano())
	}
	ntf.PK = entity.BuildNotificationPK()
	ntf.SK = entity.BuildNotificationSK(ntf.CreatedAt, ntf.ID)

	clone := *ntf
	// 最新が先頭になるように prepend
	m.notifications = append([]*entity.Notification{&clone}, m.notifications...)
	return nil
}

func (m *memoryQuotaRepository) ListNotifications(ctx context.Context, limit int) ([]*entity.Notification, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if limit <= 0 || limit > 100 {
		limit = 20
	}

	var results []*entity.Notification
	for i, ntf := range m.notifications {
		if i >= limit {
			break
		}
		clone := *ntf
		results = append(results, &clone)
	}
	return results, nil
}

func (r *dynamodbQuotaRepository) ReleaseLock(ctx context.Context, lockKey string) error {
	pk := "LOCK#" + lockKey
	sk := "LOCK"
	_, err := r.client.DeleteItem(ctx, &dynamodb.DeleteItemInput{
		TableName: aws.String(r.tableName),
		Key: map[string]types.AttributeValue{
			"pk": &types.AttributeValueMemberS{Value: pk},
			"sk": &types.AttributeValueMemberS{Value: sk},
		},
	})
	_ = r.fallback.ReleaseLock(ctx, lockKey)
	return err
}

func (r *dynamodbQuotaRepository) GetServiceCost(ctx context.Context, serviceID, month string) (float64, int64, error) {
	report, err := r.GetServiceMonthlyUsage(ctx, serviceID, month)
	if err != nil {
		return 0, 0, err
	}
	if report == nil {
		return 0, 0, nil
	}
	return report.TotalCostUSD, report.TotalTokens, nil
}

func (r *dynamodbQuotaRepository) GetTenantCost(ctx context.Context, serviceID, tenantID, month string) (float64, int64, error) {
	usage, err := r.GetTenantUsage(ctx, serviceID, tenantID, month)
	if err != nil {
		return 0, 0, err
	}
	if usage == nil {
		return 0, 0, nil
	}
	return usage.TotalCost, usage.TotalTokens, nil
}

func (r *dynamodbQuotaRepository) IncrementCost(ctx context.Context, serviceID, tenantID, month string, promptTokens, completionTokens int64, cost float64) error {
	return r.IncrementTenantUsage(ctx, serviceID, tenantID, month, "total", promptTokens, completionTokens, cost)
}

func (r *dynamodbQuotaRepository) ResetCost(ctx context.Context, serviceID, tenantID, month string, cost float64, tokens int64) error {
	pk := entity.BuildPK(serviceID, tenantID)
	sk := entity.BuildSK(month)
	now := time.Now().UTC().Format(time.RFC3339)

	updateInput := &dynamodb.UpdateItemInput{
		TableName: aws.String(r.tableName),
		Key: map[string]types.AttributeValue{
			"pk": &types.AttributeValueMemberS{Value: pk},
			"sk": &types.AttributeValueMemberS{Value: sk},
		},
		UpdateExpression: aws.String("SET total_cost = :cost, total_tokens = :tokens, updated_at = :now, service_id = if_not_exists(service_id, :serviceID), tenant_id = if_not_exists(tenant_id, :tenantID), #month = if_not_exists(#month, :month)"),
		ExpressionAttributeNames: map[string]string{
			"#month": "month",
		},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":cost":      &types.AttributeValueMemberN{Value: strconv.FormatFloat(cost, 'f', -1, 64)},
			":tokens":    &types.AttributeValueMemberN{Value: strconv.FormatInt(tokens, 10)},
			":now":       &types.AttributeValueMemberS{Value: now},
			":serviceID": &types.AttributeValueMemberS{Value: serviceID},
			":tenantID":  &types.AttributeValueMemberS{Value: tenantID},
			":month":     &types.AttributeValueMemberS{Value: month},
		},
	}
	_, err := r.client.UpdateItem(ctx, updateInput)
	_ = r.fallback.ResetCost(ctx, serviceID, tenantID, month, cost, tokens)
	return err
}

func (r *dynamodbQuotaRepository) RecordUsage(ctx context.Context, serviceID, tenantID, month, model string, promptTokens, completionTokens int64, cost float64, pricingVersion string) error {
	return r.IncrementTenantUsage(ctx, serviceID, tenantID, month, model, promptTokens, completionTokens, cost)
}

func (m *memoryQuotaRepository) ReleaseLock(ctx context.Context, lockKey string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.locks, lockKey)
	return nil
}

func (m *memoryQuotaRepository) GetServiceCost(ctx context.Context, serviceID, month string) (float64, int64, error) {
	report, err := m.GetServiceMonthlyUsage(ctx, serviceID, month)
	if err != nil || report == nil {
		return 0, 0, err
	}
	return report.TotalCostUSD, report.TotalTokens, nil
}

func (m *memoryQuotaRepository) GetTenantCost(ctx context.Context, serviceID, tenantID, month string) (float64, int64, error) {
	usage, err := m.GetTenantUsage(ctx, serviceID, tenantID, month)
	if err != nil || usage == nil {
		return 0, 0, err
	}
	return usage.TotalCost, usage.TotalTokens, nil
}

func (m *memoryQuotaRepository) IncrementCost(ctx context.Context, serviceID, tenantID, month string, promptTokens, completionTokens int64, cost float64) error {
	return m.IncrementTenantUsage(ctx, serviceID, tenantID, month, "total", promptTokens, completionTokens, cost)
}

func (m *memoryQuotaRepository) ResetCost(ctx context.Context, serviceID, tenantID, month string, cost float64, tokens int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	pk := entity.BuildPK(serviceID, tenantID)
	sk := entity.BuildSK(month)
	key := pk + ":" + sk
	usage, ok := m.tenantUsages[key]
	if !ok {
		usage = &entity.TenantMonthlyUsage{
			PK: pk, SK: sk, ServiceID: serviceID, TenantID: tenantID, Month: month,
			Models: make(map[string]*entity.ModelUsage),
		}
		m.tenantUsages[key] = usage
	}
	usage.TotalCost = cost
	usage.TotalTokens = tokens
	usage.UpdatedAt = time.Now().UTC()
	return nil
}

func (m *memoryQuotaRepository) RecordUsage(ctx context.Context, serviceID, tenantID, month, model string, promptTokens, completionTokens int64, cost float64, pricingVersion string) error {
	return m.IncrementTenantUsage(ctx, serviceID, tenantID, month, model, promptTokens, completionTokens, cost)
}

func (m *memoryQuotaRepository) DeleteTenantData(ctx context.Context, serviceID, tenantID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	// 1. テナント設定を削除
	cfgKey := serviceID + ":" + tenantID
	delete(m.tenantConfigs, cfgKey)

	// 2. PK で始まる全利用実績を削除
	prefix := entity.BuildPK(serviceID, tenantID) + ":"
	for key := range m.tenantUsages {
		if strings.HasPrefix(key, prefix) {
			delete(m.tenantUsages, key)
		}
	}
	return nil
}

func (m *memoryQuotaRepository) DeleteServiceData(ctx context.Context, serviceID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	// 1. サービス設定を削除
	delete(m.serviceConfigs, serviceID)

	// 2. 配下のテナント設定を削除
	tenantPrefix := serviceID + ":"
	for k := range m.tenantConfigs {
		if strings.HasPrefix(k, tenantPrefix) {
			delete(m.tenantConfigs, k)
		}
	}

	// 3. 配下のテナント利用実績を削除
	usagePrefix := "SVC#" + serviceID + "#"
	for k := range m.tenantUsages {
		if strings.HasPrefix(k, usagePrefix) {
			delete(m.tenantUsages, k)
		}
	}

	return nil
}

func (m *memoryQuotaRepository) Ping(ctx context.Context) error {
	return nil
}

func (m *memoryQuotaRepository) ListServices(ctx context.Context) ([]*entity.ServiceSummary, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var list []*entity.ServiceSummary
	for _, cfg := range m.serviceConfigs {
		list = append(list, &entity.ServiceSummary{
			ServiceID:   cfg.ServiceID,
			BillingType: cfg.BillingType,
			CostLimit:   cfg.CostLimit,
			UpdatedAt:   cfg.UpdatedAt,
		})
	}
	return list, nil
}

func (m *memoryQuotaRepository) ListTenants(ctx context.Context, serviceID string) ([]*entity.TenantSummary, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var list []*entity.TenantSummary
	for _, cfg := range m.tenantConfigs {
		if cfg.ServiceID == serviceID {
			list = append(list, &entity.TenantSummary{
				ServiceID:   cfg.ServiceID,
				TenantID:    cfg.TenantID,
				BillingType: cfg.BillingType,
				CostLimit:   cfg.CostLimit,
				UpdatedAt:   cfg.UpdatedAt,
			})
		}
	}
	return list, nil
}
