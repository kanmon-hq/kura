# API Reference & Documentation Specification

**English** | [日本語](ja/api-reference.md)

## 1. Interactive Documentation

To avoid schema drift, Kura uses **Huma v2** to auto-generate its OpenAPI 3.1 specification and interactive Scalar API documentation directly from Go structs at runtime.

| Document | Default URL | Description |
| :--- | :--- | :--- |
| **Scalar API Docs UI** | `http://localhost:8080/docs` | Interactive browser-based API reference and tester |
| **OpenAPI 3.1 Spec (JSON)** | `http://localhost:8080/openapi` | Machine-readable schema for SDK generation and validation |

> **Note**:
> - **Scalar Docs UI**: Customize or disable via `DOCS_PATH` (default: `/docs`). Setting `DOCS_PATH=""`, `off`, `none`, or `false` disables it.
> - **OpenAPI 3.1 Spec**: Customize or disable via `OPENAPI_PATH` (default: `/openapi`).

---

## 2. Endpoints Summary

### 2.1 System & Health Probes

| Path | Method | Auth | Description |
| :--- | :---: | :---: | :--- |
| `/healthz` | `GET` | None | Combined health check |
| `/livez` | `GET` | None | **Liveness probe**: Fast `200 OK` process check with zero external dependencies |
| `/readyz` | `GET` | None | **Readiness probe**: Checks store connectivity and returns `503` during graceful shutdown |
| `/metrics` | `GET` | None | **Prometheus metrics**: Requests, latency, TTFT, tokens, estimated USD cost, cache stats, auth failures |

### 2.2 Inference & Proxy APIs (OpenAI / Anthropic Compatible)

Requires gateway trust (`X-Gateway-Secret`, unless `INSECURE_NO_GATEWAY_AUTH=true`) and tenant identification headers (`X-Service-ID`, `X-Tenant-ID`).

| Path | Method | Auth | Description |
| :--- | :---: | :---: | :--- |
| `/v1/chat/completions` | `POST` | Gateway Secret + Tenant Headers | OpenAI-compatible chat completions (non-streaming & SSE streaming) |
| `/v1/messages` | `POST` | Gateway Secret + Tenant Headers | Anthropic Messages API passthrough to Amazon Bedrock (non-streaming & SSE streaming) |
| `/v1/embeddings` | `POST` | Gateway Secret + Tenant Headers | OpenAI-compatible text embeddings |
| `/v1/realtime` | `GET` | Gateway Secret + Tenant Headers | Azure OpenAI Realtime API WebSocket passthrough |

### 2.3 Service & Tenant Self-Service APIs

Allows calling services to query usage, list tenants, and delete tenant data scoped strictly to `X-Service-ID`. Scope violations or header/path mismatches are rejected immediately with **`403 Forbidden`**.

| Path | Method | Auth | Description |
| :--- | :---: | :---: | :--- |
| `/v1/usage` | `GET` | Gateway Secret + Service & Tenant Headers | Real-time monthly usage, remaining budget, and per-model breakdown |
| `/v1/service/usage` | `GET` | Gateway Secret + `X-Service-ID` | Monthly usage report for caller's service (`?month=YYYY-MM`; rejects `X-Tenant-ID` with `403`) |
| `/v1/service/tenants` | `GET` | Gateway Secret + `X-Service-ID` | List tenants registered under caller's service (rejects `X-Tenant-ID` with `403`) |
| `/v1/service/tenants/{tenant_id}` | `DELETE` | Gateway Secret + `X-Service-ID` | Idempotent physical deletion of tenant data (if `X-Tenant-ID` is set, must match `{tenant_id}` or `403`) |

**Example `/v1/usage` Response (`200 OK`):**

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

### 2.4 Admin APIs

Requires constant-time authentication with `Authorization: Bearer <ADMIN_API_KEY>`.

| Path | Method | Description |
| :--- | :---: | :--- |
| `/v1/admin/services` | `GET` | List all registered services and parent limit summaries |
| `/v1/admin/services/{service_id}/tenants` | `GET` | List all tenants under a service and their individual limit summaries |
| `/v1/admin/limits` | `POST` | Upsert service-wide or tenant-specific monthly USD `cost_limit` and `billing_type` |
| `/v1/admin/usage` | `GET` | Monthly service usage report with model & tenant breakdowns (`?service_id=...&month=YYYY-MM`) |
| `/v1/admin/services/{service_id}/tenants/{tenant_id}` | `DELETE` | Idempotent physical deletion of all tenant data |
| `/v1/admin/services/{service_id}` | `DELETE` | Idempotent physical deletion of a service and all child tenant data |
| `/v1/admin/jobs/run` | `POST` | Manually trigger a batch job (`monthly_report`, `quota_alerts`, or `reconcile`) |
| `/v1/admin/jobs/reconcile` | `POST` | Immediately rebuild `CostStore` counters from `UsageStore` |
| `/v1/admin/notifications` | `GET` | List in-app notifications and budget alerts (`?limit=20`) |

**Example `/v1/admin/limits` Request:**

```json
{
  "service_id": "payment-service",
  "tenant_id": "tenant-corp-a",
  "cost_limit": 50.0,
  "billing_type": "capped"
}
```

> Omit `tenant_id` to configure the service-wide parent limit; include `tenant_id` to configure an individual tenant limit.
