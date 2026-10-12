# Versioning & Compatibility Policy (Requirement C-7)

**English** | [日本語](ja/versioning_and_compatibility.md)

This document establishes versioning standards, backward compatibility guarantees, and version-pinning practices for Kura (LLM Proxy & Routing Gateway) and integrating backend applications.

---

## 1. Semantic Versioning (SemVer 2.0.0)

Kura follows [Semantic Versioning 2.0.0](https://semver.org/):

$$\text{MAJOR}.\text{MINOR}.\text{PATCH}$$

- **MAJOR**: Breaking changes that alter public API schemas, gateway context headers, or authentication models.
- **MINOR**: Backward-compatible new features, added LLM providers, new endpoints (`/v1/messages`, `/v1/embeddings`), or non-breaking routing capabilities.
- **PATCH**: Backward-compatible bug fixes, security patches, pricing engine rate updates, and internal performance optimizations.

---

## 2. Compatibility Guarantees

### Forward & Backward Compatibility
- **Header Contracts**: Headers consumed and injected by Kura (`X-Gateway-Secret`, `X-Tenant-ID`, `X-Service-ID`, `X-Request-ID`, `X-Billing-Type`, `X-Data-Residency`) maintain stable naming and semantic behavior across all minor releases.
- **Header Conflict & Security Policy**: When conflicting tenant or security context headers are supplied, Kura rejects the request immediately with `403 Forbidden` (`tenant_mismatch`) to prevent identity spoofing (Fail-Fast).
- **Secret Rotation Grace Period**: Kura simultaneously accepts both `GATEWAY_SHARED_SECRET` (CURRENT) and `GATEWAY_SHARED_SECRET_PREVIOUS` (PREVIOUS) with constant-time comparison to enable zero-downtime secret rotation.
- **Passthrough Transparency (FR-06)**: Unknown vendor-specific query parameters or body payloads are forwarded transparently to upstream models without stripping or alteration.

### Breaking Change Protocol
Any breaking change requires:
1. Incrementing the **MAJOR** version number.
2. Publishing migration instructions in `CHANGELOG.md` and release notes.
3. Advance deprecation notice for at least one minor release cycle.

---

## 3. Product Integration & Version Pinning

Production workloads on AWS ECS Fargate or Kubernetes must **strictly pin** Kura container image tags:

```yaml
# Recommended: Exact semantic version pinning
image: ghcr.io/kanmon-hq/kura:v1.2.0

# Disallowed in Production: Unpredictable upstream breaking changes
image: ghcr.io/kanmon-hq/kura:latest
```

---

## 4. Upstream Provider Decoupling & Graceful Fallback

- **Vendor Protocol Adaptation**: Applications interact with standard OpenAI or Anthropic Messages endpoints; provider differences (Azure OpenAI, AWS Bedrock, Google Cloud Vertex/Gemini) are encapsulated by Kura adapters.
- **Resiliency**: Built-in circuit breakers, Tokyo/Japan data residency enforcement (`X-Data-Residency: japan`), and automatic failover protect client services from upstream regional degradation.
