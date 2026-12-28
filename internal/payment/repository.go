package payment

import (
	"context"
	"sort"
	"sync"
)

// Repository is the storage contract the service depends on.
//
// The in-memory implementation below is the default for local runs and
// practice deployments. A Postgres implementation can replace it later
// (same interface, selected when DATABASE_URL is set) without touching
// the service or HTTP layers.
type Repository interface {
	// CreateIdempotent stores a new payment under an idempotency key.
	//   - First call with a key: stores the payment, created=true.
	//   - Same key + same payload fingerprint: returns the original
	//     payment, created=false (safe client retry, no double charge).
	//   - Same key + different fingerprint: ErrIdempotencyConflict.
	CreateIdempotent(ctx context.Context, key, fingerprint string, p Payment) (stored Payment, created bool, err error)

	// Get returns one payment by ID, or ErrNotFound.
	Get(ctx context.Context, id string) (Payment, error)

	// List returns payments newest-first plus the total count.
	List(ctx context.Context, limit, offset int) ([]Payment, int, error)

	// Transition moves a payment to a new status if the state machine
	// allows it, atomically. Returns ErrNotFound or ErrInvalidTransition.
	Transition(ctx context.Context, id string, next Status) (Payment, error)
}

type idempotencyRecord struct {
	fingerprint string
	paymentID   string
}

// MemoryRepository is a thread-safe in-memory Repository.
//
// NOTE: data lives only in this process. It is lost on pod restart and is
// not shared between replicas, so it is for practice/local use only —
// real payments need a database such as Postgres.
type MemoryRepository struct {
	mu       sync.RWMutex
	payments map[string]Payment
	byKey    map[string]idempotencyRecord
}

// NewMemoryRepository creates an empty in-memory repository.
func NewMemoryRepository() *MemoryRepository {
	return &MemoryRepository{
		payments: make(map[string]Payment),
		byKey:    make(map[string]idempotencyRecord),
	}
}

func (r *MemoryRepository) CreateIdempotent(_ context.Context, key, fingerprint string, p Payment) (Payment, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if rec, ok := r.byKey[key]; ok {
		if rec.fingerprint != fingerprint {
			return Payment{}, false, ErrIdempotencyConflict
		}
		return r.payments[rec.paymentID], false, nil
	}

	r.payments[p.ID] = p
	r.byKey[key] = idempotencyRecord{fingerprint: fingerprint, paymentID: p.ID}
	return p, true, nil
}

func (r *MemoryRepository) Get(_ context.Context, id string) (Payment, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	p, ok := r.payments[id]
	if !ok {
		return Payment{}, ErrNotFound
	}
	return p, nil
}

func (r *MemoryRepository) List(_ context.Context, limit, offset int) ([]Payment, int, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	all := make([]Payment, 0, len(r.payments))
	for _, p := range r.payments {
		all = append(all, p)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].CreatedAt.Equal(all[j].CreatedAt) {
			return all[i].ID < all[j].ID
		}
		return all[i].CreatedAt.After(all[j].CreatedAt)
	})

	total := len(all)
	if offset >= total {
		return []Payment{}, total, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return all[offset:end], total, nil
}

func (r *MemoryRepository) Transition(_ context.Context, id string, next Status) (Payment, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	p, ok := r.payments[id]
	if !ok {
		return Payment{}, ErrNotFound
	}
	if !p.Status.CanTransitionTo(next) {
		return Payment{}, ErrInvalidTransition
	}
	p.Status = next
	r.payments[id] = p
	return p, nil
}
