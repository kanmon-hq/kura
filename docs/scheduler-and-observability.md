# Scheduler & Observability Specification

**English** | [日本語](ja/scheduler-and-observability.md)

## 1. Overview

Kura embeds an in-process cron scheduler (`CronScheduler`) so monthly reporting, budget alerting, and counter reconciliation run autonomously inside the Go binary without external AWS EventBridge or Lambda infrastructure.  
It also emits non-blocking, structured JSON usage logs and native Prometheus metrics.

---

## 2. Built-in Batch Scheduler (`CronScheduler`)

### 2.1 Scheduled Jobs (JST / UTC+9)

| Job Name | Schedule | Distributed Lock Key | TTL | Description |
| :--- | :--- | :--- | :--- | :--- |
| **Monthly Settlement Report** (`monthly_report`) | 1st of each month at `00:05 JST` | `monthly_report#<YYYY-MM>` | 30 days | Aggregates prior-month token & USD spend across all services/tenants and writes notification summaries |
| **Quota Alert Check** (`quota_alerts`) | Hourly at `:00 JST` | `quota_alert#<YYYY-MM-DD-HH>` | 1 hour | Detects `capped` tenants exceeding 80% / 90% monthly budget utilization and emits alerts |
| **Balance Reconciliation** (`reconcile`) | Periodic (`RECONCILE_INTERVAL_SECONDS`) | `reconcile#<YYYY-MM>` | 10 min | Rebuilds `CostStore` (e.g., Valkey/Redis) balances from authoritative `UsageStore` records |

> All jobs can also be triggered manually via `POST /v1/admin/jobs/run` and `POST /v1/admin/jobs/reconcile`.

### 2.2 Distributed Locking

To prevent duplicate job execution across auto-scaled containers, Kura acquires a TTL-bounded lock in `UsageStore` (`DynamoDB`, `Cosmos DB`, `Firestore`, or `SQLite`):

1. Constructs a deterministic lock key (e.g., `LOCK#monthly_report#2026-09`).
2. Attempts a conditional write / transactional lock acquisition.
3. Only the instance acquiring the lock executes the job; peer instances skip cleanly.
4. TTL expiration ensures locks are automatically released if an instance terminates unexpectedly.

---

## 3. Observability & Structured Logging

### 3.1 Async Logging Architecture

When a request finishes, `LLMProxy` enqueues a `UsageLogEvent` onto a buffered Go channel (default `LOG_CHANNEL_BUFFER_SIZE=10000`) and returns immediately without blocking the response. A background worker writes single-line JSON events to `stdout` for ingestion by CloudWatch Logs, Firehose, or Fluent Bit.

```text
Client <─── Gateway Proxy (immediate response)
                 │ (non-blocking enqueue)
                 v
         Go Channel Buffer (10,000)
                 │
                 v (background worker)
         stdout (JSON lines) ───> CloudWatch Logs / Firehose / Loki
```

### 3.2 `UsageLogEvent` Schema

```json
{
  "request_id": "4b421984-d6a1-48b0-a822-cc3b872bf01a",
  "service_id": "payment-service",
  "tenant_id": "team-alpha",
  "user_id": "user-01",
  "model": "gpt-5.4-mini",
  "prompt_tokens": 15,
  "completion_tokens": 12,
  "total_tokens": 27,
  "cost_usd": 0.000009,
  "latency_ms": 142,
  "vendor_latency_ms": 141,
  "gateway_latency_ms": 1,
  "is_stream": true,
  "environment": "staging",
  "feature": "checkout-rag",
  "tags": {
    "team": "infra",
    "experiment": "v1"
  },
  "timestamp": "2026-09-17T01:51:53.671Z"
}
```

### 3.3 Distributed Tracing (W3C Trace Context)

Kura transparently forwards `traceparent` and `X-Request-ID` headers to upstream providers for end-to-end tracing across OpenTelemetry and AWS X-Ray.

### 3.4 Prometheus Metrics (`GET /metrics`)

| Metric | Type | Labels | Description |
| :--- | :---: | :--- | :--- |
| `kura_requests_total` | Counter | `model`, `status`, `stream`, `service_id` | Total proxied HTTP / WebSocket requests |
| `kura_tokens_total` | Counter | `model`, `type`, `service_id` | Cumulative token consumption |
| `kura_request_duration_seconds` | Histogram | `model`, `stream`, `status` | End-to-end request latency distribution |
| `kura_time_to_first_token_seconds` | Histogram | `model` | Streaming Time To First Token (TTFT) |
| `kura_estimated_cost_usd_total` | Counter | `model`, `service_id` | Cumulative estimated USD cost |
| `kura_active_requests` | Gauge | *(none)* | Current in-flight active requests |
| `kura_gateway_auth_failures_total` | Counter | *(none)* | Total `X-Gateway-Secret` auth failures |
| `kura_cache_hits_total` | Counter | `type` | Cache hit count |
| `kura_cache_misses_total` | Counter | `type` | Cache miss count |
| `kura_cache_negative_rejections_total` | Counter | `service_id` | Fast `429` rejections via negative cache |
| `kura_cache_flush_total` | Counter | *(none)* | Cache batch flush count |
| `kura_cache_buffered_cost_usd` | Gauge | *(none)* | Pending buffered USD cost in cache |
| `go_*`, `process_*` | Various | *(none)* | Standard Go runtime and process metrics |
