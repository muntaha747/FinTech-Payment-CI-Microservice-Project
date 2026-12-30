package payment

import (
	"context"
	"errors"
	"sync"
	"testing"
)

// fakePublisher records events instead of talking to Kafka.
type fakePublisher struct {
	mu     sync.Mutex
	events []PaymentEvent
	err    error
}

func (f *fakePublisher) PublishPaymentEvent(_ context.Context, event PaymentEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.events = append(f.events, event)
	return nil
}

// fakeCache is an in-memory PaymentCache with optional injected errors.
type fakeCache struct {
	mu      sync.Mutex
	entries map[string]Payment
	err     error
}

func newFakeCache() *fakeCache { return &fakeCache{entries: map[string]Payment{}} }

func (f *fakeCache) Get(_ context.Context, id string) (Payment, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return Payment{}, false, f.err
	}
	p, ok := f.entries[id]
	return p, ok, nil
}

func (f *fakeCache) Set(_ context.Context, p Payment) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.entries[p.ID] = p
	return nil
}

func (f *fakeCache) Delete(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	delete(f.entries, id)
	return nil
}

func TestCreatePublishesEventOnceAndCaches(t *testing.T) {
	publisher := &fakePublisher{}
	cache := newFakeCache()
	svc := NewService(NewMemoryRepository(), WithEventPublisher(publisher), WithCache(cache))
	ctx := context.Background()

	p, created, err := svc.CreatePayment(ctx, "key-kafka", validRequest())
	if err != nil || !created {
		t.Fatalf("create: created=%v err=%v", created, err)
	}
	if len(publisher.events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(publisher.events))
	}
	event := publisher.events[0]
	if event.EventType != "payment.created" || event.PaymentID != p.ID || event.Status != StatusCompleted {
		t.Fatalf("unexpected event: %+v", event)
	}
	if _, ok := cache.entries[p.ID]; !ok {
		t.Fatal("created payment should be cached")
	}

	// Idempotent replay must not publish a second event.
	if _, created, err := svc.CreatePayment(ctx, "key-kafka", validRequest()); err != nil || created {
		t.Fatalf("replay: created=%v err=%v", created, err)
	}
	if len(publisher.events) != 1 {
		t.Fatalf("replay published a duplicate event, total=%d", len(publisher.events))
	}
}

func TestPublishFailureDoesNotFailPayment(t *testing.T) {
	publisher := &fakePublisher{err: errors.New("broker down")}
	svc := NewService(NewMemoryRepository(), WithEventPublisher(publisher))

	p, created, err := svc.CreatePayment(context.Background(), "key-broker-down", validRequest())
	if err != nil || !created || p.ID == "" {
		t.Fatalf("payment must succeed despite Kafka failure: %+v created=%v err=%v", p, created, err)
	}
}

func TestGetPaymentCacheAside(t *testing.T) {
	cache := newFakeCache()
	svc := NewService(NewMemoryRepository(), WithCache(cache))
	ctx := context.Background()

	// Pre-filled cache entry that is NOT in the repository: a hit must
	// be served from cache without touching the database.
	cachedOnly := Payment{ID: "cached-only", Status: StatusCompleted, Currency: "CAD", AmountMinor: 100}
	cache.entries[cachedOnly.ID] = cachedOnly
	got, err := svc.GetPayment(ctx, cachedOnly.ID)
	if err != nil || got.ID != cachedOnly.ID {
		t.Fatalf("cache hit: %+v err=%v", got, err)
	}

	// Miss: loads from repository and fills the cache.
	p, _, err := svc.CreatePayment(ctx, "key-cache-miss", validRequest())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	delete(cache.entries, p.ID) // force a miss
	got, err = svc.GetPayment(ctx, p.ID)
	if err != nil || got.ID != p.ID {
		t.Fatalf("cache miss get: %+v err=%v", got, err)
	}
	if _, ok := cache.entries[p.ID]; !ok {
		t.Fatal("cache miss should fill the cache")
	}
}

func TestCacheFailureDoesNotFailRequest(t *testing.T) {
	cache := &fakeCache{entries: map[string]Payment{}, err: errors.New("valkey down")}
	svc := NewService(NewMemoryRepository(), WithCache(cache))
	ctx := context.Background()

	p, _, err := svc.CreatePayment(ctx, "key-valkey-down", validRequest())
	if err != nil {
		t.Fatalf("create with cache down: %v", err)
	}
	got, err := svc.GetPayment(ctx, p.ID)
	if err != nil || got.ID != p.ID {
		t.Fatalf("get must fall back to database: %+v err=%v", got, err)
	}
}

func TestRefundPublishesEventAndInvalidatesCache(t *testing.T) {
	publisher := &fakePublisher{}
	cache := newFakeCache()
	svc := NewService(NewMemoryRepository(), WithEventPublisher(publisher), WithCache(cache))
	ctx := context.Background()

	p, _, err := svc.CreatePayment(ctx, "key-refund-event", validRequest())
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	refunded, err := svc.RefundPayment(ctx, p.ID)
	if err != nil || refunded.Status != StatusRefunded {
		t.Fatalf("refund: %+v err=%v", refunded, err)
	}
	if _, ok := cache.entries[p.ID]; ok {
		t.Fatal("refund must invalidate the cached payment")
	}
	if len(publisher.events) != 2 || publisher.events[1].EventType != "payment.refunded" {
		t.Fatalf("expected created+refunded events, got %+v", publisher.events)
	}
}
