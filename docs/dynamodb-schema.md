# DynamoDB Schema & Persistence Specification

**English** | [日本語](ja/dynamodb-schema.md)

## 1. Overview

Kura uses Amazon DynamoDB **Single-Table Design** to maintain low latency and high throughput under high concurrency without table joins or full-table `Scan` operations. Quota checks and usage aggregations execute as O(1) `GetItem` / `UpdateItem` operations or targeted `Query` calls.

---

## 2. Table & Index Definition

- **Table Name**: `KuraUsage` (configurable via `DYNAMODB_TABLE_NAME`)
- **Partition Key (PK)**: `pk` (`String`, HASH)
- **Sort Key (SK)**: `sk` (`String`, RANGE)
- **Billing Mode**: On-Demand (`PAY_PER_REQUEST`)
- **Global Secondary Index (GSI)**:
  - **Index Name**: `GSI_ServiceUsage`
  - **GSI PK**: `service_id` (`String`, HASH)
  - **GSI SK**: `month` (`String`, RANGE, format `YYYY-MM`)
  - **Projection**: `ALL`
  - **Purpose**: Fetches all tenant usage records for a given service and month without full-table scans.

---

## 3. Entity Design & Key Patterns

| Entity | `pk` | `sk` | Key Attributes | Description |
| :--- | :--- | :--- | :--- | :--- |
| **Service Config** | `SERVICE#<service_id>` | `METADATA` | `service_id`, `billing_type`, `cost_limit`, `updated_at` | Service-wide budget cap & billing plan (Single Source of Truth) |
| **Tenant Config** | `SVC#<service_id>#TENANT#<tenant_id>` | `METADATA` | `service_id`, `tenant_id`, `billing_type`, `cost_limit`, `updated_at` | Tenant-specific budget cap & billing plan (inherits service config if unset) |
| **Monthly Usage** | `SVC#<service_id>#TENANT#<tenant_id>` | `MONTH#<YYYY-MM>` | `service_id`, `tenant_id`, `month`, `total_tokens`, `total_cost_usd`, `models`, `updated_at`, `ttl` | Monthly cumulative tokens, USD cost, and per-model breakdown |
| **Notifications** | `NOTIFICATIONS` | `NOTIFICATION#<timestamp>#<id>` | `id`, `type`, `title`, `message`, `is_alert`, `created_at` | Monthly settlement reports and budget alert history |

---

## 4. Atomic Counter Increments

Upon request completion (or final SSE chunk), Kura updates DynamoDB atomically using `UpdateItem`, preventing race conditions across horizontally scaled ECS/Kubernetes tasks:

```text
SET updated_at = :now,
    billing_type = if_not_exists(billing_type, :default_billing)
ADD total_tokens :tokens,
    total_cost_usd :cost
```

### Automatic In-Memory Fallback

If DynamoDB experiences network errors or throttling, Kura automatically falls back to its internal in-memory store to keep proxying traffic without downtime.

---

## 5. Monthly Cutoff Boundary (JST / UTC+9)

- **Cutoff**: End of each calendar month at `23:59:59.999999999 JST (UTC+9)`.
- **Timezone Independence**: Kura always computes `YYYY-MM` in JST regardless of host OS or container timezone (e.g., UTC).
- At `00:00:00 JST` on the 1st of the next month, requests automatically write to the new `MONTH#<YYYY-MM>` item and reset monthly budget counters.
