package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"time"
)

type contextKey string

const requestIDKey contextKey = "request_id"

// RequestID returns the request ID stored in the context, or "".
func RequestID(ctx context.Context) string {
	if v, ok := ctx.Value(requestIDKey).(string); ok {
		return v
	}
	return ""
}

// statusRecorder captures the status code a handler writes.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

// middleware wraps one route with request ID, structured logging,
// metrics, panic recovery and a per-request timeout. route is the route
// pattern used as the Prometheus path label.
func (s *Server) middleware(route string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()

		requestID := r.Header.Get("X-Request-ID")
		if requestID == "" || len(requestID) > 128 {
			requestID = newRequestID()
		}
		ctx := context.WithValue(r.Context(), requestIDKey, requestID)
		ctx, cancel := context.WithTimeout(ctx, s.cfg.RequestTimeout)
		defer cancel()
		r = r.WithContext(ctx)
		w.Header().Set("X-Request-ID", requestID)

		rec := &statusRecorder{ResponseWriter: w}

		defer func() {
			if recovered := recover(); recovered != nil {
				s.logger.ErrorContext(ctx, "panic recovered",
					"request_id", requestID,
					"method", r.Method,
					"path", route,
					"panic", recovered,
				)
				if rec.status == 0 {
					writeError(rec, r, http.StatusInternalServerError, "internal_error", "internal server error")
				}
			}
			status := rec.status
			if status == 0 {
				status = http.StatusOK
			}
			duration := time.Since(start)
			s.metrics.ObserveHTTP(r.Method, route, status, duration)
			// Structured log line for Loki. Never log request bodies,
			// account secrets or headers here.
			s.logger.InfoContext(ctx, "http request",
				"request_id", requestID,
				"method", r.Method,
				"path", route,
				"status", status,
				"duration_ms", duration.Milliseconds(),
				"environment", s.cfg.Environment,
			)
		}()

		next(rec, r)
	}
}

func newRequestID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "unknown"
	}
	return hex.EncodeToString(b[:])
}
