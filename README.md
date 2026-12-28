# golang

# 💳 FinTech Payment Service — CI

### Enterprise-grade Go payment microservice with idempotent processing, MySQL persistence and a fully automated, security-gated CI pipeline.

![Go](https://img.shields.io/badge/Go-1.23-00ADD8?style=for-the-badge&logo=go) ![MySQL](https://img.shields.io/badge/MySQL-RDS-4479A1?style=for-the-badge&logo=mysql) ![CI](https://img.shields.io/badge/CI-GitHub%20Actions-2088FF?style=for-the-badge&logo=githubactions) ![ECR](https://img.shields.io/badge/ECR-fintech-paymentservice-FF9900?style=for-the-badge&logo=amazonaws)


---

## 📖 Overview

The Payment Service is the money-movement heart of the FinTech Enterprise Platform. Written in Go for speed and reliability, it processes payments with strict validation, a lifecycle state machine, and idempotency guarantees so a retried request can never double-charge a customer. Payments persist in MySQL (`paymentdb`) on Amazon RDS when `DB_HOST` is set, with an in-memory repository for local development.

## 🏗️ Architecture

![Architecture](docs/diagrams/payment-service-architecture.svg)

## 🔄 How It Works

1. Client sends a payment with an `Idempotency-Key` header — retries are always safe.
2. The service validates accounts, amount (integer minor units, never floats) and currency.
3. The payment is stored in MySQL with a unique idempotency key and payload fingerprint.
4. Same key + same payload returns the original payment; same key + different payload is rejected as a conflict.
5. Refunds follow the state machine: only `COMPLETED` payments can move to `REFUNDED`.
6. Health, readiness and Prometheus metrics are exposed for Kubernetes and Grafana.

## 🧰 Tech Stack

| Component | Technology |
|---|---|
| Language | Go 1.23 |
| Database | MySQL on RDS (`paymentdb`) |
| Driver | go-sql-driver/mysql |
| Metrics | Prometheus client |
| CI | GitHub Actions reusable workflows |
| Registry | Amazon ECR `fintech-paymentservice` |

## 📁 Repository Structure

```text
cmd/payment-service/   entrypoint
internal/config/       env configuration
internal/payment/      domain, service, memory + MySQL repositories
internal/httpapi/      HTTP API + middleware
internal/observability/ Prometheus metrics
.github/workflows/     payment-ci.yaml caller workflow
```

## ⚙️ Environments & Configuration

| Item | Value | Notes |
|---|---|---|
| `PORT` | 8080 | HTTP listen port |
| `DB_HOST` | mysql-svc | MySQL host; empty = in-memory |
| `DB_NAME` | paymentdb | Database name |
| `DB_USERNAME / DB_PASSWORD` | Vault secret | Injected from Vault via Kubernetes Secret |
| `ENVIRONMENT` | functional | Deployment environment |

## 🚀 CI/CD & GitOps Flow

![Flow](docs/diagrams/payment-ci-cd-pipeline.svg)

Push to `feature` or merge a PR to `main` and the caller workflow runs three jobs: **build** (reusable `go-build`: Gitleaks, `go test` with coverage, govulncheck, Trivy filesystem scan, SonarCloud), **image-build** (Docker build, Trivy image scan, push to ECR with an `fb-`/`rel-` tag), and **deploy** (triggers `deploy.yml` in the Payment CD repo with the new tag). Open PRs run build only — images are built only from merged, reviewed code.

## 🔐 Security

Gitleaks secret scanning, govulncheck dependency analysis, Trivy filesystem + image scanning, SonarCloud quality gate, OIDC-based AWS authentication (no static keys), and branch protection requiring the `build / build` check.

## 📊 Observability

`/healthz` liveness, `/readyz` readiness, `/metrics` Prometheus endpoint, structured JSON logs with request IDs.

## 🏁 Getting Started

```bash
go run ./cmd/payment-service
# with MySQL:
DB_HOST=mysql-svc DB_NAME=paymentdb DB_USERNAME=payment DB_PASSWORD=... go run ./cmd/payment-service
```

## 🏆 Project Highlights

- ⭐ Idempotent payment processing — safe retries by design
- ⭐ Money stored as integer minor units, never floating point
- ⭐ Clean architecture: domain, service, repository, HTTP layers
- ⭐ Same pipeline standard as every FinTech microservice

* [Set up project integrations](https://gitlab.com/wezvaprojects/buildpipeline/backend/golang/-/settings/integrations)

<div align="center">

**Part of the FinTech Enterprise Platform** — microservices, GitOps delivery, and a full Kubernetes platform, built end to end.

</div>
