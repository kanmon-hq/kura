package entity

import (
	"time"
)

// ServiceSummary は管理用サービス一覧サマリ
type ServiceSummary struct {
	ServiceID   string    `json:"service_id" dynamodbav:"service_id"`
	BillingType string    `json:"billing_type" dynamodbav:"billing_type"`
	CostLimit   float64   `json:"cost_limit" dynamodbav:"cost_limit"`
	UpdatedAt   time.Time `json:"updated_at" dynamodbav:"updated_at"`
}

// TenantSummary は管理用テナント一覧サマリ
type TenantSummary struct {
	ServiceID   string    `json:"service_id" dynamodbav:"service_id"`
	TenantID    string    `json:"tenant_id" dynamodbav:"tenant_id"`
	BillingType string    `json:"billing_type" dynamodbav:"billing_type"`
	CostLimit   float64   `json:"cost_limit" dynamodbav:"cost_limit"`
	UpdatedAt   time.Time `json:"updated_at" dynamodbav:"updated_at"`
}

// DynamoDB カタログレコード用 PK/SK ヘルパー
// 物理スキーマ（DDL/GSI）変更なしで、既存の pk, sk カラムにカタログインデックスを配置する

// BuildServicesCatalogPK はサービス一覧カタログの PK を生成する
func BuildServicesCatalogPK() string {
	return "SERVICES"
}

// BuildServicesCatalogSK はサービス一覧カタログの SK を生成する
func BuildServicesCatalogSK(serviceID string) string {
	return "SERVICE#" + serviceID
}

// BuildTenantsCatalogPK は指定サービス配下のテナント一覧カタログの PK を生成する
func BuildTenantsCatalogPK(serviceID string) string {
	return "SERVICE#" + serviceID + "#TENANTS"
}

// BuildTenantsCatalogSK は指定サービス配下のテナント一覧カタログの SK を生成する
func BuildTenantsCatalogSK(tenantID string) string {
	return "TENANT#" + tenantID
}
