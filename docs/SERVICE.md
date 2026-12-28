# Payment Service — Go service guide

This repo now contains the Go Payment Service code. The CI pipeline design
(build, test, scan, push to ECR, hand over to the CD repo) is described in
the main `README.md`. This file explains the service itself.

## Architecture

```text
cmd/payment-service/     main(): config, wiring, graceful shutdown
internal/config/         env-var configuration with validation
internal/payment/        domain rules, service logic, repository interface
internal/httpapi/        HTTP handlers, middleware, JSON errors
internal/observability/  Prometheus metrics
```

The HTTP layer only translates JSON <-> domain calls. All payment rules
(validation, idempotency, status transitions) live in `internal/payment`
and are unit tested without HTTP.

## Run locally

The app listens on **port 8080** by default (change with `PORT`).

```bash
go run ./cmd/payment-service
# or
make run
# or build a binary first:
go build -o bin/payment-service ./cmd/payment-service
./bin/payment-service
```

For the container image: build the binary above (`CGO_ENABLED=0` gives a
static binary), expose port **8080**, and run `./payment-service` as a
non-root user. Kubernetes probes should use `GET /healthz` (liveness)
and `GET /readyz` (readiness).

## API

| Method | Path | Notes |
|---|---|---|
| POST | `/api/v1/payments` | Create payment. `Idempotency-Key` header required. 201 first time, 200 on safe retry, 409 if the key is reused with a different payload. |
| GET | `/api/v1/payments/{id}` | Get one payment. |
| GET | `/api/v1/payments?limit=20&offset=0` | List payments, newest first. |
| POST | `/api/v1/payments/{id}/refund` | Refund a COMPLETED payment. Second refund returns 409. |
| GET | `/healthz` | Liveness probe. |
| GET | `/readyz` | Readiness probe. |
| GET | `/metrics` | Prometheus metrics. |

Money is sent as `amount_minor` — integer minor units (cents). CAD 25.99
is `2599`. Never send money as a float.

### Create a payment

```bash
curl -i -X POST http://localhost:8080/api/v1/payments \
  -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: order-123-payment-1' \
  -d '{
    "sender_account_id": "acct_sender_1",
    "receiver_account_id": "acct_receiver_1",
    "amount_minor": 2599,
    "currency": "CAD",
    "description": "test payment"
  }'
```

Run the exact same command again: you get `200` and the **same payment
ID** — no double charge. Change the amount but keep the same key: `409`.

### Get, list, refund

```bash
curl http://localhost:8080/api/v1/payments/<payment-id>
curl 'http://localhost:8080/api/v1/payments?limit=10&offset=0'
curl -X POST http://localhost:8080/api/v1/payments/<payment-id>/refund
```

Errors always look like:

```json
{"error": {"code": "validation_failed", "message": "amount_minor must be greater than 0", "request_id": "..."}}
```

## Environment variables

| Variable | Default | Meaning |
|---|---|---|
| `PORT` | `8080` | HTTP listen port |
| `LOG_LEVEL` | `INFO` | DEBUG, INFO, WARN or ERROR |
| `ENVIRONMENT` | `local` | Label added to logs (functional, regression, ...) |
| `SHUTDOWN_TIMEOUT` | `15s` | Graceful shutdown drain time on SIGTERM |
| `REQUEST_TIMEOUT` | `10s` | Per-request context timeout |
| `ENABLE_DEBUG_ENDPOINTS` | `false` | Adds `/debug/error` and `/debug/slow` for monitoring practice. Keep OFF in real environments. |

## Metrics and logs (monitoring practice)

Prometheus metrics at `/metrics`:

- `http_requests_total{method,path,status}` — path is the route pattern, e.g. `/api/v1/payments/{id}`
- `http_request_duration_seconds` — latency histogram
- `payments_total{currency,status}`
- `payments_amount_minor_total{currency}`

Example PromQL:

```promql
# Request rate
rate(http_requests_total[5m])

# 5xx error ratio
sum(rate(http_requests_total{status=~"5.."}[5m])) / sum(rate(http_requests_total[5m]))

# p95 latency
histogram_quantile(0.95, sum(rate(http_request_duration_seconds_bucket[5m])) by (le))

# Payments per minute by currency
rate(payments_total[1m])
```

Logs are JSON on stdout (one line per request) with `request_id`,
`method`, `path`, `status`, `duration_ms`, `environment` — ready for
Loki. Example LogQL (adjust the label selector to your setup):

```logql
{namespace="payments"} | json | status >= 500
{namespace="payments"} | json | request_id = "<id-from-response-header>"
```

With `ENABLE_DEBUG_ENDPOINTS=true` you can practise alerts:
`GET /debug/error` returns 500, `GET /debug/slow` waits 2 seconds.

## How this fits CI/CD and EKS

1. CI (this repo): `go vet`, `go test ./... -race`, coverage, scans,
   image build, push to ECR with an immutable tag (commit SHA).
2. CD repo: update the image tag, Argo CD syncs to EKS.
3. Pod: container port 8080, liveness `/healthz`, readiness `/readyz`.
   On rollout or scale-down Kubernetes sends SIGTERM; the service drains
   in-flight requests for up to `SHUTDOWN_TIMEOUT` before exiting.
4. Prometheus scrapes `/metrics`; logs flow to Loki.

## Honest limitations and next steps

- **Storage is in-memory.** Data resets on pod restart and is not shared
  between replicas. This is for practice. Next step: implement the
  `payment.Repository` interface with Postgres (pgx) behind
  `DATABASE_URL`, with migrations and unique constraints on the
  idempotency key.
- **No authentication yet.** Next step: JWT/OIDC validation middleware.
- **No ledger integration yet.** Payments complete instantly here. Next
  step: PENDING -> call Ledger service -> COMPLETED/FAILED, with an
  outbox table so events (payment.completed) are published reliably.
- **No rate limiting.** Add at the ingress/API gateway or middleware.
