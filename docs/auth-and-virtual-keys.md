# Authentication & Tenant Resolution Specification

**English** | [日本語](ja/auth-and-virtual-keys.md)

## 1. Overview

Kura delegates end-user authentication and API key lifecycle management to an upstream authentication gateway (such as Tollgate, Kong, Envoy, or a custom BFF/proxy).  
Kura verifies that incoming requests originate from a trusted gateway using a **Gateway Shared Secret** and focuses on multi-provider LLM routing, monthly USD budget guards, and token metering. Request-rate limiting (RPM) is separated as an upstream gateway concern.

---

## 2. Gateway Shared Secret Verification

To prevent header spoofing by untrusted workloads inside the same private network, Kura enforces shared-secret verification:

- **Header Name**: Defaults to `X-Gateway-Secret` (customizable via `GATEWAY_SECRET_HEADER`).
- **Comparison**: Uses `crypto/subtle.ConstantTimeCompare` to prevent timing attacks.
- **Startup Validation (Fail-Fast)**: Refuses to start if `GATEWAY_SHARED_SECRET` is unset or shorter than 32 characters.
- **Development Bypass**: Setting `INSECURE_NO_GATEWAY_AUTH=true` bypasses secret verification for local development only (logs a loud security warning at startup).
- **Zero-Downtime Rotation**: Setting `GATEWAY_SHARED_SECRET_PREVIOUS` allows Kura to accept both current and previous secrets during rotation windows.

---

## 3. Tenant Context Resolution

After gateway verification, Kura builds a `TenantContext` from request headers:

| Header | Required | Description | Example |
| :--- | :---: | :--- | :--- |
| `X-Service-ID` | **Yes** | Calling service identifier (falls back to `X-Consumer-Id`). Returns `400 Bad Request` (`missing_service_id`) if absent. | `payment-service` |
| `X-Tenant-ID` | **Yes** | Tenant / organization identifier (isolation & quota scope). Returns `400 Bad Request` (`missing_tenant_id`) if absent. | `tenant-corp-a` |
| `X-Key-ID` | Optional | Upstream API key UUID (audit logging & key-level tracking). | `550e8400-e29b-41d4-a716-446655440000` |
| `X-Key-Prefix` | Optional | API key prefix for log correlation. | `tlge-live-8f9c` |
| `X-User-ID` | Optional | End-user identifier for audit logging. | `user-12345` |

### 3.1 Proxy Enforcement Mode

| Variable | Type / Default | Description |
| :--- | :--- | :--- |
| `ENFORCE_TOLLGATE_AUTH` | `bool` (`false`) | When `true`, rejects requests missing `X-Key-ID` with `401 Unauthorized` (`missing_gateway_headers`). |

---

## 4. Admin Master Key Authentication

All `/v1/admin/*` endpoints require master key authentication:
- Header: `Authorization: Bearer <ADMIN_API_KEY>`
- Verified via `crypto/subtle.ConstantTimeCompare` against `ADMIN_API_KEY`. Returns `401 Unauthorized` on mismatch or when `ADMIN_API_KEY` is unset.

---

## 5. Transparent Metadata & Tag Collection

Clients may attach arbitrary metadata headers without prior registration; Kura automatically attaches them to structured usage logs:

| Header | Description | Example |
| :--- | :--- | :--- |
| `X-Environment` | Runtime environment identifier | `production`, `staging`, `dev` |
| `X-Feature` | Feature or use-case label | `rag-search`, `summarize`, `chatbot` |
| `X-Tags` | Comma-separated `key=value` pairs | `team=infra,experiment=v2,priority=high` |
| `X-Request-ID` | Request trace UUID (auto-generated if omitted) | `4a3b7c2d-98e1-4567-a890-123456789abc` |
| `traceparent` | W3C Distributed Trace Context header | Propagated transparently to upstream providers |

---

## 6. Two-Tier Budget & Quota Guard

Kura enforces monthly USD cost limits across two tiers:

1. **Service-Wide Parent Limit**:
   - Configured via `POST /v1/admin/limits` (without `tenant_id`).
   - When total monthly spend across all tenants under the service reaches `cost_limit`, subsequent requests are rejected with **`429 Too Many Requests`** (`quota_exceeded`).
2. **Tenant-Specific Child Limit**:
   - Configured via `POST /v1/admin/limits` (with `tenant_id`).
   - Even if the service-wide cap has remaining budget, a tenant exceeding its individual `cost_limit` is rejected with **`429 Too Many Requests`** (`quota_exceeded`).
3. **Precedence**:
   - When both limits are configured, **reaching either limit blocks the request**.
