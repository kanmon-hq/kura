# バージョン固定と互換性規約 (要件 C-7)

[English](../versioning_and_compatibility.md) | **日本語**

本文書は、Kura（LLM プロキシ & ルーティングゲートウェイ）および連携サービスにおけるバージョニング規約、後方互換性保証、およびバージョン固定運用基準を定義する。

---

## 1. セマンティックバージョニング (SemVer 2.0.0)

Kura は [Semantic Versioning 2.0.0](https://semver.org/) に厳格に準拠する：

$$\text{MAJOR}.\text{MINOR}.\text{PATCH}$$

- **MAJOR（メジャー）**: 既存の公開 API スキーマ、ゲートウェイ認証ヘッダー仕様、または認可モデルの破壊的変更。
- **MINOR（マイナー）**: 後方互換性のある新プロバイダー対応、新規エンドポイント（`/v1/messages`, `/v1/embeddings`）の追加、ルーティング機能拡張。
- **PATCH（パッチ）**: 後方互換性のあるバグ修正、セキュリティ修正、価格定義ファイル（`pricing.json`）のレート更新、性能最適化。

---

## 2. 互換性保証と境界規約

### 前方・後方互換性保証
- **ヘッダー契約**: Kura が利用・注入する各種 HTTP ヘッダー（`X-Gateway-Secret`, `X-Tenant-ID`, `X-Service-ID`, `X-Request-ID`, `X-Billing-Type`, `X-Data-Residency`）は、同一メジャーバージョン内で名称およびセマンティクスが保護される。
- **セキュリティ規約（Fail-Fast）**: クライアント指定のテナントヘッダーと検証コンテキストが競合した場合、暗黙の上書きは行わず `403 Forbidden`（`tenant_mismatch`）で即座に拒絶する。
- **シークレットローテーション猶予期間**: `GATEWAY_SHARED_SECRET`（CURRENT）および `GATEWAY_SHARED_SECRET_PREVIOUS`（PREVIOUS）の定数時間比較による同時受入を常時維持し、ゼロダウンタイムでの資格情報更新を保証する。
- **未知パラメータの透過（FR-06）**: Kura で未定義のモデル固有ハイパーパラメータやリクエスト本文フィールドは破棄・改変せず、そのまま上流 LLM プロバイダーへ透過（パススルー）する。

### 破壊的変更の管理
破壊的変更を導入する場合：
1. **MAJOR バージョン** を必ずインクリメントする。
2. `CHANGELOG.md` およびリリースタグに詳細な移行手順（Migration Guide）を明記する。
3. 最低 1 つのマイナーリリース期間における非推奨（Deprecation）アナウンスを行う。

---

## 3. プロダクト連携とバージョン固定運用

AWS ECS Fargate や Kubernetes 等の本番稼働環境では、コンテナイメージタグの **完全固定（Pinning）** を必須とする：

```yaml
# 推奨: セマンティックバージョンの完全固定
image: ghcr.io/kanmon-hq/kura:v1.2.0

# 本番禁止: 予期せぬ破壊的変更を取り込むリスク
image: ghcr.io/kanmon-hq/kura:latest
```

---

## 4. 上流プロバイダーの疎結合化と障害耐性

- **プロトコル抽象化**: クライアントアプリケーションは標準的な OpenAI / Anthropic Messages 互換形式で通信し、上流（Azure OpenAI, AWS Bedrock, Google Cloud Gemini 等）の差分は Kura のアダプター層が吸収する。
- **高可用性**: サーキットブレーカー、東京リージョン固定制御（`X-Data-Residency: japan`）、複数候補エンドポイントへの動的フェイルオーバーにより、単一クラウドの障害からクライアントを保護する。
