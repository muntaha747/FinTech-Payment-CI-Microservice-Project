package payment

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"strings"
	"time"
)

// PaymentEvent is published to Kafka after a payment is created or
// refunded. Ledger consumes these from the payment-events topic.
type PaymentEvent struct {
	EventType       string    `json:"event_type"` // payment.created | payment.refunded
	PaymentID       string    `json:"payment_id"`
	Status          Status    `json:"status"`
	SenderAccountID string    `json:"sender_account_id"`
	ReceiverAccount string    `json:"receiver_account_id"`
	AmountMinor     int64     `json:"amount_minor"`
	Currency        string    `json:"currency"`
	OccurredAt      time.Time `json:"occurred_at"`
}

// EventPublisher sends payment events to Kafka. Nil = publishing off.
type EventPublisher interface {
	PublishPaymentEvent(ctx context.Context, event PaymentEvent) error
}

// PaymentCache is the Valkey cache-aside store. Nil = cache off.
// Get returns found=false on a cache miss (not an error).
type PaymentCache interface {
	Get(ctx context.Context, id string) (payment Payment, found bool, err error)
	Set(ctx context.Context, payment Payment) error
	Delete(ctx context.Context, id string) error
}

// Service implements the payment use-cases on top of a Repository.
type Service struct {
	repo      Repository
	publisher EventPublisher // optional, nil disables Kafka
	cache     PaymentCache   // optional, nil disables Valkey
	logger    *slog.Logger
	now       func() time.Time
}

// ServiceOption configures optional Service dependencies.
type ServiceOption func(*Service)

// WithEventPublisher enables Kafka event publishing.
func WithEventPublisher(p EventPublisher) ServiceOption {
	return func(s *Service) { s.publisher = p }
}

// WithCache enables the Valkey cache-aside layer.
func WithCache(c PaymentCache) ServiceOption {
	return func(s *Service) { s.cache = c }
}

// WithLogger sets the logger used for publish/cache failures.
func WithLogger(l *slog.Logger) ServiceOption {
	return func(s *Service) {
		if l != nil {
			s.logger = l
		}
	}
}

// NewService wires a Service to its repository. Kafka and Valkey are
// opt-in via options, so existing callers/tests keep working unchanged.
func NewService(repo Repository, opts ...ServiceOption) *Service {
	s := &Service{repo: repo, logger: slog.Default(), now: func() time.Time { return time.Now().UTC() }}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// publish sends one event if Kafka is enabled. A publish failure is
// logged, never returned: the payment is already stored, so failing the
// request would tell the client it failed when it actually succeeded
// (and a retry is idempotent anyway). Production would use an outbox
// table to guarantee delivery; this lab logs and moves on.
func (s *Service) publish(ctx context.Context, eventType string, p Payment) {
	if s.publisher == nil {
		return
	}
	event := PaymentEvent{
		EventType:       eventType,
		PaymentID:       p.ID,
		Status:          p.Status,
		SenderAccountID: p.SenderAccountID,
		ReceiverAccount: p.ReceiverAccount,
		AmountMinor:     p.AmountMinor,
		Currency:        p.Currency,
		OccurredAt:      s.now(),
	}
	publishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.publisher.PublishPaymentEvent(publishCtx, event); err != nil {
		s.logger.Error("publish payment event failed",
			"event_type", eventType, "payment_id", p.ID, "error", err)
	}
}

// cacheSet / cacheDelete are best-effort: cache trouble must never fail
// a payment request, the database is the source of truth.
func (s *Service) cacheSet(ctx context.Context, p Payment) {
	if s.cache == nil {
		return
	}
	cacheCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if err := s.cache.Set(cacheCtx, p); err != nil {
		s.logger.Warn("cache set failed", "payment_id", p.ID, "error", err)
	}
}

func (s *Service) cacheDelete(ctx context.Context, id string) {
	if s.cache == nil {
		return
	}
	cacheCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if err := s.cache.Delete(cacheCtx, id); err != nil {
		s.logger.Warn("cache delete failed", "payment_id", id, "error", err)
	}
}

// CreatePayment validates and stores a new payment.
//
// idempotencyKey is required: payment APIs must be safe to retry, because
// networks fail after the server has processed a request. Retrying with
// the same key and payload returns the original payment instead of
// charging twice.
//
// This practice service marks payments COMPLETED immediately. A real
// service would start PENDING, call the ledger/bank, then move to
// COMPLETED or FAILED.
func (s *Service) CreatePayment(ctx context.Context, idempotencyKey string, req CreateRequest) (Payment, bool, error) {
	idempotencyKey = strings.TrimSpace(idempotencyKey)
	if idempotencyKey == "" {
		return Payment{}, false, fmt.Errorf("%w: Idempotency-Key header is required", ErrValidation)
	}
	if len(idempotencyKey) > 128 {
		return Payment{}, false, fmt.Errorf("%w: Idempotency-Key must be 128 characters or fewer", ErrValidation)
	}
	if err := req.Validate(); err != nil {
		return Payment{}, false, err
	}

	id, err := newPaymentID()
	if err != nil {
		return Payment{}, false, fmt.Errorf("generate payment id: %w", err)
	}

	now := s.now()
	p := Payment{
		ID:              id,
		SenderAccountID: req.SenderAccountID,
		ReceiverAccount: req.ReceiverAccount,
		AmountMinor:     req.AmountMinor,
		Currency:        req.Currency,
		Description:     req.Description,
		Status:          StatusCompleted,
		CreatedAt:       now,
		UpdatedAt:       now,
	}

	stored, created, err := s.repo.CreateIdempotent(ctx, idempotencyKey, fingerprint(req), p)
	if err != nil {
		return Payment{}, false, err
	}
	if created {
		// Only a genuinely new payment emits an event. An idempotent
		// replay (created=false) must not publish a duplicate.
		s.cacheSet(ctx, stored)
		s.publish(ctx, "payment.created", stored)
	}
	return stored, created, nil
}

// GetPayment returns one payment by ID, cache-aside style: Valkey
// first, database on a miss, then fill the cache for next time.
func (s *Service) GetPayment(ctx context.Context, id string) (Payment, error) {
	id = strings.TrimSpace(id)
	if s.cache != nil {
		cacheCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		cached, found, err := s.cache.Get(cacheCtx, id)
		cancel()
		if err != nil {
			s.logger.Warn("cache get failed, falling back to database", "payment_id", id, "error", err)
		} else if found {
			return cached, nil
		}
	}
	p, err := s.repo.Get(ctx, id)
	if err != nil {
		return Payment{}, err
	}
	s.cacheSet(ctx, p)
	return p, nil
}

// ListPayments returns a page of payments, newest first.
func (s *Service) ListPayments(ctx context.Context, limit, offset int) ([]Payment, int, error) {
	if limit < 1 || limit > 100 {
		return nil, 0, fmt.Errorf("%w: limit must be between 1 and 100", ErrValidation)
	}
	if offset < 0 {
		return nil, 0, fmt.Errorf("%w: offset must be 0 or greater", ErrValidation)
	}
	return s.repo.List(ctx, limit, offset)
}

// RefundPayment moves a COMPLETED payment to REFUNDED. Refunding twice,
// or refunding a payment that never completed, is rejected.
func (s *Service) RefundPayment(ctx context.Context, id string) (Payment, error) {
	p, err := s.repo.Transition(ctx, strings.TrimSpace(id), StatusRefunded)
	if err != nil {
		return Payment{}, err
	}
	p.UpdatedAt = s.now()
	// Invalidate instead of updating: the next Get reloads the refunded
	// payment from the database, so no stale COMPLETED copy can survive.
	s.cacheDelete(ctx, p.ID)
	s.publish(ctx, "payment.refunded", p)
	return p, nil
}

// fingerprint hashes the meaningful payload fields so the repository can
// tell "same retry" apart from "same key, different payment".
func fingerprint(req CreateRequest) string {
	canonical := strings.Join([]string{
		req.SenderAccountID,
		req.ReceiverAccount,
		fmt.Sprintf("%d", req.AmountMinor),
		req.Currency,
		req.Description,
	}, "|")
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:])
}

// newPaymentID returns a UUID-shaped ID from crypto/rand, avoiding an
// extra dependency. Format: xxxxxxxx-xxxx-4xxx-yxxx-xxxxxxxxxxxx.
func newPaymentID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40 // version 4
	b[8] = (b[8] & 0x3f) | 0x80 // variant 10xx
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}
