package payment

import (
	"context"
	"errors"
	"testing"
)

func validRequest() CreateRequest {
	return CreateRequest{
		SenderAccountID: "acct_sender_1",
		ReceiverAccount: "acct_receiver_1",
		AmountMinor:     2599,  // CAD 25.99
		Currency:        "cad", // lower case on purpose: must normalise
		Description:     "test payment",
	}
}

func TestCreatePayment(t *testing.T) {
	svc := NewService(NewMemoryRepository())

	p, created, err := svc.CreatePayment(context.Background(), "key-1", validRequest())
	if err != nil {
		t.Fatalf("CreatePayment: %v", err)
	}
	if !created {
		t.Fatal("expected created=true on first call")
	}
	if p.ID == "" || p.Status != StatusCompleted || p.Currency != "CAD" {
		t.Fatalf("unexpected payment: %+v", p)
	}
	if p.CreatedAt.IsZero() || p.UpdatedAt.IsZero() {
		t.Fatal("timestamps must be set")
	}
}

func TestCreatePaymentIdempotentRetry(t *testing.T) {
	svc := NewService(NewMemoryRepository())
	ctx := context.Background()

	first, _, err := svc.CreatePayment(ctx, "key-retry", validRequest())
	if err != nil {
		t.Fatalf("first create: %v", err)
	}
	second, created, err := svc.CreatePayment(ctx, "key-retry", validRequest())
	if err != nil {
		t.Fatalf("retry create: %v", err)
	}
	if created {
		t.Fatal("retry must not create a second payment")
	}
	if second.ID != first.ID {
		t.Fatalf("retry returned different payment: %s vs %s", second.ID, first.ID)
	}
}

func TestCreatePaymentIdempotencyConflict(t *testing.T) {
	svc := NewService(NewMemoryRepository())
	ctx := context.Background()

	if _, _, err := svc.CreatePayment(ctx, "key-conflict", validRequest()); err != nil {
		t.Fatalf("first create: %v", err)
	}
	changed := validRequest()
	changed.AmountMinor = 9999
	_, _, err := svc.CreatePayment(ctx, "key-conflict", changed)
	if !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("expected ErrIdempotencyConflict, got %v", err)
	}
}

func TestCreatePaymentValidation(t *testing.T) {
	svc := NewService(NewMemoryRepository())
	ctx := context.Background()

	cases := map[string]func(*CreateRequest){
		"zero amount":      func(r *CreateRequest) { r.AmountMinor = 0 },
		"negative amount":  func(r *CreateRequest) { r.AmountMinor = -100 },
		"bad currency":     func(r *CreateRequest) { r.Currency = "XXX" },
		"missing sender":   func(r *CreateRequest) { r.SenderAccountID = "" },
		"same accounts":    func(r *CreateRequest) { r.ReceiverAccount = r.SenderAccountID },
		"missing receiver": func(r *CreateRequest) { r.ReceiverAccount = " " },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			req := validRequest()
			mutate(&req)
			if _, _, err := svc.CreatePayment(ctx, "key-"+name, req); !errors.Is(err, ErrValidation) {
				t.Fatalf("expected ErrValidation, got %v", err)
			}
		})
	}

	if _, _, err := svc.CreatePayment(ctx, "", validRequest()); !errors.Is(err, ErrValidation) {
		t.Fatalf("missing idempotency key: expected ErrValidation, got %v", err)
	}
}

func TestRefundPayment(t *testing.T) {
	svc := NewService(NewMemoryRepository())
	ctx := context.Background()

	p, _, err := svc.CreatePayment(ctx, "key-refund", validRequest())
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	refunded, err := svc.RefundPayment(ctx, p.ID)
	if err != nil {
		t.Fatalf("refund: %v", err)
	}
	if refunded.Status != StatusRefunded {
		t.Fatalf("expected REFUNDED, got %s", refunded.Status)
	}

	// Second refund must be rejected by the state machine.
	if _, err := svc.RefundPayment(ctx, p.ID); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("double refund: expected ErrInvalidTransition, got %v", err)
	}

	if _, err := svc.RefundPayment(ctx, "does-not-exist"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown refund: expected ErrNotFound, got %v", err)
	}
}

func TestGetAndListPayments(t *testing.T) {
	svc := NewService(NewMemoryRepository())
	ctx := context.Background()

	for _, key := range []string{"k1", "k2", "k3"} {
		if _, _, err := svc.CreatePayment(ctx, key, validRequest()); err != nil {
			t.Fatalf("create %s: %v", key, err)
		}
	}

	page, total, err := svc.ListPayments(ctx, 2, 0)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if total != 3 || len(page) != 2 {
		t.Fatalf("expected total=3 page=2, got total=%d page=%d", total, len(page))
	}

	got, err := svc.GetPayment(ctx, page[0].ID)
	if err != nil || got.ID != page[0].ID {
		t.Fatalf("get: %+v err=%v", got, err)
	}
	if _, err := svc.GetPayment(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
	if _, _, err := svc.ListPayments(ctx, 0, 0); !errors.Is(err, ErrValidation) {
		t.Fatalf("bad limit: expected ErrValidation, got %v", err)
	}
}

func TestStatusTransitions(t *testing.T) {
	if !StatusPending.CanTransitionTo(StatusCompleted) || !StatusCompleted.CanTransitionTo(StatusRefunded) {
		t.Fatal("expected transitions missing")
	}
	if StatusRefunded.CanTransitionTo(StatusCompleted) || StatusFailed.CanTransitionTo(StatusRefunded) {
		t.Fatal("terminal states must not transition")
	}
}
