// Package payment contains the payment domain rules and business logic.
// It knows nothing about HTTP, which keeps the rules easy to unit test.
package payment

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Status is the payment lifecycle state.
type Status string

const (
	StatusPending   Status = "PENDING"
	StatusCompleted Status = "COMPLETED"
	StatusFailed    Status = "FAILED"
	StatusRefunded  Status = "REFUNDED"
)

// Allowed status transitions. Anything not listed here is rejected,
// for example refunding a payment that never completed.
var allowedTransitions = map[Status][]Status{
	StatusPending:   {StatusCompleted, StatusFailed},
	StatusCompleted: {StatusRefunded},
	StatusFailed:    {},
	StatusRefunded:  {},
}

// CanTransitionTo reports whether moving from s to next is allowed.
func (s Status) CanTransitionTo(next Status) bool {
	for _, allowed := range allowedTransitions[s] {
		if allowed == next {
			return true
		}
	}
	return false
}

// Payment is one payment record.
//
// AmountMinor is the amount in the smallest currency unit (cents for CAD),
// stored as an integer. Money must never be a float: 0.1 + 0.2 != 0.3 in
// floating point, and that class of bug loses real money.
type Payment struct {
	ID              string    `json:"id"`
	SenderAccountID string    `json:"sender_account_id"`
	ReceiverAccount string    `json:"receiver_account_id"`
	AmountMinor     int64     `json:"amount_minor"`
	Currency        string    `json:"currency"`
	Description     string    `json:"description,omitempty"`
	Status          Status    `json:"status"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// CreateRequest is the input needed to create a payment.
type CreateRequest struct {
	SenderAccountID string `json:"sender_account_id"`
	ReceiverAccount string `json:"receiver_account_id"`
	AmountMinor     int64  `json:"amount_minor"`
	Currency        string `json:"currency"`
	Description     string `json:"description,omitempty"`
}

var supportedCurrencies = map[string]bool{
	"CAD": true,
	"USD": true,
	"INR": true,
	"EUR": true,
	"GBP": true,
}

// Domain errors. The HTTP layer maps these to status codes.
var (
	ErrValidation          = errors.New("validation failed")
	ErrNotFound            = errors.New("payment not found")
	ErrIdempotencyConflict = errors.New("idempotency key reused with a different payload")
	ErrInvalidTransition   = errors.New("invalid payment status transition")
)

// Validate checks a create request and normalises it (trimming spaces,
// upper-casing the currency).
func (r *CreateRequest) Validate() error {
	r.SenderAccountID = strings.TrimSpace(r.SenderAccountID)
	r.ReceiverAccount = strings.TrimSpace(r.ReceiverAccount)
	r.Currency = strings.ToUpper(strings.TrimSpace(r.Currency))
	r.Description = strings.TrimSpace(r.Description)

	switch {
	case r.SenderAccountID == "":
		return fmt.Errorf("%w: sender_account_id is required", ErrValidation)
	case r.ReceiverAccount == "":
		return fmt.Errorf("%w: receiver_account_id is required", ErrValidation)
	case r.SenderAccountID == r.ReceiverAccount:
		return fmt.Errorf("%w: sender and receiver accounts must be different", ErrValidation)
	case r.AmountMinor <= 0:
		return fmt.Errorf("%w: amount_minor must be greater than 0", ErrValidation)
	case !supportedCurrencies[r.Currency]:
		return fmt.Errorf("%w: currency must be one of CAD, USD, INR, EUR, GBP", ErrValidation)
	case len(r.Description) > 255:
		return fmt.Errorf("%w: description must be 255 characters or fewer", ErrValidation)
	}
	return nil
}
