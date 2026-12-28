// Package httpapi exposes the payment service over HTTP/JSON.
package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/muntaha747/fintech-payment-service/internal/config"
	"github.com/muntaha747/fintech-payment-service/internal/observability"
	"github.com/muntaha747/fintech-payment-service/internal/payment"
)

// Server holds the HTTP dependencies.
type Server struct {
	cfg     config.Config
	service *payment.Service
	metrics *observability.Metrics
	logger  *slog.Logger
}

// NewServer builds a Server.
func NewServer(cfg config.Config, service *payment.Service, metrics *observability.Metrics, logger *slog.Logger) *Server {
	return &Server{cfg: cfg, service: service, metrics: metrics, logger: logger}
}

// Handler returns the full route table (Go 1.22+ method routing).
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("POST /api/v1/payments", s.middleware("/api/v1/payments", s.createPayment))
	mux.HandleFunc("GET /api/v1/payments", s.middleware("/api/v1/payments", s.listPayments))
	mux.HandleFunc("GET /api/v1/payments/{id}", s.middleware("/api/v1/payments/{id}", s.getPayment))
	mux.HandleFunc("POST /api/v1/payments/{id}/refund", s.middleware("/api/v1/payments/{id}/refund", s.refundPayment))

	// Kubernetes probes: liveness = process is up; readiness = ready
	// for traffic. Keep them cheap and dependency-free here.
	mux.HandleFunc("GET /healthz", s.middleware("/healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	}))
	mux.HandleFunc("GET /readyz", s.middleware("/readyz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ready"})
	}))

	mux.Handle("GET /metrics", promhttp.HandlerFor(s.metrics.Registry, promhttp.HandlerOpts{}))

	if s.cfg.EnableDebugEndpoints {
		// Only for monitoring/troubleshooting practice. Keep this OFF
		// in real environments.
		mux.HandleFunc("GET /debug/error", s.middleware("/debug/error", func(w http.ResponseWriter, r *http.Request) {
			writeError(w, r, http.StatusInternalServerError, "debug_error", "simulated error for alert practice")
		}))
		mux.HandleFunc("GET /debug/slow", s.middleware("/debug/slow", func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(2 * time.Second):
				writeJSON(w, http.StatusOK, map[string]string{"status": "slow response done"})
			case <-r.Context().Done():
			}
		}))
	}

	return mux
}

func (s *Server) createPayment(w http.ResponseWriter, r *http.Request) {
	var req payment.CreateRequest
	if !decodeJSON(w, r, &req) {
		return
	}

	p, created, err := s.service.CreatePayment(r.Context(), r.Header.Get("Idempotency-Key"), req)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}

	status := http.StatusCreated
	if !created {
		// Idempotent retry: same payment, not a new charge.
		status = http.StatusOK
	} else {
		s.metrics.ObservePayment(p.Currency, string(p.Status), p.AmountMinor)
	}
	writeJSON(w, status, p)
}

func (s *Server) getPayment(w http.ResponseWriter, r *http.Request) {
	p, err := s.service.GetPayment(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

type listResponse struct {
	Payments []payment.Payment `json:"payments"`
	Total    int               `json:"total"`
	Limit    int               `json:"limit"`
	Offset   int               `json:"offset"`
}

func (s *Server) listPayments(w http.ResponseWriter, r *http.Request) {
	limit, offset := 20, 0
	var err error
	if v := r.URL.Query().Get("limit"); v != "" {
		if limit, err = strconv.Atoi(v); err != nil {
			writeError(w, r, http.StatusBadRequest, "validation_failed", "limit must be a number")
			return
		}
	}
	if v := r.URL.Query().Get("offset"); v != "" {
		if offset, err = strconv.Atoi(v); err != nil {
			writeError(w, r, http.StatusBadRequest, "validation_failed", "offset must be a number")
			return
		}
	}

	payments, total, err := s.service.ListPayments(r.Context(), limit, offset)
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, listResponse{Payments: payments, Total: total, Limit: limit, Offset: offset})
}

func (s *Server) refundPayment(w http.ResponseWriter, r *http.Request) {
	p, err := s.service.RefundPayment(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeServiceError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// writeServiceError maps domain errors to HTTP status codes.
func (s *Server) writeServiceError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, payment.ErrValidation):
		writeError(w, r, http.StatusBadRequest, "validation_failed", strings.TrimPrefix(err.Error(), "validation failed: "))
	case errors.Is(err, payment.ErrNotFound):
		writeError(w, r, http.StatusNotFound, "payment_not_found", "payment not found")
	case errors.Is(err, payment.ErrIdempotencyConflict):
		writeError(w, r, http.StatusConflict, "idempotency_conflict", "Idempotency-Key was already used with a different payload")
	case errors.Is(err, payment.ErrInvalidTransition):
		writeError(w, r, http.StatusConflict, "invalid_status_transition", "this payment cannot move to the requested status")
	default:
		s.logger.ErrorContext(r.Context(), "unhandled service error", "request_id", RequestID(r.Context()), "error", err)
		writeError(w, r, http.StatusInternalServerError, "internal_error", "internal server error")
	}
}

const maxBodyBytes = 1 << 20 // 1 MiB

// decodeJSON strictly decodes one JSON object: correct content type,
// size limit, unknown fields rejected, no trailing data.
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	contentType := r.Header.Get("Content-Type")
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType != "application/json" {
		writeError(w, r, http.StatusUnsupportedMediaType, "unsupported_media_type", "Content-Type must be application/json")
		return false
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid_json", "request body must be a valid JSON object with known fields only")
		return false
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeError(w, r, http.StatusBadRequest, "invalid_json", "request body must contain exactly one JSON object")
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type errorResponse struct {
	Error struct {
		Code      string `json:"code"`
		Message   string `json:"message"`
		RequestID string `json:"request_id"`
	} `json:"error"`
}

func writeError(w http.ResponseWriter, r *http.Request, status int, code, message string) {
	var resp errorResponse
	resp.Error.Code = code
	resp.Error.Message = message
	resp.Error.RequestID = RequestID(r.Context())
	writeJSON(w, status, resp)
}
