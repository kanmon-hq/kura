# API リファレンス & ドキュメント仕様

[English](../api-reference.md) | **日本語**

## 1. 概要 & 対話型ドキュメント

Kura では、API 定義の二重管理・ドキュメントの陳腐化を防ぐため、Go の構造体定義から **Huma v2** が OpenAPI 3.1 仕様書および Scalar ドキュメント UI をランタイム自動生成する方式を採用している。

詳細なリクエスト/レスポンススキーマ、ステータスコード、および各言語のコードサンプルは、以下の対話型 UI で確認可能。

| ドキュメント | アクセス先 URL (既定) | 説明 |
|---|---|---|
| **Scalar API ドキュメント** | `http://localhost:8080/docs` | ブラウザから直接 API テストが可能なモダン ドキュメント UI |
| **OpenAPI 3.1 仕様書 (JSON)** | `http://localhost:8080/openapi` | クライアント SDK 自動生成やスキーマ検証用 JSON |

> **Note**: 
> - **Scalar ドキュメント UI**: 環境変数 `DOCS_PATH`（デフォルト: `/docs`）で配信パスの変更や無効化が可能。`DOCS_PATH=""`（空文字）または `off` / `none` に設定すると無効化される。
> - **OpenAPI 3.1 仕様書**: 環境変数 `OPENAPI_PATH`（デフォルト: `/openapi`）でスキーマエンドポイントのパス変更や無効化が可能。

---

## 2. エンドポイント一覧 (サマリ)

### 2.1 システム & ヘルスチェック
| パス | メソッド | 認証 | 概要 |
|---|:---:|:---:|---|
| `/healthz` | `GET` | 不要 | **総合ヘルスチェック**: ゲートウェイの稼働状態確認 |
| `/livez` | `GET` | 不要 | **Liveness プローブ**: プロセス死活監視 (外部依存なし、高速 200 返却) |
| `/readyz` | `GET` | 不要 | **Readiness プローブ**: トラフィック受入監視 (ストレージ疎通・Graceful Shutdown 検知) |
| `/metrics` | `GET` | 不要 | **Prometheus メトリクス**: リクエスト数、レイテンシー、TTFT、トークン消費量、推定コスト、キャッシュ統計、認証失敗数 |

### 2.2 推論・中継 API (OpenAI / Anthropic 互換)
ゲートウェイ共有シークレット（`X-Gateway-Secret`）による信頼確認と、テナント識別ヘッダー（`X-Service-ID`, `X-Tenant-ID`）が必要。

| パス | メソッド | 認証 | 概要 |
|---|:---:|:---:|---|
| `/v1/chat/completions` | `POST` | 共有シークレット + ヘッダー信頼 | OpenAI 互換チャット補完 (非ストリーミング & SSE ストリーミング) |
| `/v1/messages` | `POST` | 共有シークレット + ヘッダー信頼 | Anthropic Messages API 互換チャット補完 (非ストリーミング & SSE ストリーミング) |
| `/v1/embeddings` | `POST` | 共有シークレット + ヘッダー信頼 | OpenAI 互換テキスト埋め込みベクトル生成 |
| `/v1/realtime` | `GET` | 共有シークレット + ヘッダー信頼 | OpenAI Realtime API (WebSocket) パススルー |

### 2.3 サービス・テナント向け自己照会・管理 API
サービス（クライアント）が `X-Service-ID` / `X-Tenant-ID` を用いて、自サービス・自テナントの消費量照会、配下テナント一覧取得、テナント解約時の物理削除を行うエンドポイント。ヘッダーと対象リソースの不一致や権限外スコープは **403 Forbidden** で即座に拒絶される。

| パス | メソッド | 認証 | 概要 |
|---|:---:|:---:|---|
| `/v1/usage` | `GET` | 共有シークレット + ヘッダー信頼 | サービス・テナント別の当月使用量・リアルタイム残枠・モデル別内訳確認 |
| `/v1/service/usage` | `GET` | 共有シークレット + `X-Service-ID` | 自サービスの月次利用実績レポート取得（`?month=YYYY-MM`、`X-Tenant-ID` 指定時は 403） |
| `/v1/service/tenants` | `GET` | 共有シークレット + `X-Service-ID` | 自サービス配下の登録テナント一覧取得（`X-Tenant-ID` 指定時は 403） |
| `/v1/service/tenants/{tenant_id}` | `DELETE` | 共有シークレット + `X-Service-ID` | 自サービス配下テナントの全データ物理削除（`X-Tenant-ID` 指定時は `{tenant_id}` と一致必須、不一致は 403） |

**`/v1/usage` レスポンス例 (`200 OK`)**:
```json
{
  "service_id": "payment-service",
  "tenant_id": "tenant-corp-a",
  "month": "2026-12",
  "billing_type": "capped",
  "service_cost_limit_usd": 100.0,
  "service_total_cost_usd": 25.5,
  "service_remaining_cost_usd": 74.5,
  "tenant_cost_limit_usd": 50.0,
  "tenant_total_cost_usd": 12.0,
  "tenant_remaining_cost_usd": 38.0,
  "tenant_billing_type": "capped",
  "total_tokens": 150000,
  "prompt_tokens": 100000,
  "completion_tokens": 50000,
  "models": {
    "gpt-5.4-mini": {
      "prompt_tokens": 100000,
      "completion_tokens": 50000,
      "total_tokens": 150000,
      "cost": 12.0
    }
  },
  "allowed_models": ["gpt-4o", "claude-3-5-sonnet-20241022"],
  "is_quota_exceeded": false
}
```

### 2.4 管理用 API (Admin)
マスター API キー（`Authorization: Bearer <ADMIN_API_KEY>`）による定数時間認証が必須（全サービス横断の管理操作専用）。

| パス | メソッド | 概要 |
|---|:---:|:---|
| `/v1/admin/services` | `GET` | 登録済み全サービス一覧・親枠設定サマリ取得 |
| `/v1/admin/services/{service_id}/tenants` | `GET` | 指定サービス配下の登録済みテナント一覧・個別枠設定サマリ取得 |
| `/v1/admin/limits` | `POST` | サービス全体またはテナント個別の月次コスト上限 (`cost_limit`) & プラン設定 |
| `/v1/admin/usage` | `GET` | サービス別月次トークン消費量・概算コスト・モデル別内訳レポート取得 |
| `/v1/admin/services/{service_id}/tenants/{tenant_id}` | `DELETE` | 指定テナントの全データ物理削除（管理者専用） |
| `/v1/admin/services/{service_id}` | `DELETE` | 指定サービスおよび配下全テナントの全データ物理削除（管理者専用） |
| `/v1/admin/jobs/run` | `POST` | 定期バッチジョブ (`monthly_report`, `quota_alerts`, `reconcile`) の手動即時実行 |
| `/v1/admin/jobs/reconcile` | `POST` | Valkey/Redis コストストア残高の集計結果ストアからの手動補正実行 |
| `/v1/admin/notifications` | `GET` | Gateway 内部に蓄積された通知・アラート一覧取得 |

#### `/v1/admin/limits` リクエスト例:
```json
{
  "service_id": "payment-service",
  "tenant_id": "tenant-corp-a",
  "cost_limit": 50.0,
  "billing_type": "capped"
}
```
※ `tenant_id` を省略した場合はサービス全体の上限が設定され、指定した場合は該当テナント個別の上限が設定される。
