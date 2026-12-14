# Contributing to Kura

**English** | [日本語](CONTRIBUTING.ja.md)

Thank you for your interest in contributing to Kura!  
This guide covers development environment setup, coding standards, security principles, and the pull request workflow.

---

## Table of Contents

1. [Code of Conduct](#1-code-of-conduct)
2. [Ways to Contribute](#2-ways-to-contribute)
3. [Development Setup](#3-development-setup)
4. [Development Workflow](#4-development-workflow)
5. [Architecture & Coding Standards](#5-architecture--coding-standards)
6. [Security & API Design Principles](#6-security--api-design-principles)
7. [Testing & Verification](#7-testing--verification)
8. [Pull Request Checklist](#8-pull-request-checklist)
9. [CI / CD (GitHub Actions)](#9-ci--cd-github-actions)

---

## 1. Code of Conduct

The Kura community strives to be open, inclusive, and respectful to all participants.  
Please keep discussions and code reviews constructive and welcoming (see [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md)).

---

## 2. Ways to Contribute

- **Bug Reports**: Open a GitHub Issue with reproduction steps, environment details (Go version, OS, container runtime), expected behavior, and actual behavior.
- **Feature Proposals**: Share background context and concrete use cases via GitHub Issues or Discussions.
- **Code & Documentation**: Pull requests for bug fixes, performance improvements, documentation updates, and additional test coverage are always welcome.

---

## 3. Development Setup

### Prerequisites
- **Go**: `1.27+`
- **Docker** or **nerdctl** (with Compose support)
- **Git**

### Clone & Configure Upstream
```bash
git clone https://github.com/<your-username>/kura.git
cd kura
git remote add upstream https://github.com/kanmon-hq/kura.git
```

### Run Local Stack
```bash
# Start DynamoDB Local + built-in Mock LLM Server
docker compose --profile dynamodb up -d
# Or with nerdctl
nerdctl compose --profile dynamodb up -d

# Run Kura locally (dev mode)
INSECURE_NO_GATEWAY_AUTH=true go run ./cmd/server
```

---

## 4. Development Workflow

### Branching
Create a topic branch from `main` for each change:
```bash
git checkout -b feature/awesome-feature
# or
git checkout -b fix/issue-description
```

### Commit Messages
Follow [Conventional Commits](https://www.conventionalcommits.org/):
- `feat:` New feature
- `fix:` Bug fix
- `docs:` Documentation changes
- `test:` Adding or updating tests
- `refactor:` Code refactoring without behavior changes
- `perf:` Performance improvements
- `chore:` Build, CI, or tooling updates

---

## 5. Architecture & Coding Standards

Kura follows **Standard Go Project Layout** and **Clean Architecture**.

### Dependency Direction
Dependencies must always point **inward**:

```text
delivery (HTTP / Huma v2)  ─┐
                             ├──> usecase ──> domain (Entities, Interfaces)
infrastructure (DB / Proxy) ─┘
```

- **`internal/domain`**: Pure business entities and interfaces; zero external infrastructure dependencies (HTTP, AWS SDK, DB drivers).
- **`internal/usecase`**: Business logic, quota/budget guards, and routing orchestration depending strictly on domain interfaces.
- **`internal/delivery/http`**: Huma v2 OpenAPI routing, HTTP handlers, and middleware.
- **`internal/infrastructure`**: Concrete storage backends (SQLite, DynamoDB, Cosmos DB, Firestore, Valkey/Redis), reverse proxy, provider adapters, metrics, and scheduler.

### Go Coding Style
- Always pass `go fmt` and `go vet`.
- Keep package visibility tight; avoid unnecessary exports or global mutable state.
- Never silently swallow errors; wrap with context using `fmt.Errorf("...: %w", err)`.

---

## 6. Security & API Design Principles

All contributions must strictly adhere to the following principles:

1. **No Hardcoded Secrets (Fail-Fast)**:
   - Never hardcode fallback default values for API keys, gateway shared secrets, or admin master keys.
   - When required secret env vars are unset, explicitly disable authentication or fail fast at startup.
2. **Prevent Auth Context Conflicts (Fail-Fast)**:
   - Never silently overwrite conflicting client-supplied identity headers (`X-Tenant-ID`, `X-Service-ID`, etc.) against verified attributes.
   - Reject conflicts immediately with `403 Forbidden` (or `400 Bad Request`).
3. **Strict Data Residency Enforcement**:
   - When `X-Data-Residency: japan` is specified, route exclusively to Japan-region endpoints and never fall back to non-Japan regions.

---

## 7. Testing & Verification

Ensure all checks pass before opening a PR:

```bash
# Run all unit & contract tests without cache
go test -v -count=1 ./...

# Run with race detector
go test -race ./...

# Verify CGO-free static binary build
CGO_ENABLED=0 go build -o ./bin/server ./cmd/server
```

---

## 8. Pull Request Checklist

- [ ] Rebased onto the latest `main` branch
- [ ] All tests (`go test ./...`) and race detector (`go test -race ./...`) pass
- [ ] Formatted with `go fmt` and clean under `go vet`
- [ ] Unit/contract tests added for new features or bug fixes
- [ ] `README.md` / `README.ja.md` and `docs/` updated if behavior or configuration changed
- [ ] No secrets, API keys, or sensitive data included in commits

---

## 9. CI / CD (GitHub Actions)

- **Automated Tests (`.github/workflows/test.yml`)**:
  - Runs on pushes to `main` and all Pull Requests.
  - Executes `go mod verify`, `go vet`, and `go test -v -race`.
- **Container Release (`.github/workflows/release.yml`)**:
  - Triggered on SemVer tags (e.g. `v1.0.0`) or manual `workflow_dispatch`.
  - Publishes multi-arch (`linux/amd64`, `linux/arm64`) images to **GitHub Container Registry (`ghcr.io/<owner>/kura:<tag>`)**.

---

## License

All contributions to Kura are licensed under the [Mozilla Public License 2.0 (MPL-2.0)](LICENSE).
