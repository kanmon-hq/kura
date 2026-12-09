# Kura Contract Testing & CI Automation Guide

**English** | [日本語](ja/contract_testing_and_ci.md)

This document outlines the contract testing strategy and continuous integration (CI) automation pipeline designed to verify multi-tenant isolation, proxy security boundaries, and zero-downtime operations (Requirement **C-5**).

---

## 1. Objectives & Verification Scope

As an LLM gateway and multi-tenant proxy, Kura must strictly adhere to the following behavioral contracts with backend services, upstream model providers, and API gateways:

| Scenario | Scope | Requirement | Expected Behavior |
|:---|:---|:---:|:---|
| **1. Shared Secret Validation** | Inbound proxy requests | C-5 | Rejects requests with missing or invalid gateway secrets with `401 Unauthorized` (`invalid_secret`). |
| **2. Zero-Downtime Secret Rotation** | Secret rotation transition window | C-5 | Simultaneously accepts both `CURRENT` and `PREVIOUS` secrets (`200 OK`) using constant-time comparison. |
| **3. Header Trust & Context Propagation** | Distributed tracing & tenant context | C-3, C-5 | Preserves `X-Request-ID` across hops; injects `X-Billing-Type` and `X-Quota-Remaining-Tokens` into response headers. |
| **4. Multi-Tenant Isolation & Quota Guard** | Monthly token & budget enforcement | K-7, C-5 | Enforces atomic quota limits per tenant (`429 Too Many Requests` on exhaustion) while guaranteeing isolated traffic for other tenants. Restricts models via `X-Allowed-Models` (`403 Forbidden`). |
| **5. Physical Data Cleanup on Cancellation** | Tenant & service offboarding | C-4, K-9, C-5 | `DELETE /v1/admin/services/{service_id}/tenants/{tenant_id}` and `DELETE /v1/admin/services/{service_id}` physically purge all usage records without data residue. |

---

## 2. Two-Tier Contract Testing Architecture

To balance sub-second developer feedback with black-box live container validation, Kura implements contract testing across two complementary tiers:

```
[ Tier 1: In-Memory Contract Test (tests/contract_test.go) ]
  ├── Runtime: Pure Go test (MemoryStore + httptest.Server + mock upstream)
  ├── Characteristics: Sub-second execution, -race detection enabled
  └── Target: PR verification & local pre-commit checks

[ Tier 2: Real Container E2E Contract Test (tests/e2e_contract_test.go) ]
  ├── Runtime: Docker Compose (kura + mock-llm + dynamodb/sqlite)
  ├── Characteristics: Black-box HTTP validation across real networking
  └── Target: GitHub Actions CI & pre-deployment verification
```

### Tier 1: In-Memory Contract Tests (`tests/contract_test.go`)
Runs completely in-process using an in-memory repository store and Go's `httptest.Server`. Tests full authentication middleware, proxy handlers, pricing calculations, and isolation logic without requiring container dependencies.

```bash
# Execute in-memory contract tests
go test -v -run TestContract_SecurityAndMultiTenant ./tests
```

### Tier 2: Live Container E2E Contract Tests (`tests/e2e_contract_test.go`)
Tests live running containers over HTTP via exposed ports. Executed only when the `E2E_BASE_URL` environment variable is specified.

```bash
# 1. Start Docker Compose environment
docker compose up -d --build kura mock-llm

# 2. Run E2E contract verification
E2E_BASE_URL="http://localhost:8080" E2E_ADMIN_KEY="admin-secret-key-for-local-dev" go test -v -run TestE2E_ContractVerification ./tests

# 3. Teardown
docker compose down -v
```

---

## 3. GitHub Actions CI Pipeline

The CI workflow ([`.github/workflows/test.yml`](file:///d:/Sources/kura/.github/workflows/test.yml)) automatically runs on every push and pull request to `main`:

1. **`test`**: Static analysis (`go vet`), unit tests, and Tier 1 in-memory contract tests with race detection (`-race`) and coverage reporting.
2. **`e2e-compose-contract`**: Spins up Docker Compose containers, waits for `/readyz` healthcheck pass, and executes Tier 2 E2E contract tests.
3. **`docker-build-check`**: Validates multi-architecture container builds for `linux/amd64` and `linux/arm64` (ECS Fargate support, Requirement C-1).
4. **`check-docs-sync`**: Validates documentation pair synchronization between English (`docs/*.md`) and Japanese (`docs/ja/*.md`).
