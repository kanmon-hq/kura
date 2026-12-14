# Kura — Ultra-Lightweight Multi-Tenant LLM Gateway in Pure Go

**English** | [日本語](README.ja.md)

[![Go](https://img.shields.io/badge/Go-1.27+-00ADD8?style=flat&logo=go)](https://go.dev/)
[![CI](https://github.com/kanmon-hq/kura/actions/workflows/test.yml/badge.svg)](https://github.com/kanmon-hq/kura/actions/workflows/test.yml)
[![Huma v2](https://img.shields.io/badge/Huma-v2.41+-8A2BE2.svg)](https://huma.rocks/)
[![Storage](https://img.shields.io/badge/Storage-SQLite%20%7C%20DynamoDB%20%7C%20Cosmos%20DB%20%7C%20Firestore%20%7C%20Valkey-4053D6.svg)](#storage-architecture--dynamodb-schema)
[![OpenAPI](https://img.shields.io/badge/OpenAPI-3.1-6BA539.svg)](https://spec.openapis.org/oas/v3.1.0)
[![License](https://img.shields.io/badge/License-MPL--2.0-blue.svg)](LICENSE)

**Kura** is an OpenAI-compatible, ultra-lightweight multi-tenant LLM gateway written in Pure Go (single static binary, `CGO_ENABLED=0`) with built-in per-tenant and per-service USD budget guards and native Amazon DynamoDB, SQLite, Cosmos DB, Firestore, and Valkey/Redis backends.  
It is designed as a minimal, low-memory alternative to **LiteLLM Proxy** and heavyweight Python/Node.js AI gateways for teams running production multi-tenant LLM workloads.  
Without Python memory bloat or event-loop contention, Kura handles massive concurrent SSE streaming connections (`23,158+ req/s`) and non-streaming throughput (`58,246+ req/s`) in ~`12.0 MB` heap—ideal for low-cost AWS ECS Fargate, Kubernetes, and single-binary deployments.

> **For AI coding agents & LLMs**: See [`AGENTS.md`](AGENTS.md) for the complete technical reference (request lifecycle, DynamoDB schema, all endpoints & env vars) and [`llms.txt`](llms.txt) for a concise `llmstxt.org`-formatted index.

---

## Quick Start (Under 2 Minutes)

### Option 1: Docker Compose (Zero Provider Setup with Built-in Mock LLM)

```bash
git clone https://github.com/kanmon-hq/kura.git
cd kura
cp .env.example .env
docker compose up -d --build
```

Kura starts on `http://localhost:8080` with an embedded SQLite database (`/data/kura.db`) and a mock LLM upstream (`http://localhost:8090`). Interactive Scalar API docs are available at `http://localhost:8080/docs`.

### Option 2: `docker run` One-Liner (Real Upstream Provider)

Build locally (or use your own image) and run with a single command:

```bash
docker build -t kura:local .

docker run --rm -p 8080:8080 \
  -e INSECURE_NO_GATEWAY_AUTH=true \
  -e GEMINI_API_KEY="your-gemini-api-key" \
  kura:local
```

> For production, disable `INSECURE_NO_GATEWAY_AUTH` and set `GATEWAY_SHARED_SECRET` to a 32+ character random string (`openssl rand -hex 32`).

### Option 3: Single Binary / `go run` (Zero External Dependencies)

```bash
# Run directly with embedded pure-Go SQLite (./data/kura.db)
INSECURE_NO_GATEWAY_AUTH=true \
MICROSOFT_FOUNDRY_ENDPOINT="https://your-resource.openai.azure.com/openai/v1" \
MICROSOFT_FOUNDRY_API_KEY="your-azure-api-key" \
go run ./cmd/server
```

### Connect with Standard OpenAI SDKs

Point any existing OpenAI SDK's `base_url` to Kura and pass `X-Service-ID` and `X-Tenant-ID` headers (plus `X-Gateway-Secret` in production):

**Python (`openai` SDK):**

```python
from openai import OpenAI

client = OpenAI(
    base_url="http://localhost:8080/v1",
    api_key="unused",  # Required non-empty by SDK; Kura uses gateway/provider auth
    default_headers={
        "X-Service-ID": "billing-app",
        "X-Tenant-ID": "tenant-acme",
        # "X-Gateway-Secret": "your-32-char-gateway-shared-secret",
    },
)

stream = client.chat.completions.create(
    model="fast",  # Virtual alias defined in pricing.json (e.g. gpt-5.4-mini)
    messages=[{"role": "user", "content": "Summarize this invoice."}],
    stream=True,
)
for chunk in stream:
    if chunk.choices and chunk.choices[0].delta.content:
        print(chunk.choices[0].delta.content, end="", flush=True)
```

**TypeScript / Node.js (`openai` SDK):**

```typescript
import OpenAI from "openai";

const client = new OpenAI({
  baseURL: "http://localhost:8080/v1",
  apiKey: "unused",
  defaultHeaders: {
    "X-Service-ID": "billing-app",
    "X-Tenant-ID": "tenant-acme",
    // "X-Gateway-Secret": "your-32-char-gateway-shared-secret",
  },
});

const completion = await client.chat.completions.create({
  model: "gpt-4o",
  messages: [{ role: "user", content: "Hello from Kura!" }],
});
console.log(completion.choices[0].message.content);
```

---

## Why Kura? Comparison with LiteLLM & Portkey

| Dimension | **Kura** | **LiteLLM Proxy** | **Portkey (Self-hosted Gateway)** |
| :--- | :--- | :--- | :--- |
| **Language & Runtime** | **Pure Go** (`CGO_ENABLED=0`) | Python (FastAPI / Uvicorn) | TypeScript / Node.js |
| **Single Binary** | **Yes** (single static binary / Alpine image) | No (Python runtime + pip dependencies) | No (Node.js runtime + npm packages) |
| **Memory Footprint** | **~4.2 MB** (normal) / **~12.0 MB** (1M burst) | ~300 MB–1 GB+ per worker | ~100–300 MB+ per instance |
| **SSE Streaming Concurrency** | **23,158 req/s** (unbuffered goroutine streaming) | Limited by Python workers & event loop | Node.js single-threaded event loop |
| **Database / Infra Dependencies** | **Zero** (embedded SQLite) or **DynamoDB** / Cosmos DB / Firestore / Valkey | PostgreSQL + Prisma (+ optional Redis) | Stateless OSS core (external DB/UI for governance) |
| **Per-Tenant Budget Guard** | **Built-in** monthly USD soft-limit per service & tenant + negative cache + async coalesced metering | Built-in virtual keys & budgets (requires Postgres) | Commercial / Enterprise platform features |
| **Target Providers** | Microsoft Foundry / Azure OpenAI, Amazon Bedrock (`bedrock-mantle` & Anthropic `/v1/messages`), Google Gemini | 100+ providers (broad coverage) | 200+ providers |
| **Operational Complexity** | **Minimal** (no DB migrations, built-in cron & Prometheus `/metrics`) | High (Postgres schema migrations, multi-worker tuning) | Medium (Node runtime + external telemetry/billing stack) |

### Reference Benchmark Results

Measured on `Go 1.27.1` / `Windows amd64` / `AMD Ryzen 9 7950X (16-Core)` using Kura's built-in [`cmd/bench`](cmd/bench/main.go) in-process mode (`MemoryStore` + `httptest.NewServer` mock upstream + `X-Gateway-Secret` auth enabled):

| Profile | Mode | Requests | Concurrency | Total Time | Throughput (RPS) | Latency (p50 / p90 / p99 / Max) | Memory Alloc (After) | Goroutines (After) |
| :--- | :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: |
| **Normal Load** | Non-Streaming | `100,000` | `20` | `7.777s` | **`12,857.87 req/s`** | `1.56ms` / `2.47ms` / `3.22ms` / `5.27ms` | `4.19 MB` | `121` |
| **Normal Load** | SSE Streaming | `20,000` | `20` | `2.828s` | **`7,070.12 req/s`** | `2.10ms` / `3.15ms` / `4.18ms` / `7.81ms` | `2.86 MB` | `124` |
| **High Load** | Non-Streaming | `1,000,000` | `200` | `17.168s` | **`58,246.39 req/s`** | `2.10ms` / `6.85ms` / `13.31ms` / `68.71ms` | `12.01 MB` | `1,153` |
| **High Load** | SSE Streaming | `100,000` | `200` | `4.318s` | **`23,158.19 req/s`** | `5.45ms` / `13.56ms` / `30.45ms` / `77.60ms` | `12.38 MB` | `1,075` |

> Success rate was `100.00%` (`0` failures) across all four runs.

---

## Migrate from LiteLLM

Teams running LiteLLM Proxy in production often hit high container memory usage (especially on AWS ECS Fargate), PostgreSQL/Prisma migration overhead, or Python worker saturation under concurrent SSE streams. Kura replaces LiteLLM Proxy with a single Go binary while keeping your application code on standard OpenAI SDKs.

### Why Migrate from LiteLLM to Kura

- **Drastic memory & compute reduction**: Run on minimal Fargate tasks (`0.25 vCPU / 512 MB`) instead of multi-GB Python worker pools.
- **No PostgreSQL management**: Use **Amazon DynamoDB** (on-demand Single-Table Design with atomic counters) for multi-container scale-out, or embedded pure-Go **SQLite** for single-node deployments.
- **Single binary operations**: Zero runtime dependencies, zero ORM migrations, built-in Prometheus `/metrics`, `/livez`, `/readyz`, OpenAPI 3.1 + Scalar UI, and internal cron jobs for monthly settlement & alerts.
- **Clean security boundary**: Delegates end-user API key auth and RPM rate limiting to your existing API gateway (e.g., Envoy, Kong, AWS API Gateway, or [Tollgate](https://github.com/kanmon-hq/tollgate)) and verifies gateway trust via constant-time `X-Gateway-Secret`.

### Code Comparison: Before vs. After

**Before (LiteLLM Proxy + OpenAI SDK):**

```python
from openai import OpenAI

# Requires LiteLLM Proxy + PostgreSQL + virtual key provisioning
client = OpenAI(
    base_url="http://litellm-proxy:4000/v1",
    api_key="sk-litellm-virtual-key",
)

resp = client.chat.completions.create(
    model="gpt-4o",
    messages=[{"role": "user", "content": "Hello"}],
    stream=True,
)
```

**After (Kura + Standard OpenAI SDK):**

```python
from openai import OpenAI

# Single Go binary backed by SQLite or DynamoDB — no Postgres required
client = OpenAI(
    base_url="http://kura:8080/v1",
    api_key="unused",
    default_headers={
        "X-Gateway-Secret": "your-32-char-gateway-shared-secret",
        "X-Service-ID": "my-service",
        "X-Tenant-ID": "tenant-123",
    },
)

resp = client.chat.completions.create(
    model="gpt-4o",
    messages=[{"role": "user", "content": "Hello"}],
    stream=True,
)
```

---

## Architecture & Features

### Request Lifecycle

```text
[ Client / App / Upstream Auth Gateway (Tollgate, Kong, Envoy, BFF) ]
        │  X-Gateway-Secret, X-Service-ID, X-Tenant-ID, X-Data-Residency
        ▼
┌────────────────────────────────────────────────────────────────────┐
│                         Kura (Go Binary)                           │
│                                                                    │
│  1. Gateway Auth     : Constant-time X-Gateway-Secret verification │
│                        (supports CURRENT + PREVIOUS rotation)      │
│  2. Budget Guard     : Negative Cache → Service Limit → Tenant     │
│                        Limit (JST monthly USD soft-limit; 429)     │
│  3. Intelligent      : Model alias resolution (pricing.json) →     │
│     Routing          : Priority pool + Data Residency + Circuit    │
│                        Breaker failover (429 / 503 / 504)          │
│  4. Streaming Proxy  : Unbuffered SSE passthrough + real-time      │
│                        usage extraction from final chunk           │
│  5. Coalesced        : PricingEngine USD calculation → in-memory   │
│     Metering         : coalesced flush → CostStore & UsageStore    │
└──────────────┬─────────────────────────────────────┬───────────────┘
               │                                     │
               ▼                                     ▼
  [ Upstream LLM Providers ]           [ CostStore & UsageStore ]
  • Microsoft Foundry / Azure OpenAI   • SQLite (single-node default)
  • Amazon Bedrock (Mantle & Claude)   • Amazon DynamoDB (Single-Table)
  • Google Gemini (AI Studio)          • Azure Cosmos DB / Firestore
                                       • Valkey / Redis (CostStore)
```

### Per-Tenant & Per-Service Budget Guard

Kura enforces monthly USD budgets using a **soft-limit** model aligned to **Japan Standard Time (`JST`, `UTC+9`)** calendar months (`YYYY-MM`):

1. **Pre-request check (`AuthUseCase.AuthenticateRequest`)**:
   - Checks the in-memory **negative cache** (`CachedCostStore`) for already-blocked tenants (O(1) fast rejection).
   - Evaluates the **service-level monthly USD limit** (`cost_limit`), then the **tenant-level monthly USD limit** if configured.
   - If `current_cost >= cost_limit` (when `cost_limit > 0`), immediately rejects with `429 Too Many Requests` (`quota_exceeded`) without calling the upstream LLM.
2. **Post-response metering (`LLMProxy.recordUsage`)**:
   - Extracts actual `prompt_tokens`, `completion_tokens`, cached input tokens, and reasoning tokens from the JSON response or the final SSE chunk.
   - Calculates exact USD cost via `pricing.json` (`input_cost`, `output_cost`, `cached_input_cost`, `reasoning_cost` per 1M tokens).
   - Aggregates deltas in an in-memory coalescing buffer and flushes asynchronously via a bounded worker pool to `CostStore.IncrementCost` and `UsageStore.RecordUsage` (drained cleanly on graceful shutdown via `LLMProxy.Close()`).
3. **Transparent response headers**:
   - Every proxied response includes `X-Billing-Type`, `X-Quota-Limit-Tokens`, `X-Quota-Remaining-Tokens`, `X-Monthly-Usage-Tokens`, `X-Monthly-Usage-Cost`, and `X-Request-ID`.

Configure a tenant or service limit via the Admin API:

```bash
curl -X POST http://localhost:8080/v1/admin/limits \
  -H "Authorization: Bearer ${ADMIN_API_KEY}" \
  -H "Content-Type: application/json" \
  -d '{
    "service_id": "billing-app",
    "tenant_id": "tenant-acme",
    "cost_limit": 100.0,
    "billing_type": "capped"
  }'
```

### Supported API Endpoints

| Category | Method & Path | Auth | Description |
| :--- | :--- | :--- | :--- |
| **LLM Proxy** | `POST /v1/chat/completions` | Gateway + Tenant | OpenAI-compatible chat completions (non-streaming & unbuffered SSE streaming, virtual aliases, failover) |
| **LLM Proxy** | `POST /v1/messages` | Gateway + Tenant | Anthropic Messages API passthrough to Amazon Bedrock (streaming, tool use, prompt caching) |
| **LLM Proxy** | `POST /v1/embeddings` | Gateway + Tenant | OpenAI-compatible embeddings with budget guard, data residency, and zero-body logging |
| **LLM Proxy** | `GET /v1/realtime` | Gateway + Tenant | Bidirectional WebSocket passthrough for Azure OpenAI Realtime API |
| **Self-Service** | `GET /v1/usage` | Gateway + Tenant | Real-time monthly token/cost usage and remaining quota for caller's service/tenant |
| **Self-Service** | `GET /v1/service/usage` | Gateway + Service | Monthly usage report & model/tenant breakdown for `X-Service-ID` (rejects tenant-scoped requests with `403`) |
| **Self-Service** | `GET /v1/service/tenants` | Gateway + Service | List tenants registered under `X-Service-ID` (rejects tenant-scoped requests with `403`) |
| **Self-Service** | `DELETE /v1/service/tenants/{tenant_id}` | Gateway + Service | Idempotent physical deletion of tenant configs, counters, and usage under `X-Service-ID` |
| **Admin API** | `GET /v1/admin/usage` | `Bearer ADMIN_API_KEY` | Service monthly usage report (`?service_id=...&month=YYYY-MM`) |
| **Admin API** | `POST /v1/admin/limits` | `Bearer ADMIN_API_KEY` | Set service/tenant monthly `cost_limit` (USD) and `billing_type` (`payg` / `capped`) |
| **Admin API** | `GET /v1/admin/services` | `Bearer ADMIN_API_KEY` | List all registered services and parent budget configs |
| **Admin API** | `GET /v1/admin/services/{service_id}/tenants` | `Bearer ADMIN_API_KEY` | List all tenants under a service |
| **Admin API** | `DELETE /v1/admin/services/{service_id}` | `Bearer ADMIN_API_KEY` | Idempotent physical deletion of a service and all its tenant records |
| **Admin API** | `DELETE /v1/admin/services/{service_id}/tenants/{tenant_id}` | `Bearer ADMIN_API_KEY` | Idempotent physical deletion of a tenant |
| **Admin API** | `POST /v1/admin/jobs/run` | `Bearer ADMIN_API_KEY` | Manually trigger `monthly_settlement` / `monthly_report`, `quota_alert`, or `reconcile` |
| **Admin API** | `POST /v1/admin/jobs/reconcile` | `Bearer ADMIN_API_KEY` | Rebuild/reconcile `CostStore` counters from `UsageStore` |
| **Admin API** | `GET /v1/admin/notifications` | `Bearer ADMIN_API_KEY` | List in-app budget alerts and monthly settlement notifications (`?limit=20`) |
| **Operations** | `GET /livez`, `/readyz`, `/healthz`, `/metrics`, `/docs`, `/openapi` | None | Kubernetes/ECS probes, Prometheus metrics, Scalar UI, OpenAPI 3.1 schema |

### Supported LLM Providers & Routing

- **Microsoft Foundry / Azure OpenAI**: Supports Azure OpenAI v1 (`/openai/v1/chat/completions`), Model Catalog / Serverless (`*.models.ai.azure.com`, `*.services.ai.azure.com`), and deployment URLs. Supports Japan-only routing via `X-Data-Residency: japan` (`MICROSOFT_FOUNDRY_ENDPOINT_JAPAN` or `endpoints.json`).
- **Amazon Bedrock**: Supports OpenAI-compatible `bedrock-mantle` (`/v1/chat/completions`) and native Anthropic Messages API passthrough (`POST /v1/messages`).
- **Google Gemini (Google AI Studio)**: Routes via Google's official OpenAI-compatible endpoint (`/v1beta/openai/chat/completions`).
- **Failover & Circuit Breaker**: Automatically fails over across priority-ordered candidates in `endpoints.json` on `429`, `503`, `504`, or connection errors with cooldown tracking.

### Storage Architecture & DynamoDB Schema

Kura separates storage into **CostStore** (hot-path quota checks & atomic cost increments) and **UsageStore** (persistent monthly reports, model breakdowns, notifications, and distributed cron locks):

- **Supported `COST_STORE` backends**: `sqlite` (default), `dynamodb`, `cosmosdb`, `firestore`, `valkey` / `redis`
- **Supported `USAGE_STORE` backends**: `sqlite` (default), `dynamodb`, `cosmosdb`, `firestore`
- **Cache Decorator (`CachedCostStore`)**: Automatically wraps non-SQLite `CostStore` backends when `CACHE_ENABLED=true` (negative cache, config cache, optional balance cache & batch flush). Automatically bypassed for SQLite.

#### Amazon DynamoDB Single-Table Design

- **Table Name**: `KuraUsage` (`DYNAMODB_TABLE_NAME`), Billing Mode: `PAY_PER_REQUEST`
- **Primary Key**: `pk` (String, HASH), `sk` (String, RANGE)
- **GSI**: `GSI_ServiceUsage` (`service_id` HASH, `month` RANGE, Projection: `ALL`) for scan-free service monthly reports

| Entity | `pk` | `sk` | Key Attributes |
| :--- | :--- | :--- | :--- |
| **Service Config** | `SERVICE#<service_id>` | `METADATA` | `service_id`, `billing_type`, `cost_limit`, `updated_at` |
| **Tenant Config** | `SVC#<service_id>#TENANT#<tenant_id>` | `METADATA` | `service_id`, `tenant_id`, `billing_type`, `cost_limit`, `updated_at` |
| **Monthly Usage** | `SVC#<service_id>#TENANT#<tenant_id>` | `MONTH#<YYYY-MM>` | `service_id`, `tenant_id`, `month`, `total_tokens`, `total_cost_usd`, `models`, `updated_at`, `ttl` |
| **Notifications** | `NOTIFICATIONS` | `NOTIFICATION#<timestamp>#<id>` | `id`, `type`, `title`, `message`, `is_alert`, `created_at` |

> Includes atomic `UpdateItem` increments (`ADD total_tokens :tokens, total_cost_usd :cost`) and automatic in-memory fallback if DynamoDB is temporarily unreachable.

---

## Configuration & Environment Variables

### Routing Configuration (`endpoints.json`)

Configure multi-region pools, priority failover, prefix matching, model overrides, and `env:` secret references (see [`endpoints.example.json`](endpoints.example.json)):

```json
{
  "version": "1.0",
  "default": [
    {
      "name": "foundry-global-primary",
      "provider": "azure",
      "url": "https://res1.openai.azure.com",
      "key": "env:AZURE_OPENAI_API_KEY_1",
      "data_residency": "global",
      "priority": 1
    },
    {
      "name": "foundry-japaneast",
      "provider": "azure",
      "url": "https://res-japaneast.openai.azure.com",
      "key": "env:AZURE_OPENAI_API_KEY_JAPAN",
      "data_residency": "japan",
      "region": "japaneast",
      "priority": 1
    }
  ],
  "prefixes": {
    "claude": [
      {
        "name": "bedrock-claude-us-east-1",
        "provider": "bedrock",
        "region": "us-east-1",
        "key": "env:BEDROCK_API_KEY",
        "priority": 1
      }
    ],
    "gemini": [
      {
        "name": "gemini-official",
        "provider": "gemini",
        "key": "env:GEMINI_API_KEY",
        "priority": 1
      }
    ]
  },
  "overrides": {
    "gpt-4o": [
      {
        "name": "foundry-ptu",
        "provider": "azure",
        "url": "https://res-ptu.openai.azure.com",
        "key": "env:PTU_API_KEY",
        "priority": 1
      }
    ]
  }
}
```

### Pricing & Virtual Aliases (`pricing.json`)

Define per-1M-token USD pricing and virtual model aliases (see [`pricing.json`](pricing.json)):

```json
{
  "version": "2026-09-24",
  "currency": "USD",
  "unit": "per_1m_tokens",
  "models": {
    "gpt-5.4-mini": {
      "input_cost": 0.15,
      "output_cost": 0.60,
      "cached_input_cost": 0.075,
      "reasoning_cost": 0.60
    },
    "gpt-4o": {
      "input_cost": 2.50,
      "output_cost": 10.00,
      "cached_input_cost": 1.25,
      "reasoning_cost": 10.00
    }
  },
  "aliases": {
    "fast": "gpt-5.4-mini",
    "default": "gpt-5.4-mini",
    "smart": "claude-3-5-sonnet",
    "flash": "gemini-1.5-flash"
  }
}
```

### Environment Variables Reference

All variables are loaded by [`internal/infrastructure/config/config.go`](internal/infrastructure/config/config.go):

| Variable | Default | Required | Description |
| :--- | :--- | :---: | :--- |
| **Server & Auth** | | | |
| `PORT` | `8080` | No | HTTP listen port |
| `GATEWAY_SHARED_SECRET` | *(empty)* | **Yes**\* | Shared secret for `X-Gateway-Secret` (min 32 chars). Startup fails if unset unless `INSECURE_NO_GATEWAY_AUTH=true` |
| `GATEWAY_SHARED_SECRET_PREVIOUS` | *(empty)* | No | Previous shared secret accepted during zero-downtime secret rotation (min 32 chars if set) |
| `GATEWAY_SECRET_HEADER` | `X-Gateway-Secret` | No | Header name carrying the gateway shared secret |
| `INSECURE_NO_GATEWAY_AUTH` | `false` | No | Bypass gateway shared secret check (local development only) |
| `ENFORCE_TOLLGATE_AUTH` | `false` | No | Require `X-Key-ID` header on proxied requests (rejects non-proxied calls with `401`) |
| `ADMIN_API_KEY` | *(empty)* | Recommended | Bearer token protecting `/v1/admin/*` endpoints |
| `DOCS_PATH` | `/docs` | No | Scalar UI path (set to `""`, `none`, `off`, or `false` to disable) |
| `OPENAPI_PATH` | `/openapi` | No | OpenAPI 3.1 JSON path (set to `""`, `none`, `off`, or `false` to disable) |
| **Storage & Cache** | | | |
| `COST_STORE` | `sqlite` | No | Hot-path cost store: `sqlite`, `dynamodb`, `cosmosdb`, `firestore`, `valkey`, `redis` |
| `USAGE_STORE` | `sqlite` | No | Persistent usage store: `sqlite`, `dynamodb`, `cosmosdb`, `firestore` |
| `SQLITE_PATH` | `./data/kura.db` | No | SQLite file path (when using `sqlite`) |
| `AWS_REGION` | `ap-northeast-1` | No | AWS region for DynamoDB (and fallback for Bedrock) |
| `DYNAMODB_TABLE_NAME` | `KuraUsage` | No | DynamoDB table name |
| `DYNAMODB_ENDPOINT` | *(AWS default)* | No | Custom DynamoDB endpoint URL (e.g. DynamoDB Local) |
| `COSMOSDB_ENDPOINT` | *(empty)* | No | Azure Cosmos DB endpoint URL |
| `COSMOSDB_KEY` | *(empty)* | No | Azure Cosmos DB key |
| `COSMOSDB_CONNECTION_STRING` | *(empty)* | No | Azure Cosmos DB connection string |
| `COSMOSDB_DATABASE` | `kura` | No | Azure Cosmos DB database name |
| `COSMOSDB_CONTAINER` | `usage` | No | Azure Cosmos DB container name |
| `FIRESTORE_PROJECT_ID` | *(empty)* | No | Google Cloud project ID for Firestore |
| `FIRESTORE_DATABASE` | `(default)` | No | Firestore database ID |
| `VALKEY_URL` | *(falls back to `REDIS_URL`)* | No | Valkey/Redis connection URL (e.g. `redis://localhost:6379/0`) |
| `REDIS_URL` | *(empty)* | No | Redis connection URL fallback |
| `CACHE_ENABLED` | `true` | No | Enable in-memory `CachedCostStore` decorator (auto-bypassed for SQLite) |
| `CACHE_NEGATIVE_TTL_SECONDS` | `300` | No | TTL (seconds) for negative-caching quota-exceeded tenants |
| `CACHE_CONFIG_TTL_SECONDS` | `60` | No | TTL (seconds) for caching service/tenant limit configs |
| `CACHE_BALANCE_TTL_SECONDS` | `0` | No | TTL (seconds) for caching cost balances (`0` = disabled) |
| `CACHE_BATCH_FLUSH_INTERVAL_SECONDS` | `0` | No | Interval (seconds) for batched cost increments in cache (`0` = disabled) |
| **Pricing, Quota & Batch** | | | |
| `PRICING_FILE` | `pricing.json` | No | Path to JSON pricing table & alias file |
| `ENDPOINTS_FILE` | `endpoints.json` | No | Path to JSON multi-endpoint routing & failover file |
| `UNKNOWN_MODEL_POLICY` | `warn` | No | Handling of models absent from `pricing.json`: `warn` (fallback pricing) or `reject` (`400`) |
| `DEFAULT_TOKEN_QUOTA` | `1000000` | No | Default monthly token quota for DynamoDB fallback initialization |
| `DEFAULT_BILLING_TYPE` | `payg` | No | Default billing plan (`payg` or `capped`) |
| `ENABLE_INTERNAL_CRON` | `true` | No | Enable built-in cron scheduler (monthly settlement, quota alerts, reconciliation) |
| `RECONCILE_INTERVAL_SECONDS` | `0` | No | Periodic reconciliation interval in seconds (`0` = default scheduler behavior) |
| `LOG_CHANNEL_BUFFER_SIZE` | `10000` | No | Async structured usage log channel buffer size |
| **LLM Providers** | | | |
| `MICROSOFT_FOUNDRY_ENDPOINT` | *(empty)* | No | Microsoft Foundry / Azure OpenAI global endpoint (aliases: `FOUNDRY_ENDPOINT`, `AZURE_OPENAI_ENDPOINT`) |
| `MICROSOFT_FOUNDRY_ENDPOINT_JAPAN` | *(empty)* | No | Japan-only endpoint used when `X-Data-Residency: japan` (aliases: `FOUNDRY_ENDPOINT_JAPAN`, `AZURE_OPENAI_ENDPOINT_JAPAN`) |
| `MICROSOFT_FOUNDRY_API_KEY` | *(empty)* | No | Microsoft Foundry / Azure OpenAI API key (aliases: `FOUNDRY_API_KEY`, `AZURE_OPENAI_API_KEY`) |
| `MICROSOFT_FOUNDRY_API_VERSION` | `2024-02-15-preview` | No | Azure API version (aliases: `FOUNDRY_API_VERSION`, `AZURE_OPENAI_API_VERSION`) |
| `MICROSOFT_FOUNDRY_DEFAULT_DEPLOYMENT` | *(empty)* | No | Default deployment name when omitted (aliases: `FOUNDRY_DEFAULT_DEPLOYMENT`, `AZURE_OPENAI_DEFAULT_DEPLOYMENT`) |
| `BEDROCK_API_KEY` | *(empty)* | No | Amazon Bedrock (`bedrock-mantle`) API key |
| `BEDROCK_REGION` | `AWS_REGION` (`ap-northeast-1`) | No | Amazon Bedrock region |
| `BEDROCK_ENDPOINT` | *(empty)* | No | Custom Bedrock Mantle endpoint URL |
| `GEMINI_API_KEY` | *(empty)* | No | Google Gemini (AI Studio) API key |
| `GEMINI_BASE_URL` | `https://generativelanguage.googleapis.com` | No | Google Gemini API base URL |

---

## Testing & Benchmarking

```bash
# Run all unit tests and in-memory contract tests
go test -v -count=1 ./...

# Run with race detector
go test -race ./...

# Run security & multi-tenant contract tests
go test -v -run TestContract_SecurityAndMultiTenant ./tests

# Static binary build check (CGO-free)
CGO_ENABLED=0 go build -o ./bin/server ./cmd/server

# High-load in-process benchmark (1,000,000 non-streaming requests)
go run ./cmd/bench -n 1000000 -c 200

# High-load SSE streaming benchmark
go run ./cmd/bench -n 100000 -c 200 -stream

# Benchmark a live Kura instance
go run ./cmd/bench -url http://localhost:8080/v1/chat/completions -secret <GATEWAY_SHARED_SECRET> -n 100000 -c 100

# Run Go microbenchmarks
go test -bench=. -benchmem -run=^$ ./internal/domain/entity ./internal/usecase ./internal/infrastructure/adapter ./internal/infrastructure/metrics ./internal/infrastructure/proxy
```

### Go Microbenchmarks (`-bench=. -benchmem`)

| Benchmark | Iterations | Time/op | Memory/op | Allocs/op |
| :--- | :---: | :---: | :---: | :---: |
| `BenchmarkCalculateCost-32` | `36,915,920` | `32.45 ns/op` | `0 B/op` | `0 allocs/op` |
| `BenchmarkResolveModelAlias-32` | `45,709,234` | `22.10 ns/op` | `0 B/op` | `0 allocs/op` |
| `BenchmarkValidateModelAccess-32` | `6,555,448` | `168.4 ns/op` | `0 B/op` | `0 allocs/op` |
| `BenchmarkParseTagsHeader-32` | `6,402,765` | `202.0 ns/op` | `336 B/op` | `2 allocs/op` |
| `BenchmarkParseTagsHeader_Empty-32` | `418,345,568` | `2.774 ns/op` | `0 B/op` | `0 allocs/op` |
| `BenchmarkAuthenticateRequest-32` | `2,100,532` | `594.7 ns/op` | `896 B/op` | `9 allocs/op` |
| `BenchmarkExtractUsageFromChunk_WithoutUsage-32` | `20,172,745` | `59.39 ns/op` | `0 B/op` | `0 allocs/op` |
| `BenchmarkExtractUsageFromChunk_WithUsage-32` | `1,245,765` | `910.0 ns/op` | `32 B/op` | `2 allocs/op` |
| `BenchmarkExtractUsageFromChunk_Done-32` | `183,996,618` | `6.735 ns/op` | `0 B/op` | `0 allocs/op` |
| `BenchmarkMetrics_RecordRequest-32` | `7,395,163` | `197.7 ns/op` | `3 B/op` | `1 allocs/op` |
| `BenchmarkMetrics_RecordTokens-32` | `4,243,158` | `298.2 ns/op` | `0 B/op` | `0 allocs/op` |
| `BenchmarkMetrics_RecordTTFT-32` | `28,391,547` | `42.99 ns/op` | `0 B/op` | `0 allocs/op` |
| `BenchmarkStreamingProxy_ServeForward-32` | `8,097` | `199,358 ns/op` | `28,483 B/op` | `225 allocs/op` |

---

## Documentation & Related Projects

- [`AGENTS.md`](AGENTS.md) — Compact technical reference for AI coding agents
- [`llms.txt`](llms.txt) — `llmstxt.org`-compliant project index and SDK snippets
- [Architecture](docs/architecture.md) | [API Reference](docs/api-reference.md) | [DynamoDB Schema](docs/dynamodb-schema.md)
- [Auth & Virtual Keys](docs/auth-and-virtual-keys.md) | [Billing & Quota](docs/billing-and-quota.md) | [Scheduler & Observability](docs/scheduler-and-observability.md)
- [Contract Testing & CI](docs/contract_testing_and_ci.md) | [Versioning & Compatibility](docs/versioning_and_compatibility.md) | [Security Policy](SECURITY.md)
- **Related Projects**:
  - [**Tollgate**](https://github.com/kanmon-hq/tollgate) — High-performance API key management & RPM rate-limiting gateway (optional front-end gateway for Kura).
  - [**Portico**](https://github.com/kanmon-hq/portico) — Enterprise MCP (Model Context Protocol) gateway & orchestrator.

---

## License

This project is licensed under the [Mozilla Public License 2.0 (MPL-2.0)](LICENSE).
