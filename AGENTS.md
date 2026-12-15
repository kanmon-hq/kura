# AGENTS.md — Kura Technical Reference for AI Coding Agents

Kura (`github.com/kanmon-hq/kura`) is an OpenAI-compatible, multi-tenant LLM gateway written in Pure Go (`go 1.27+`, `CGO_ENABLED=0`, single static binary, MPL-2.0). It serves as a minimal, low-memory alternative to LiteLLM Proxy with per-service and per-tenant USD budget guards, unbuffered SSE streaming, multi-provider routing/failover, and pluggable storage (SQLite, Amazon DynamoDB, Azure Cosmos DB, Google Cloud Firestore, Valkey/Redis).

---

## 1. Architecture & Package Layout

```text
cmd/
  server/main.go               # Main HTTP server, DI wiring, cron scheduler, graceful shutdown
  mock_server/main.go          # Built-in mock LLM upstream (Azure Foundry & Gemini)
  bench/main.go                # High-load benchmark tool (in-process & external URL, non-stream & SSE)
internal/
  domain/entity/               # Chat/Messages/Embeddings models, PricingEngine, Router, CircuitBreaker, JST time
  domain/repository/           # CostStore, UsageStore, QuotaRepository interfaces
  domain/service/              # Provider Adapter & UsageLogger interfaces
  usecase/
    auth_usecase.go            # Header extraction, negative cache check, service/tenant USD soft-limit guard
    chat_usecase.go            # Model alias resolution, provider/adapter routing, failover candidate selection
    admin_usecase.go           # Limits CRUD, monthly reports, tenant/service physical deletion, notifications
    batch_usecase.go           # Monthly settlement, quota alerts, CostStore <-> UsageStore reconciliation
  delivery/http/
    middleware.go              # X-Request-ID, constant-time X-Gateway-Secret check, quota response headers
    handler.go                 # ChatCompletions, Messages, Embeddings, Realtime, GetKeyUsage, probes
    api.go                     # Huma v2 (OpenAPI 3.1 + Scalar UI) route registration
    cors.go                    # CORS middleware
  infrastructure/
    config/config.go           # All environment variables & startup Fail-Fast validation
    adapter/                   # openai.go (Microsoft Foundry/Azure), bedrock.go (Mantle), gemini.go (AI Studio)
    proxy/reverse_proxy.go     # HTTP/SSE/Messages/Embeddings proxy, usage extraction, coalesced async flush worker
    websocket/                 # /v1/realtime bidirectional WebSocket passthrough
    store/factory.go           # CostStore / UsageStore initialization & combination validation
    sqlite/                    # Pure-Go SQLite (modernc.org/sqlite) default single-node store
    dynamodb/                  # Single-Table DynamoDB repository + in-memory fallback
    cosmosdb/                  # Azure Cosmos DB store
    firestore/                 # Google Cloud Firestore store
    valkey/                    # Valkey / Redis hot-path CostStore
    cache/cached_cost_store.go # Negative, config, balance, and batch-flush cache decorator (bypassed on SQLite)
    memory/memory_store.go     # In-memory store (tests & benchmarks only; rejected in production factory)
    logger/console_logger.go   # Async structured JSON usage logger
    metrics/                   # Prometheus metrics (/metrics)
    scheduler/                 # Built-in robfig/cron scheduler
```

---

## 2. Request Lifecycle

For every proxied LLM call (`POST /v1/chat/completions`, `POST /v1/messages`, `POST /v1/embeddings`):

1. **Trace & Gateway Authentication (`delivery/http/middleware.go`)**
   - Preserves `X-Request-ID` or generates a UUIDv4.
   - Unless `INSECURE_NO_GATEWAY_AUTH=true`, verifies `X-Gateway-Secret` (customizable via `GATEWAY_SECRET_HEADER`) using `crypto/subtle.ConstantTimeCompare` against `GATEWAY_SHARED_SECRET` or `GATEWAY_SHARED_SECRET_PREVIOUS`. Returns `401 Unauthorized` on mismatch.
   - Strips `X-Gateway-Secret` from upstream forwarding.
2. **Tenant Resolution & Monthly USD Budget Guard (`usecase/auth_usecase.go`)**
   - Requires `X-Service-ID` (falls back to `X-Consumer-Id`) and `X-Tenant-ID`; missing either returns `400 Bad Request`.
   - If `ENFORCE_TOLLGATE_AUTH=true`, requires `X-Key-ID`; missing returns `401 Unauthorized`.
   - Parses optional headers: `X-User-ID`, `X-Key-ID`, `X-Key-Prefix`, `X-Data-Residency` (default `global`, supports `japan`), `X-Environment`, `X-Feature`, `X-Tags` (`k=v,k2=v2`), `X-Allowed-Models`.
   - Computes current billing month in **JST (`UTC+9`)** as `YYYY-MM`.
   - Checks `CachedCostStore` negative cache -> if hit, returns `429 Too Many Requests` (`quota_exceeded`).
   - Checks service-level `cost_limit`: if `cost_limit > 0 && service_cost >= cost_limit`, returns `429`.
   - Checks tenant-level `cost_limit` (if configured): if `cost_limit > 0 && tenant_cost >= cost_limit`, marks negative cache and returns `429`.
   - Attaches response headers: `X-Billing-Type`, `X-Quota-Limit-Tokens`, `X-Quota-Remaining-Tokens`, `X-Monthly-Usage-Tokens`, `X-Monthly-Usage-Cost`, `X-Request-ID`.
3. **Model Alias Resolution & Routing (`usecase/chat_usecase.go`, `domain/entity/routing.go`)**
   - Resolves virtual aliases from `pricing.json` (`aliases` map, e.g. `fast -> gpt-5.4-mini`, `smart -> claude-3-5-sonnet`, `flash -> gemini-1.5-flash`).
   - Validates `X-Allowed-Models` allowlist if present.
   - Selects priority-ordered upstream candidates from `endpoints.json` (`overrides` -> `prefixes` -> `default`) filtered by `X-Data-Residency` and `CircuitBreaker` cooldown state.
4. **Upstream Forwarding & Streaming (`infrastructure/proxy/reverse_proxy.go`)**
   - Rewrites request URL/headers via provider adapter (`openai`, `bedrock`, `gemini`).
   - On `429`, `503`, `504`, or connection error, marks endpoint cooldown (`Retry-After` or 20s default; 15s on connection error) and fails over to the next candidate.
   - For SSE streaming (`stream: true`), flushes each line immediately (`http.Flusher`) with compression disabled (`DisableCompression: true`), records TTFT, and intercepts `usage` from the final chunk.
   - Cancels upstream request immediately if client disconnects.
5. **Post-Response Cost Calculation & Coalesced Async Metering (`LLMProxy.recordUsage`)**
   - Calculates USD cost via `PricingEngine` (`input_cost`, `output_cost`, `cached_input_cost`, `reasoning_cost` per 1M tokens).
   - Aggregates `(promptTokens, completionTokens, cost)` in an in-memory map keyed by `(serviceID, tenantID, month, model, pricingVersion)` and signals a single bounded flush worker (up to 8 concurrent flushes across distinct keys) that calls `CostStore.IncrementCost` and `UsageStore.RecordUsage`.
   - Emits async structured `UsageLogEvent` to `ConsoleLogger` and updates Prometheus counters/histograms.
   - On graceful shutdown (`cmd/server/main.go`), `llmProxy.Close()` flushes all remaining buffered usage before `cachedStore.Close()` and `usageLogger.Close()`.

---

## 3. HTTP Endpoints

### Proxied & Service-Facing APIs
Auth: `X-Gateway-Secret` (unless `INSECURE_NO_GATEWAY_AUTH=true`) + `X-Service-ID` (+ `X-Tenant-ID` where noted).

- `POST /v1/chat/completions` — OpenAI-compatible chat completions (non-streaming & SSE). Requires `X-Service-ID` + `X-Tenant-ID`.
- `POST /v1/messages` — Anthropic Messages API passthrough to Amazon Bedrock. Requires `X-Service-ID` + `X-Tenant-ID`. Supports `anthropic-version`, `anthropic-beta`.
- `POST /v1/embeddings` — OpenAI-compatible embeddings. Requires `X-Service-ID` + `X-Tenant-ID`.
- `GET /v1/realtime` — WebSocket passthrough to Azure OpenAI Realtime API. Requires `X-Service-ID` + `X-Tenant-ID`.
- `GET /v1/usage` — Real-time monthly usage & remaining budget summary. Requires `X-Service-ID` + `X-Tenant-ID`.
- `GET /v1/service/usage?month=YYYY-MM` — Service-wide monthly usage report. Requires `X-Service-ID`; rejects `X-Tenant-ID` with `403`.
- `GET /v1/service/tenants` — List tenants under `X-Service-ID`; rejects `X-Tenant-ID` with `403`.
- `DELETE /v1/service/tenants/{tenant_id}` — Idempotent deletion of tenant data under `X-Service-ID`; if `X-Tenant-ID` is present and differs from `{tenant_id}`, rejects with `403`.

### Admin APIs
Auth: `Authorization: Bearer <ADMIN_API_KEY>`.

- `GET /v1/admin/usage?service_id=<id>&month=YYYY-MM` — Monthly service usage report & model/tenant breakdown.
- `POST /v1/admin/limits` — Upsert service or tenant limit: `{"service_id": "...", "tenant_id": "...", "cost_limit": 100.0, "billing_type": "capped"|"payg"}` (omit `tenant_id` to configure service-wide limit).
- `GET /v1/admin/services` — List registered services.
- `GET /v1/admin/services/{service_id}/tenants` — List tenants under a service.
- `DELETE /v1/admin/services/{service_id}` — Idempotent physical deletion of service and all tenant records.
- `DELETE /v1/admin/services/{service_id}/tenants/{tenant_id}` — Idempotent physical deletion of tenant records.
- `POST /v1/admin/jobs/run` — Trigger batch job: `{"job_name": "monthly_settlement"|"monthly_report"|"quota_alert"|"quota_alerts"|"reconcile"|"reconciliation"}`.
- `POST /v1/admin/jobs/reconcile` — Immediately rebuild `CostStore` counters from `UsageStore`.
- `GET /v1/admin/notifications?limit=20` — List in-app notifications (descending).

### Operations & Documentation
Auth: None.

- `GET /livez` — Liveness probe (`200 {"status":"alive"}`).
- `GET /readyz` — Readiness probe (checks store `Ping`; returns `503` during graceful shutdown).
- `GET /healthz` — Combined health check.
- `GET /metrics` — Prometheus metrics.
- `GET /docs` (`DOCS_PATH`), `GET /openapi` (`OPENAPI_PATH`) — Scalar UI and OpenAPI 3.1 JSON (disable with `off`/`none`/empty).

---

## 4. Storage Backends & DynamoDB Schema

### Supported Store Combinations (`internal/infrastructure/store/factory.go`)
- `COST_STORE`: `sqlite` (default), `dynamodb`, `cosmosdb` (`cosmos`), `firestore` (`datastore`), `valkey`, `redis`.
- `USAGE_STORE`: `sqlite` (default), `dynamodb`, `cosmosdb` (`cosmos`), `firestore` (`datastore`).
- Invalid combinations rejected at startup (Fail-Fast): `memory` in either store; `valkey`/`redis` as `USAGE_STORE`.
- `CachedCostStore` wraps `COST_STORE` when `CACHE_ENABLED=true` and `COST_STORE != sqlite`.

### Amazon DynamoDB Single-Table Specification
- **Table**: `KuraUsage` (`DYNAMODB_TABLE_NAME`), Billing: `PAY_PER_REQUEST`
- **Primary Key**: `pk` (`S`, HASH), `sk` (`S`, RANGE)
- **GSI**: `GSI_ServiceUsage` — `service_id` (`S`, HASH), `month` (`S`, RANGE, `YYYY-MM`), Projection: `ALL`

| Record Type | `pk` | `sk` | Attributes |
| :--- | :--- | :--- | :--- |
| Service Config | `SERVICE#<service_id>` | `METADATA` | `service_id`, `billing_type`, `cost_limit`, `updated_at` |
| Tenant Config | `SVC#<service_id>#TENANT#<tenant_id>` | `METADATA` | `service_id`, `tenant_id`, `billing_type`, `cost_limit`, `updated_at` |
| Monthly Usage | `SVC#<service_id>#TENANT#<tenant_id>` | `MONTH#<YYYY-MM>` | `service_id`, `tenant_id`, `month`, `total_tokens`, `total_cost_usd`, `models`, `updated_at`, `ttl` |
| Notifications | `NOTIFICATIONS` | `NOTIFICATION#<timestamp>#<id>` | `id`, `type`, `title`, `message`, `is_alert`, `created_at` |

- Atomic increment via `UpdateItem` (`ADD total_tokens :tokens, total_cost_usd :cost`).
- Monthly cutoff: end of month `23:59:59.999999999 JST (UTC+9)`.
- Automatic in-memory fallback if DynamoDB returns an error or is unreachable.

---

## 5. Configuration Schemas & Environment Variables

### `endpoints.json` Schema (`ENDPOINTS_FILE`)
```json
{
  "version": "1.0",
  "default": [
    {
      "name": "string",
      "provider": "azure|bedrock|gemini|openai",
      "url": "https://...",
      "key": "env:ENV_VAR_NAME",
      "region": "optional-region",
      "deployment": "optional-azure-deployment",
      "api_version": "optional-azure-api-version",
      "data_residency": "global|japan",
      "priority": 1
    }
  ],
  "prefixes": { "<model-prefix>": [ /* EndpointConfig[] */ ] },
  "overrides": { "<exact-model-name>": [ /* EndpointConfig[] */ ] }
}
```

### `pricing.json` Schema (`PRICING_FILE`)
```json
{
  "version": "2026-09-24",
  "currency": "USD",
  "unit": "per_1m_tokens",
  "models": {
    "<model-id>": {
      "input_cost": 0.15,
      "output_cost": 0.60,
      "cached_input_cost": 0.075,
      "reasoning_cost": 0.60
    }
  },
  "aliases": { "<virtual-alias>": "<target-model-id>" }
}
```

### Complete Environment Variables (`internal/infrastructure/config/config.go`)

| Variable | Default | Notes |
| :--- | :--- | :--- |
| `PORT` | `8080` | HTTP server port |
| `GATEWAY_SHARED_SECRET` | `""` | **Required** (min 32 chars) unless `INSECURE_NO_GATEWAY_AUTH=true` |
| `GATEWAY_SHARED_SECRET_PREVIOUS` | `""` | Optional previous secret for rotation (min 32 chars if set) |
| `GATEWAY_SECRET_HEADER` | `X-Gateway-Secret` | Header name for gateway secret |
| `INSECURE_NO_GATEWAY_AUTH` | `false` | Local dev bypass only |
| `ENFORCE_TOLLGATE_AUTH` | `false` | Require `X-Key-ID` header |
| `ADMIN_API_KEY` | `""` | Bearer / `X-Admin-Secret` secret(s) for `/v1/admin/*` (comma-separated) |
| `ADMIN_API_KEY_PREVIOUS` | `""` | Previous admin API key(s) for zero-downtime rotation |
| `CORS_ALLOWED_ORIGINS` | `""` | Comma-separated allowed CORS origins or `*`; disabled when empty |
| `DOCS_PATH` | `""` | Scalar UI path (e.g. `/docs`; disabled when empty) |
| `OPENAPI_PATH` | `""` | OpenAPI 3.1 path (e.g. `/openapi.json`; disabled when empty) |
| `COST_STORE` | `sqlite` | `sqlite` \| `dynamodb` \| `cosmosdb` \| `firestore` \| `valkey` \| `redis` |
| `USAGE_STORE` | `sqlite` | `sqlite` \| `dynamodb` \| `cosmosdb` \| `firestore` |
| `SQLITE_PATH` | `./data/kura.db` | SQLite DB file path |
| `AWS_REGION` | `ap-northeast-1` | AWS region for DynamoDB / Bedrock fallback |
| `DYNAMODB_TABLE_NAME` | `KuraUsage` | DynamoDB table name |
| `DYNAMODB_ENDPOINT` | `""` | Custom DynamoDB endpoint URL (aliases: `AWS_ENDPOINT_URL_DYNAMODB`, `AWS_ENDPOINT_URL`) |
| `COSMOSDB_ENDPOINT` | `""` | Cosmos DB endpoint |
| `COSMOSDB_KEY` | `""` | Cosmos DB key |
| `COSMOSDB_CONNECTION_STRING` | `""` | Cosmos DB connection string |
| `COSMOSDB_DATABASE` | `kura` | Cosmos DB database |
| `COSMOSDB_CONTAINER` | `usage` | Cosmos DB container |
| `FIRESTORE_PROJECT_ID` | `""` | GCP Firestore project ID |
| `FIRESTORE_DATABASE_ID` | `(default)` | GCP Firestore database ID (alias: `FIRESTORE_DATABASE`) |
| `VALKEY_URL` | `""` (fallback `REDIS_URL`) | Valkey/Redis URL |
| `REDIS_URL` | `""` | Redis URL fallback |
| `CACHE_ENABLED` | `true` | Bypassed when `COST_STORE=sqlite` |
| `CACHE_NEGATIVE_TTL_SECONDS` | `300` | Negative cache TTL |
| `CACHE_CONFIG_TTL_SECONDS` | `60` | Limit config cache TTL |
| `CACHE_BALANCE_TTL_SECONDS` | `0` | Balance cache TTL (`0` = off) |
| `CACHE_BATCH_FLUSH_INTERVAL_SECONDS` | `0` | Cache batch flush interval (`0` = off) |
| `PRICING_FILE` | `pricing.json` | Pricing & alias JSON path |
| `ENDPOINTS_FILE` | `endpoints.json` | Routing & failover JSON path |
| `UNKNOWN_MODEL_POLICY` | `warn` | `warn` \| `reject` |
| `DEFAULT_TOKEN_QUOTA` | `1000000` | Default token quota |
| `DEFAULT_BILLING_TYPE` | `payg` | `payg` \| `capped` |
| `ENABLE_INTERNAL_CRON` | `true` | Built-in monthly report, alert & reconcile cron |
| `RECONCILE_INTERVAL_SECONDS` | `0` | Periodic reconciliation interval |
| `LOG_CHANNEL_BUFFER_SIZE` | `10000` | Async console usage log buffer size |
| `MICROSOFT_FOUNDRY_ENDPOINT` | `""` | Aliases: `FOUNDRY_ENDPOINT`, `AZURE_OPENAI_ENDPOINT` |
| `MICROSOFT_FOUNDRY_ENDPOINT_JAPAN` | `""` | Aliases: `FOUNDRY_ENDPOINT_JAPAN`, `AZURE_OPENAI_ENDPOINT_JAPAN` |
| `MICROSOFT_FOUNDRY_API_KEY` | `""` | Aliases: `FOUNDRY_API_KEY`, `AZURE_OPENAI_API_KEY` |
| `MICROSOFT_FOUNDRY_API_VERSION` | `2024-02-15-preview` | Aliases: `FOUNDRY_API_VERSION`, `AZURE_OPENAI_API_VERSION` |
| `MICROSOFT_FOUNDRY_DEFAULT_DEPLOYMENT` | `""` | Aliases: `FOUNDRY_DEFAULT_DEPLOYMENT`, `AZURE_OPENAI_DEFAULT_DEPLOYMENT` |
| `BEDROCK_API_KEY` | `""` | Amazon Bedrock Mantle API key |
| `BEDROCK_REGION` | `AWS_REGION` | Bedrock region |
| `BEDROCK_ENDPOINT` | `""` | Custom Bedrock Mantle endpoint |
| `GEMINI_API_KEY` | `""` | Google AI Studio API key |
| `GEMINI_BASE_URL` | `https://generativelanguage.googleapis.com` | Gemini base URL |

---

## 6. Verification & Build Commands

```bash
go test -count=1 ./...
go test -race ./...
CGO_ENABLED=0 go build -o ./bin/server ./cmd/server
go run ./cmd/bench -n 100000 -c 200
go run ./cmd/bench -n 100000 -c 200 -stream
```
