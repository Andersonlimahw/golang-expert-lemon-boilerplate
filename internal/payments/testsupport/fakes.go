// Package testsupport provides in-memory fakes of the payments application
// ports for unit tests. They model the contract (expected-version appends,
// atomic idempotency leases, transaction rollback) but not PostgreSQL itself.
package testsupport

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
)

// Clock is a settable, concurrency-safe clock.
type Clock struct {
	mu  sync.Mutex
	now time.Time
}

// NewClock returns a clock fixed at now.
func NewClock(now time.Time) *Clock { return &Clock{now: now} }

// Now returns the current fake time.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Advance moves the clock forward.
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// IDs generates deterministic UUID-shaped payment ids.
type IDs struct{ n atomic.Uint64 }

// NewPaymentID returns the next id.
func (g *IDs) NewPaymentID() domain.PaymentID {
	return domain.PaymentID(fmt.Sprintf("00000000-0000-4000-8000-%012d", g.n.Add(1)))
}

type txKey struct{}

// InTx reports whether ctx carries a fake transaction.
func InTx(ctx context.Context) bool { return ctx.Value(txKey{}) != nil }

// participant can checkpoint its state and restore it on rollback.
type participant interface {
	checkpoint() (restore func())
}

// Transactor serializes transactions and restores every participant when fn
// fails, emulating rollback.
type Transactor struct {
	mu           sync.Mutex
	participants []participant
	commits      atomic.Int64
	rollbacks    atomic.Int64
}

// NewTransactor returns a transactor that rolls back the given fakes.
func NewTransactor(payments *Payments, idempotency *Idempotency) *Transactor {
	return &Transactor{participants: []participant{payments, idempotency}}
}

// WithinTx runs fn with a transaction marker in ctx.
func (t *Transactor) WithinTx(ctx context.Context, fn func(ctx context.Context) error) error {
	if InTx(ctx) {
		return fmt.Errorf("testsupport: nested transaction")
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	restores := make([]func(), 0, len(t.participants))
	for _, p := range t.participants {
		restores = append(restores, p.checkpoint())
	}
	if err := fn(context.WithValue(ctx, txKey{}, true)); err != nil {
		for _, restore := range restores {
			restore()
		}
		t.rollbacks.Add(1)
		return err
	}
	t.commits.Add(1)
	return nil
}

// Commits returns the number of committed transactions.
func (t *Transactor) Commits() int64 { return t.commits.Load() }

// Rollbacks returns the number of rolled-back transactions.
func (t *Transactor) Rollbacks() int64 { return t.rollbacks.Load() }

// Payments is an in-memory event store plus synchronous projection. Events
// go through the domain codec, so persistence round-trips are exercised.
type Payments struct {
	mu          sync.Mutex
	streams     map[domain.PaymentID][]domain.EventRecord
	projections map[domain.PaymentID]application.PaymentView
	// SaveErr, when set, is returned by Save before anything is written.
	SaveErr error
}

// NewPayments returns an empty store.
func NewPayments() *Payments {
	return &Payments{
		streams:     map[domain.PaymentID][]domain.EventRecord{},
		projections: map[domain.PaymentID]application.PaymentView{},
	}
}

func (s *Payments) checkpoint() func() {
	s.mu.Lock()
	defer s.mu.Unlock()
	streams := make(map[domain.PaymentID][]domain.EventRecord, len(s.streams))
	for id, records := range s.streams {
		streams[id] = slices.Clone(records)
	}
	projections := maps.Clone(s.projections)
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.streams, s.projections = streams, projections
	}
}

// Load rebuilds the aggregate from stored records.
func (s *Payments) Load(_ context.Context, id domain.PaymentID) (*domain.Payment, error) {
	s.mu.Lock()
	records := slices.Clone(s.streams[id])
	s.mu.Unlock()
	if len(records) == 0 {
		return nil, domain.NewError(domain.ErrNotFound, "Payment not found with id: "+string(id))
	}
	events := make([]domain.Event, 0, len(records))
	for _, record := range records {
		event, err := domain.UnmarshalEvent(record)
		if err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return domain.Rehydrate(events)
}

// Save appends uncommitted events at the expected version and refreshes the
// projection.
func (s *Payments) Save(_ context.Context, payment *domain.Payment) error {
	if s.SaveErr != nil {
		return s.SaveErr
	}
	pending := payment.Uncommitted()
	if len(pending) == 0 {
		return nil
	}
	records := make([]domain.EventRecord, 0, len(pending))
	for _, event := range pending {
		record, err := domain.MarshalEvent(event)
		if err != nil {
			return err
		}
		records = append(records, record)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current := int64(len(s.streams[payment.ID()]))
	if current != payment.ExpectedVersion() {
		return domain.NewError(domain.ErrConflict, fmt.Sprintf(
			"Payment %s was modified concurrently (expected version %d, found %d)",
			payment.ID(), payment.ExpectedVersion(), current))
	}
	s.streams[payment.ID()] = append(s.streams[payment.ID()], records...)
	s.projections[payment.ID()] = application.ViewOf(payment)
	return nil
}

// StreamNames returns the stored event names of a stream.
func (s *Payments) StreamNames(id domain.PaymentID) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	names := make([]string, 0, len(s.streams[id]))
	for _, record := range s.streams[id] {
		names = append(names, record.Name)
	}
	return names
}

// StreamRecords returns a copy of the stored records of a stream.
func (s *Payments) StreamRecords(id domain.PaymentID) []domain.EventRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.streams[id])
}

// Count returns the number of stored payments.
func (s *Payments) Count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.projections)
}

// FindByID reads the projection.
func (s *Payments) FindByID(_ context.Context, id domain.PaymentID) (application.PaymentView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	view, ok := s.projections[id]
	if !ok {
		return application.PaymentView{}, domain.NewError(domain.ErrNotFound, "Payment not found with id: "+string(id))
	}
	return view, nil
}

// ListByOwner pages the owner's payments.
func (s *Payments) ListByOwner(
	_ context.Context, owner domain.UserID, page application.PageRequest,
) ([]application.PaymentView, int64, error) {
	items, total := s.list(func(v application.PaymentView) bool { return v.UserID == owner }, page)
	return items, total, nil
}

// ListByStatus pages payments in status.
func (s *Payments) ListByStatus(
	_ context.Context, status domain.Status, page application.PageRequest,
) ([]application.PaymentView, int64, error) {
	items, total := s.list(func(v application.PaymentView) bool { return v.Status == status }, page)
	return items, total, nil
}

func (s *Payments) list(match func(application.PaymentView) bool, page application.PageRequest) ([]application.PaymentView, int64) {
	s.mu.Lock()
	var matched []application.PaymentView
	for _, view := range s.projections {
		if match(view) {
			matched = append(matched, view)
		}
	}
	s.mu.Unlock()
	slices.SortFunc(matched, func(a, b application.PaymentView) int {
		order := a.CreatedAt.Compare(b.CreatedAt)
		if order == 0 {
			order = cmp.Compare(a.ID, b.ID)
		}
		if page.Sort == application.SortCreatedAtDesc {
			return -order
		}
		return order
	})
	total := int64(len(matched))
	start := min(page.Offset(), len(matched))
	end := min(start+page.Size, len(matched))
	return slices.Clone(matched[start:end]), total
}

// Idempotency TTLs, as in the reference (processing lease 2m, completed 24h).
const (
	ProcessingTTL = 2 * time.Minute
	CompletedTTL  = 24 * time.Hour
)

type idempotencyRecord struct {
	completed   bool
	leaseID     string
	fingerprint string
	createdAt   time.Time
	expiresAt   time.Time
	response    application.StoredResponse
}

// Idempotency is an atomic in-memory lease store.
type Idempotency struct {
	mu      sync.Mutex
	clock   application.Clock
	records map[application.IdempotencyScope]idempotencyRecord
	leases  atomic.Uint64

	claims, completes, releases atomic.Int64
	completesOutsideTx          atomic.Int64
}

// NewIdempotency returns an empty store using clock for expiry.
func NewIdempotency(clock application.Clock) *Idempotency {
	return &Idempotency{clock: clock, records: map[application.IdempotencyScope]idempotencyRecord{}}
}

func (s *Idempotency) checkpoint() func() {
	s.mu.Lock()
	defer s.mu.Unlock()
	records := maps.Clone(s.records)
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.records = records
	}
}

// Claim atomically acquires a lease or reports the live record.
func (s *Idempotency) Claim(
	_ context.Context, scope application.IdempotencyScope, fingerprint string,
) (application.IdempotencyClaim, error) {
	s.claims.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.clock.Now()
	if record, ok := s.records[scope]; ok && now.Before(record.expiresAt) {
		if record.completed {
			return application.IdempotencyClaim{
				State: application.ClaimCompleted, Fingerprint: record.fingerprint, Response: record.response,
			}, nil
		}
		return application.IdempotencyClaim{State: application.ClaimInProgress, Fingerprint: record.fingerprint}, nil
	}
	lease := fmt.Sprintf("lease-%d", s.leases.Add(1))
	s.records[scope] = idempotencyRecord{
		leaseID: lease, fingerprint: fingerprint, createdAt: now, expiresAt: now.Add(ProcessingTTL),
	}
	return application.IdempotencyClaim{State: application.ClaimAcquired, LeaseID: lease, AcquiredAt: now}, nil
}

// Complete stores the response for the owning lease.
func (s *Idempotency) Complete(
	ctx context.Context, scope application.IdempotencyScope, leaseID, fingerprint string, response application.StoredResponse,
) error {
	s.completes.Add(1)
	if !InTx(ctx) {
		s.completesOutsideTx.Add(1)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.records[scope]
	if !ok || record.completed || record.leaseID != leaseID || record.fingerprint != fingerprint {
		return domain.NewError(domain.ErrTransient, "Idempotency lease was lost; retry the request")
	}
	record.completed = true
	record.response = application.StoredResponse{StatusCode: response.StatusCode, Body: slices.Clone(response.Body)}
	record.expiresAt = s.clock.Now().Add(CompletedTTL)
	s.records[scope] = record
	return nil
}

// Release deletes the processing record owned by leaseID.
func (s *Idempotency) Release(_ context.Context, scope application.IdempotencyScope, leaseID, fingerprint string) error {
	s.releases.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.records[scope]
	if ok && !record.completed && record.leaseID == leaseID && record.fingerprint == fingerprint {
		delete(s.records, scope)
	}
	return nil
}

// Has reports whether a record exists for scope (expired or not).
func (s *Idempotency) Has(scope application.IdempotencyScope) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.records[scope]
	return ok
}

// Claims returns the number of Claim calls.
func (s *Idempotency) Claims() int64 { return s.claims.Load() }

// Completes returns the number of Complete calls.
func (s *Idempotency) Completes() int64 { return s.completes.Load() }

// CompletesOutsideTx returns the number of Complete calls made without a
// transaction.
func (s *Idempotency) CompletesOutsideTx() int64 { return s.completesOutsideTx.Load() }

// Releases returns the number of Release calls.
func (s *Idempotency) Releases() int64 { return s.releases.Load() }

// Screening is a programmable fraud screening fake.
type Screening struct {
	mu       sync.Mutex
	decision domain.ScreeningDecision
	err      error
	// Hook, when set, runs before the decision is returned; it may block.
	Hook func(ctx context.Context, request application.ScreeningRequest)

	calls, callsInTx atomic.Int64
}

// NewScreening returns a fake that clears every payment.
func NewScreening() *Screening { return &Screening{decision: domain.ScreeningCleared()} }

// Set changes the decision and error returned from now on.
func (s *Screening) Set(decision domain.ScreeningDecision, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.decision, s.err = decision, err
}

// Screen records the call and returns the configured decision.
func (s *Screening) Screen(ctx context.Context, request application.ScreeningRequest) (domain.ScreeningDecision, error) {
	s.calls.Add(1)
	if InTx(ctx) {
		s.callsInTx.Add(1)
	}
	if s.Hook != nil {
		s.Hook(ctx, request)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.decision, s.err
}

// Calls returns the number of Screen calls.
func (s *Screening) Calls() int64 { return s.calls.Load() }

// CallsInTx returns the number of Screen calls made inside a transaction.
func (s *Screening) CallsInTx() int64 { return s.callsInTx.Load() }
