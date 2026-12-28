package payment

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// Service implements the payment use-cases on top of a Repository.
type Service struct {
	repo Repository
	now  func() time.Time
}

// NewService wires a Service to its repository.
func NewService(repo Repository) *Service {
	return &Service{repo: repo, now: func() time.Time { return time.Now().UTC() }}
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

	return s.repo.CreateIdempotent(ctx, idempotencyKey, fingerprint(req), p)
}

// GetPayment returns one payment by ID.
func (s *Service) GetPayment(ctx context.Context, id string) (Payment, error) {
	return s.repo.Get(ctx, strings.TrimSpace(id))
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
