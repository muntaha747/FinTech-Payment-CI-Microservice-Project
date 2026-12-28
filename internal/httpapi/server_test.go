package httpapi

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/muntaha747/fintech-payment-service/internal/config"
	"github.com/muntaha747/fintech-payment-service/internal/observability"
	"github.com/muntaha747/fintech-payment-service/internal/payment"
)

func testHandler(t *testing.T) http.Handler {
	t.Helper()
	cfg := config.Config{Port: 8080, Environment: "test", RequestTimeout: 5_000_000_000}
	svc := payment.NewService(payment.NewMemoryRepository())
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	return NewServer(cfg, svc, observability.NewMetrics(), logger).Handler()
}

const validBody = `{"sender_account_id":"acct_a","receiver_account_id":"acct_b","amount_minor":1500,"currency":"CAD","description":"coffee"}`

func doRequest(handler http.Handler, method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestCreatePaymentHTTP(t *testing.T) {
	handler := testHandler(t)

	rec := doRequest(handler, http.MethodPost, "/api/v1/payments", validBody, map[string]string{"Idempotency-Key": "http-key-1"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Request-ID") == "" {
		t.Fatal("X-Request-ID header must be echoed/generated")
	}

	var created payment.Payment
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if created.ID == "" || created.Status != payment.StatusCompleted {
		t.Fatalf("unexpected payment: %+v", created)
	}

	// Retry with same key + payload: 200, same payment.
	retry := doRequest(handler, http.MethodPost, "/api/v1/payments", validBody, map[string]string{"Idempotency-Key": "http-key-1"})
	if retry.Code != http.StatusOK {
		t.Fatalf("retry: expected 200, got %d", retry.Code)
	}

	// Same key, different amount: 409.
	changed := strings.Replace(validBody, "1500", "2000", 1)
	conflict := doRequest(handler, http.MethodPost, "/api/v1/payments", changed, map[string]string{"Idempotency-Key": "http-key-1"})
	if conflict.Code != http.StatusConflict {
		t.Fatalf("conflict: expected 409, got %d: %s", conflict.Code, conflict.Body.String())
	}

	// Get it back.
	got := doRequest(handler, http.MethodGet, "/api/v1/payments/"+created.ID, "", nil)
	if got.Code != http.StatusOK {
		t.Fatalf("get: expected 200, got %d", got.Code)
	}

	// Refund, then refund again -> 409.
	refund := doRequest(handler, http.MethodPost, "/api/v1/payments/"+created.ID+"/refund", "", nil)
	if refund.Code != http.StatusOK {
		t.Fatalf("refund: expected 200, got %d: %s", refund.Code, refund.Body.String())
	}
	again := doRequest(handler, http.MethodPost, "/api/v1/payments/"+created.ID+"/refund", "", nil)
	if again.Code != http.StatusConflict {
		t.Fatalf("double refund: expected 409, got %d", again.Code)
	}
}

func TestCreatePaymentHTTPErrors(t *testing.T) {
	handler := testHandler(t)

	cases := []struct {
		name    string
		body    string
		headers map[string]string
		want    int
	}{
		{"missing idempotency key", validBody, nil, http.StatusBadRequest},
		{"zero amount", `{"sender_account_id":"a","receiver_account_id":"b","amount_minor":0,"currency":"CAD"}`, map[string]string{"Idempotency-Key": "k"}, http.StatusBadRequest},
		{"unknown field", `{"sender_account_id":"a","receiver_account_id":"b","amount_minor":100,"currency":"CAD","surprise":true}`, map[string]string{"Idempotency-Key": "k"}, http.StatusBadRequest},
		{"not json", `{nope`, map[string]string{"Idempotency-Key": "k"}, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := doRequest(handler, http.MethodPost, "/api/v1/payments", tc.body, tc.headers)
			if rec.Code != tc.want {
				t.Fatalf("expected %d, got %d: %s", tc.want, rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), `"request_id"`) {
				t.Fatalf("error response must include request_id: %s", rec.Body.String())
			}
		})
	}

	// Wrong content type -> 415.
	req := httptest.NewRequest(http.MethodPost, "/api/v1/payments", strings.NewReader(validBody))
	req.Header.Set("Content-Type", "text/plain")
	req.Header.Set("Idempotency-Key", "k")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415, got %d", rec.Code)
	}

	// Unknown payment -> 404.
	notFound := doRequest(handler, http.MethodGet, "/api/v1/payments/unknown-id", "", nil)
	if notFound.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", notFound.Code)
	}
}

func TestHealthAndMetrics(t *testing.T) {
	handler := testHandler(t)

	for _, path := range []string{"/healthz", "/readyz"} {
		rec := doRequest(handler, http.MethodGet, path, "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d", path, rec.Code)
		}
	}

	// Create one payment so payment metrics exist, then scrape /metrics.
	doRequest(handler, http.MethodPost, "/api/v1/payments", validBody, map[string]string{"Idempotency-Key": "metrics-key"})
	rec := doRequest(handler, http.MethodGet, "/metrics", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("/metrics: expected 200, got %d", rec.Code)
	}
	body := rec.Body.String()
	for _, name := range []string{"http_requests_total", "http_request_duration_seconds", "payments_total", "payments_amount_minor_total"} {
		if !strings.Contains(body, name) {
			t.Fatalf("/metrics missing %s", name)
		}
	}
	// Route pattern label, not raw IDs.
	if !strings.Contains(body, `path="/api/v1/payments"`) {
		t.Fatal("metrics should use route pattern labels")
	}
}

func TestListPaymentsHTTP(t *testing.T) {
	handler := testHandler(t)
	doRequest(handler, http.MethodPost, "/api/v1/payments", validBody, map[string]string{"Idempotency-Key": "list-1"})

	rec := doRequest(handler, http.MethodGet, "/api/v1/payments?limit=10&offset=0", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp listResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if resp.Total != 1 || len(resp.Payments) != 1 {
		t.Fatalf("unexpected list response: %+v", resp)
	}
}
