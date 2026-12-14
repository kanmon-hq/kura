# Architecture & System Design Specification

**English** | [日本語](ja/architecture.md)

## 1. System Overview & Architecture

**Kura** is an ultra-lightweight, high-performance multi-tenant LLM API gateway that centralizes and proxies access to Large Language Models (LLMs).  
It exposes OpenAI-compatible interfaces and routes traffic with minimal latency across Microsoft Foundry (formerly Azure AI Foundry / Azure OpenAI), Google Gemini, and Amazon Bedrock.

Kura can run standalone or sit behind an upstream authentication proxy or API gateway (such as Tollgate, Kong, Envoy, or AWS API Gateway) as part of a defense-in-depth architecture.

```text
                       +-----------------------------+
                       |      Client Application     |
                       +-----------------------------+
                                      |
                                      | HTTP / WebSocket
                                      v
                       +-----------------------------+
                       |  Upstream Auth Gateway (Opt)|
                       |  (Tollgate / Kong / ALB)    |
                       |  - End-user Auth / RPM      |
                       |  - Injects X-Gateway-Secret |
                       +-----------------------------+
                                      |
                                      v
       +-------------------------------------------------------------+
       |                         Kura                                |
       |  - Gateway trust check (constant-time X-Gateway-Secret)     |
       |  - Tenant resolution (X-Tenant-ID, X-Service-ID) & authz    |
       |  - Virtual model alias resolution (fast, smart, flash)      |
       |  - Real-time monthly USD budget guard (soft-limit 429)      |
       |  - Japan data residency routing (X-Data-Residency: japan)   |
       |  - Unknown parameter passthrough (thinking, etc.)           |
       |  - Unbuffered SSE streaming (X-Accel-Buffering: no)         |
       |  - Async structured logging (UsageLogEvent) & tracing       |
       +-------------------------------------------------------------+
              |                      |                      |
              v                      v                      v
       +---------------+     +---------------+     +--------------------+
       |  MS Foundry   |     | Google Gemini |     |   Amazon Bedrock   |
       |  (GPT/Claude) |     |  (AI Studio)  |     |  (bedrock-mantle)  |
       +---------------+     +---------------+     +--------------------+
              ^                      ^                      ^
              |                      |                      |
              +----------------------+----------------------+
                                     |
               ┌─────────────────────┴─────────────────────┐
               ▼ (Quota check / Atomic increment)          ▼ (Usage records / Reports / Locks)
     +---------------------------+             +-------------------------------+
     |    CostStore (Hot Path)   |             |     UsageStore (Cold Path)    |
     | SQLite / DynamoDB / Valkey|             | SQLite / DynamoDB / Cosmos DB |
     | Cosmos DB / Firestore     |             | Firestore                     |
     +---------------------------+             +-------------------------------+
               │                                               │
               └────────────────── Reconcile ──────────────────┘
```

---

## 2. Layered Design (Standard Go Project Layout)

Kura follows Clean Architecture principles where all dependencies point inward toward the domain layer.

```text
kura/
├── cmd/
│   ├── server/                     # Main gateway entrypoint (main.go)
│   ├── mock_server/                # Built-in mock LLM upstream for local testing
│   └── bench/                      # High-load benchmark tool (non-streaming & SSE)
├── internal/
│   ├── domain/                     # [Domain Layer] Pure business rules & models (zero external deps)
│   │   ├── entity/                 # Chat, Tenant, Pricing, Usage, Error, Model, Routing
│   │   ├── repository/             # CostStore / UsageStore interfaces
│   │   └── service/                # Adapter, UsageLogger, PricingEngine interfaces
│   ├── usecase/                    # [UseCase Layer] Business workflows composing domain entities
│   │   ├── auth_usecase.go         # Tenant resolution, tag extraction, monthly USD budget guard
│   │   ├── chat_usecase.go         # Model alias resolution, provider selection, model allowlist
│   │   ├── admin_usecase.go        # Admin APIs, limit CRUD, usage reporting, physical deletion
│   │   └── batch_usecase.go        # Monthly reports, quota alerts, counter reconciliation
│   ├── infrastructure/             # [Infrastructure Layer] Concrete external adapters & storage
│   │   ├── adapter/                # Microsoft Foundry / Bedrock / Gemini adapters
│   │   ├── cache/                  # Cache decorator (negative cache, config cache, batch flush)
│   │   ├── config/                 # Environment variable loader & Fail-Fast validation (config.go)
│   │   ├── cosmosdb/               # Azure Cosmos DB store (NoSQL API)
│   │   ├── dynamodb/               # Amazon DynamoDB store (Single-Table Design)
│   │   ├── firestore/              # Google Cloud Firestore store
│   │   ├── logger/                 # Async channel structured console logger
│   │   ├── memory/                 # In-memory store (tests & benchmarks only)
│   │   ├── metrics/                # Prometheus metrics collector
│   │   ├── notifier/               # In-app notification & log adapter
│   │   ├── proxy/                  # Reverse proxy, SSE streaming, usage extraction, coalesced flush
│   │   ├── scheduler/              # Autonomous cron & reconciliation scheduler
│   │   ├── sqlite/                 # Pure-Go SQLite store (CGO-free)
│   │   ├── store/                  # Store factory & backend combination validation
│   │   ├── valkey/                 # Valkey / Redis hot-path cost store
│   │   └── websocket/              # Realtime API WebSocket passthrough
│   └── delivery/                   # [Delivery Layer] HTTP & API adapters
│       └── http/
│           ├── api.go              # Huma v2 OpenAPI 3.1 & Scalar UI registration
│           ├── handler.go          # HTTP handlers (/v1/chat/completions, /v1/realtime, /v1/usage, etc.)
│           ├── admin_handler.go    # Admin API handlers (/v1/admin/*)
│           ├── middleware.go       # Gateway shared secret verification & context injection
│           ├── cors.go             # CORS middleware
│           └── response.go         # JSON response & error helpers
├── deploy/
│   └── monitoring/                 # Prometheus & Grafana provisioning & dashboards
├── pricing.json                    # Per-model USD pricing table & virtual aliases
└── docs/                           # Technical specifications (English & docs/ja/ Japanese)
```

---

## 3. Routing & Provider Resolution

### 3.1 Virtual Model Aliases (Model Alias Routing)

Kura supports virtual model aliases so client applications avoid hardcoding specific vendor model versions:

| Virtual Alias | Resolved Model | Target Provider | Typical Use Case |
| :--- | :--- | :--- | :--- |
| `fast`, `default` | `gpt-5.4-mini` | Microsoft Foundry | Low-latency, low-cost general tasks |
| `smart`, `code` | `claude-3-5-sonnet` | Microsoft Foundry | Complex reasoning, coding, instruction following |
| `flash` | `gemini-1.5-flash` | Google Gemini | Large context, multimodal, high-speed processing |

> When a client specifies an explicit model ID (e.g., `gpt-4o`, `anthropic.claude-3-5-sonnet-20240620-v1:0`), Kura routes it directly without alias translation.

### 3.2 Japan Data Residency

When a client sends `X-Data-Residency: japan`, Microsoft Foundry requests automatically route to the Japan-only endpoint (`MICROSOFT_FOUNDRY_ENDPOINT_JAPAN` or `data_residency: "japan"` candidates in `endpoints.json`). Otherwise, global endpoints (`MICROSOFT_FOUNDRY_ENDPOINT`) are used.

### 3.3 Unknown Parameter Passthrough (FR-06)

Vendor-specific or newly introduced parameters (e.g., `thinking: { type: "enabled", budget_tokens: 1024 }`, `reasoning_effort`) outside the core struct fields are preserved in `ExtraFields` and merged unchanged into the upstream request JSON.

---

## 4. Storage Architecture & Caching Layer

### 4.1 Separation of `CostStore` and `UsageStore`

- **`CostStore` (Hot Path)**: Optimized for fast monthly budget checks (soft-limit) and atomic cost increments (`sqlite`, `dynamodb`, `cosmosdb`, `firestore`, `valkey`/`redis`).
- **`UsageStore` (Persistent / Analytics)**: Stores persistent monthly usage records, model breakdowns, distributed cron locks, and notifications (`sqlite`, `dynamodb`, `cosmosdb`, `firestore`).

### 4.2 In-Memory Cache Decorator (`CachedCostStore`)

For multi-container deployments (automatically bypassed when `COST_STORE=sqlite`), `CachedCostStore` minimizes remote store pressure on the hot path:

1. **Negative Cache**: Caches quota-exceeded tenants locally so subsequent requests are rejected with `429` in O(1) without hitting the store.
2. **Config Cache**: Caches service/tenant limit configurations locally (default TTL: 60s).
3. **Optional Balance & Batch-Flush Cache**: Optionally caches balances and batches cost increments.

---

## 5. Performance & Benchmarking

Kura minimizes GC pressure on hot paths and long-lived SSE streams through zero-allocation helpers and coalesced asynchronous usage flushing (`LLMProxy`).

```bash
# Run Go microbenchmarks across all hot-path packages
go test -bench=. -benchmem -run=^$ ./internal/domain/entity ./internal/usecase ./internal/infrastructure/adapter ./internal/infrastructure/metrics ./internal/infrastructure/proxy

# Run high-load in-process load benchmark
go run ./cmd/bench -n 1000000 -c 200
```

---

## 6. Recommended Deployment Architectures

```mermaid
flowchart TD
    subgraph Clients["Client Applications"]
        App1["Internal Services<br/>(OpenAI SDK)"]
        App2["Confidential / PII Workloads<br/>(X-Data-Residency: japan)"]
    end

    subgraph GatewayLayer["Kura Gateway Layer (ECS / Cloud Run / K8s)"]
        Kura["Kura (LLM Gateway)"]
        CB["Circuit Breaker<br/>(429 Cooldown & Transparent Failover)"]
    end

    subgraph StorageLayer["Storage Layer"]
        CostStore["CostStore (Hot: Balances)<br/>Valkey / Redis / NoSQL"]
        UsageStore["UsageStore (Cold: Audit & Reports)<br/>DynamoDB / Cosmos DB / Firestore"]
    end

    subgraph ProviderLayer["Upstream LLM Providers"]
        subgraph Azure["Azure OpenAI / Microsoft Foundry"]
            AzGlobal1["1. Global Standard (Sub-1)<br/>gpt-4o, gpt-5.4-mini"]
            AzGlobal2["2. Global Standard (Sub-2 / Backup)<br/>gpt-4o (429 Failover)"]
            AzJapan["3. Japan East (Japan-Only)<br/>gpt-4o, gpt-5.4-mini"]
        end
        subgraph AWS["Amazon Bedrock"]
            Bedrock["4. Bedrock (us-east-1)<br/>claude-3-5-sonnet, haiku"]
        end
        subgraph GCP["Google Cloud"]
            Gemini["5. Gemini API<br/>gemini-1.5-pro, flash"]
        end
    end

    App1 --> Kura
    App2 -->|X-Data-Residency: japan| Kura

    Kura <--> CostStore
    Kura --> UsageStore

    Kura -->|Default GPT| AzGlobal1
    AzGlobal1 -.->|On 429| AzGlobal2
    Kura -->|Japan Residency| AzJapan
    Kura -->|Claude| Bedrock
    Kura -->|Gemini| Gemini
```

### 6.1 Endpoint Pool Layout

| # | Purpose | Provider / Region | Models | Role |
| :---: | :--- | :--- | :--- | :--- |
| **1** | **GPT Primary** | Azure OpenAI (Global Standard - Sub A) | `gpt-4o`, `gpt-5.4-mini` | Handles primary traffic |
| **2** | **GPT Failover** | Azure OpenAI (Global Standard - Sub B) | `gpt-4o` | Automatic failover target on `429` / `503` |
| **3** | **Japan-Only** | Azure OpenAI (Japan East) | `gpt-4o`, `gpt-5.4-mini` | Used exclusively when `X-Data-Residency: japan` |
| **4** | **Claude** | Amazon Bedrock (`us-east-1` or `ap-northeast-1`) | `claude-3-5-sonnet`, `haiku` | Coding, complex reasoning, long-context analysis |
| **5** | **Gemini** | Google Gemini (AI Studio) | `gemini-1.5-flash`, `pro` | High-speed, multimodal, cost-efficient tasks |

### 6.2 Storage Selection Guidelines

- **Small-scale / PoC (Single Container)**: `COST_STORE=sqlite` + `USAGE_STORE=sqlite` (zero external infra).
- **AWS Production (Horizontal Scale-Out)**: `COST_STORE=dynamodb` + `USAGE_STORE=dynamodb` (or `COST_STORE=valkey` + `USAGE_STORE=dynamodb`).
- **Azure Production (Horizontal Scale-Out)**: `COST_STORE=cosmosdb` + `USAGE_STORE=cosmosdb`.
- **Google Cloud Production (Horizontal Scale-Out)**: `COST_STORE=firestore` + `USAGE_STORE=firestore`.
