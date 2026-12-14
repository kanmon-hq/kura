# Kura System Specification (SPECIFICATION)

**English** | [日本語](ja/SPECIFICATION.md)

This document serves as the specification index for Kura.  
Detailed technical specifications are organized by responsibility in the documents below.  
For full request/response schemas for every endpoint, refer to the auto-generated **[Scalar API Documentation](http://localhost:8080/docs)**.

---

## Detailed Specification Documents

1. **[Architecture & System Design](architecture.md)**
   - Overall architecture diagram
   - Layered design (Standard Go Project Layout / Clean Architecture)
   - Split storage architecture (`CostStore` / `UsageStore`) & caching layer
   - Virtual model alias resolution (`fast`, `smart`, `flash`)
   - Japan data residency specification (`X-Data-Residency: japan`)
   - Transparent passthrough of unknown parameters (`thinking`, etc.)

2. **[Authentication & Tenant Resolution](auth-and-virtual-keys.md)**
   - Gateway shared secret trust verification (`X-Gateway-Secret`)
   - Header trust model (`X-Service-ID`, `X-Tenant-ID`)
   - Admin master key authentication (`ADMIN_API_KEY`)
   - Transparent metadata & tag collection (`X-Environment`, `X-Feature`, `X-Tags`)
   - Budget & quota guard specification

3. **[Billing Model & Quota Control](billing-and-quota.md)**
   - Billing plan types (`pay_as_you_go` / `capped`)
   - External JSON pricing table (`pricing.json`) and cost calculation formula
   - Unknown model policy (`warn` / `reject`)
   - Response header specification (`X-Billing-Type`, `X-Quota-*`, `X-Monthly-Usage-*`)

4. **[DynamoDB Schema & Persistence](dynamodb-schema.md)**
   - Single-Table Design principles
   - Table definition & Global Secondary Index (`GSI_ServiceUsage`)
   - Entity design & record key patterns
   - Atomic counter increments (`UpdateItem`)
   - JST-based monthly cutoff boundary specification

5. **[Scheduler & Observability](scheduler-and-observability.md)**
   - Built-in batch scheduler (`CronScheduler`)
   - Distributed locking (DynamoDB / Cosmos DB / Firestore / SQLite)
   - Monthly report batch, quota alert job, and balance reconciliation job
   - Async structured logger (`UsageLogEvent`) & distributed trace propagation
   - Prometheus metrics definitions

6. **[API Reference Overview](api-reference.md)**
   - Scalar API Documentation UI (`/docs`)
   - OpenAPI 3.1 Specification (`/openapi`)
   - Endpoint summary by category
