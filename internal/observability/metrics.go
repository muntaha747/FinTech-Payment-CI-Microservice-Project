// Package observability holds Prometheus metrics for the service.
package observability

import (
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// Metrics owns a private Prometheus registry so tests and multiple
// servers in one process never clash on duplicate registration.
type Metrics struct {
	Registry *prometheus.Registry

	httpRequests  *prometheus.CounterVec
	httpDuration  *prometheus.HistogramVec
	paymentsTotal *prometheus.CounterVec
	paymentAmount *prometheus.CounterVec
}

// NewMetrics creates and registers all service metrics.
func NewMetrics() *Metrics {
	m := &Metrics{
		Registry: prometheus.NewRegistry(),
		httpRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "http_requests_total",
			Help: "Total HTTP requests by method, route pattern and status code.",
		}, []string{"method", "path", "status"}),
		httpDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "http_request_duration_seconds",
			Help:    "HTTP request latency in seconds by method and route pattern.",
			Buckets: prometheus.DefBuckets,
		}, []string{"method", "path"}),
		paymentsTotal: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "payments_total",
			Help: "Total payments by currency and resulting status.",
		}, []string{"currency", "status"}),
		paymentAmount: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "payments_amount_minor_total",
			Help: "Total payment amount in minor units (cents) by currency.",
		}, []string{"currency"}),
	}
	m.Registry.MustRegister(m.httpRequests, m.httpDuration, m.paymentsTotal, m.paymentAmount)
	return m
}

// ObserveHTTP records one finished HTTP request. path must be the route
// pattern (for example /api/v1/payments/{id}), never a raw ID — raw IDs
// as label values explode Prometheus cardinality.
func (m *Metrics) ObserveHTTP(method, path string, status int, duration time.Duration) {
	m.httpRequests.WithLabelValues(method, path, strconv.Itoa(status)).Inc()
	m.httpDuration.WithLabelValues(method, path).Observe(duration.Seconds())
}

// ObservePayment records a newly created payment.
func (m *Metrics) ObservePayment(currency, status string, amountMinor int64) {
	m.paymentsTotal.WithLabelValues(currency, status).Inc()
	m.paymentAmount.WithLabelValues(currency).Add(float64(amountMinor))
}
