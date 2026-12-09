# Kura 契約テスト & CI 自動化ガイド

[English](../contract_testing_and_ci.md) | **日本語**

本文書は、マルチテナント分離、プロキシセキュリティ境界、およびゼロダウンタイム運用を検証するための契約テスト戦略および CI 自動化パイプライン（要件 **C-5**）を解説する。

---

## 1. 目的と検証スコープ

LLM ゲートウェイおよびマルチテナントプロキシとして、Kura はバックエンドサービス、上流モデルプロバイダー、API ゲートウェイとの間で以下の振る舞い契約を厳格に順守する：

| シナリオ | スコープ | 要件 | 期待される振る舞い |
|:---|:---|:---:|:---|
| **1. 共有シークレット検証** | プロキシへの受信トラフィック | C-5 | ゲートウェイ共有シークレットの欠落または不一致時、`401 Unauthorized`（`invalid_secret`）で即座に拒絶。 |
| **2. ゼロダウンタイムローテーション** | シークレット更新の過渡期 | C-5 | 定数時間比較により `CURRENT` および `PREVIOUS` の双方を同時受入（`200 OK`）し、切り替え時の通信断を防止。 |
| **3. ヘッダー信頼とコンテキスト伝達** | 分散トレーシングとテナントコンテキスト | C-3, C-5 | リクエストの `X-Request-ID` を上流へ維持透過し、レスポンスに `X-Billing-Type` や `X-Quota-Remaining-Tokens` を付与。 |
| **4. マルチテナント分離とクォータ制御** | 月次トークン・費用ガード | K-7, C-5 | テナント単位のアトミックな上限判定を実施（枯渇時は `429 Too Many Requests` で遮断、他テナントは健全疎通）。`X-Allowed-Models` によるモデル認可（認可外モデル指定時は `403 Forbidden`）。 |
| **5. 解約時の物理データ完全消去** | テナント・サービスのオフボーディング | C-4, K-9, C-5 | `DELETE /v1/admin/services/{service_id}/tenants/{tenant_id}` および `DELETE /v1/admin/services/{service_id}` により、全利用量レコードを残骸なく物理削除。 |

---

## 2. 2層構造の契約テストアーキテクチャ

開発時のミリ秒単位のフィードバックと、本番同等の実コンテナ環境におけるブラックボックス検証を両立するため、Kura は 2 つの階層で契約テストを実施する：

```
[ Tier 1: インメモリ契約テスト (tests/contract_test.go) ]
  ├── 実行環境: 純粋な Go テスト (MemoryStore + httptest.Server + モック上流)
  ├── 特徴: 1秒未満で完了、-race 競合検出対応
  └── 目的: PR検証およびローカル開発での高速回帰テスト

[ Tier 2: 実コンテナ E2E 契約テスト (tests/e2e_contract_test.go) ]
  ├── 実行環境: Docker Compose (kura + mock-llm + dynamodb/sqlite)
  ├── 特徴: ネットワーク・ポート経由のブラックボックス HTTP 検証
  └── 目的: GitHub Actions CI およびデプロイ前検証
```

### Tier 1: インメモリ契約テスト (`tests/contract_test.go`)
インメモリストアと Go の `httptest.Server` を使用し、外部コンテナに依存せず単一プロセス内で全ハンドラー、認証ミドルウェア、価格計算、認可ロジックを検証する。

```bash
# インメモリ契約テストの実行
go test -v -run TestContract_SecurityAndMultiTenant ./tests
```

### Tier 2: 実コンテナ E2E 契約テスト (`tests/e2e_contract_test.go`)
実ポート経由で実際に稼働しているコンテナに対して HTTP リクエストを発行して検証する。環境変数 `E2E_BASE_URL` が設定されている場合のみ実行される。

```bash
# 1. Docker Compose 環境の起動
docker compose up -d --build kura mock-llm

# 2. E2E 契約テストの実行
E2E_BASE_URL="http://localhost:8080" E2E_ADMIN_KEY="admin-secret-key-for-local-dev" go test -v -run TestE2E_ContractVerification ./tests

# 3. クリーンアップ
docker compose down -v
```

---

## 3. GitHub Actions CI パイプライン

CI ワークフロー（[`.github/workflows/test.yml`](file:///d:/Sources/kura/.github/workflows/test.yml)）は `main` への push および pull request で自動実行される：

1. **`test`**: 静的解析（`go vet`）、単体テスト、および Tier 1 インメモリ契約テスト（`-race` およびカバレッジ計測付き）。
2. **`e2e-compose-contract`**: Docker Compose コンテナを起動し、`/readyz` ヘルスチェック通過を確認後、Tier 2 E2E 契約テストを実行。
3. **`docker-build-check`**: `linux/amd64` および `linux/arm64` のマルチアーキテクチャビルド検証（ECS Fargate 対応、要件 C-1）。
4. **`check-docs-sync`**: 英語正本（`docs/*.md`）と日本語訳（`docs/ja/*.md`）の翻訳ペア同期状態の検証。
