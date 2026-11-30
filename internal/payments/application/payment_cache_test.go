package application_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
)

type testPaymentCache struct {
	mu            sync.Mutex
	views         map[domain.PaymentID]application.PaymentView
	getErr        error
	putErr        error
	invalidateErr error
	invalidated   []domain.PaymentID
}

func newTestPaymentCache() *testPaymentCache {
	return &testPaymentCache{views: make(map[domain.PaymentID]application.PaymentView)}
}

func (c *testPaymentCache) Get(_ context.Context, id domain.PaymentID) (application.PaymentView, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.getErr != nil {
		return application.PaymentView{}, false, c.getErr
	}
	view, ok := c.views[id]
	return view, ok, nil
}

func (c *testPaymentCache) Put(_ context.Context, view application.PaymentView) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.putErr != nil {
		return c.putErr
	}
	c.views[view.ID] = view
	return nil
}

func (c *testPaymentCache) Invalidate(_ context.Context, id domain.PaymentID) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.invalidated = append(c.invalidated, id)
	if c.invalidateErr != nil {
		return c.invalidateErr
	}
	delete(c.views, id)
	return nil
}

type countingPaymentQueries struct {
	base      application.PaymentQueries
	calls     atomic.Int32
	startOnce sync.Once
	start     chan struct{}
	gate      <-chan struct{}
}

func (q *countingPaymentQueries) FindByID(ctx context.Context, id domain.PaymentID) (application.PaymentView, error) {
	q.calls.Add(1)
	if q.start != nil {
		q.startOnce.Do(func() { close(q.start) })
	}
	if q.gate != nil {
		select {
		case <-ctx.Done():
			return application.PaymentView{}, ctx.Err()
		case <-q.gate:
		}
	}
	return q.base.FindByID(ctx, id)
}

func (q *countingPaymentQueries) ListByOwner(ctx context.Context, id domain.UserID, page application.PageRequest) ([]application.PaymentView, int64, error) {
	return q.base.ListByOwner(ctx, id, page)
}

func (q *countingPaymentQueries) ListByStatus(ctx context.Context, status domain.Status, page application.PageRequest) ([]application.PaymentView, int64, error) {
	return q.base.ListByStatus(ctx, status, page)
}

func TestGetPaymentUsesCacheAndChecksOwnerAfterCacheHit(t *testing.T) {
	h := newHarness(t)
	view := h.mustCreate(t, alice, "cache-hit")
	cache := newTestPaymentCache()
	cache.views[view.ID] = view
	queries := &countingPaymentQueries{base: h.payments}
	get := application.NewGetPayment(queries, cache)

	got, err := get.Execute(context.Background(), alice, view.ID)
	if err != nil || !sameView(got, view) {
		t.Fatalf("owner cache read = %+v, %v", got, err)
	}
	_, err = get.Execute(context.Background(), bob, view.ID)
	requireKind(t, err, domain.ErrNotFound, "")
	if queries.calls.Load() != 0 {
		t.Fatalf("cache hit queried PostgreSQL %d times", queries.calls.Load())
	}
}

func TestGetPaymentFallsBackWhenCacheFails(t *testing.T) {
	h := newHarness(t)
	view := h.mustCreate(t, alice, "cache-error")
	cache := newTestPaymentCache()
	cache.getErr = errors.New("Redis unavailable")
	queries := &countingPaymentQueries{base: h.payments}
	get := application.NewGetPayment(queries, cache)

	got, err := get.Execute(context.Background(), alice, view.ID)
	if err != nil || !sameView(got, view) {
		t.Fatalf("database fallback = %+v, %v", got, err)
	}
	if queries.calls.Load() != 1 {
		t.Fatalf("database reads = %d, want 1", queries.calls.Load())
	}
}

func TestGetPaymentCoalescesConcurrentCacheMisses(t *testing.T) {
	const readers = 12
	h := newHarness(t)
	view := h.mustCreate(t, alice, "cache-stampede")
	cache := &barrierMissCache{arrivals: readers, released: make(chan struct{}), returned: make(chan struct{})}
	dbGate := make(chan struct{})
	queries := &countingPaymentQueries{base: h.payments, start: make(chan struct{}), gate: dbGate}
	get := application.NewGetPayment(queries, cache)
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, readers)
	for range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			got, err := get.Execute(context.Background(), alice, view.ID)
			if err == nil && !sameView(got, view) {
				err = errors.New("returned view differs from PostgreSQL")
			}
			errs <- err
		}()
	}
	close(start)
	<-cache.returned
	<-queries.start
	close(dbGate)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := queries.calls.Load(); got != 1 {
		t.Fatalf("PostgreSQL reads = %d, want one per payment id", got)
	}
}

type barrierMissCache struct {
	mu       sync.Mutex
	arrivals int
	seen     int
	returned chan struct{}
	released chan struct{}
}

func (c *barrierMissCache) Get(context.Context, domain.PaymentID) (application.PaymentView, bool, error) {
	c.mu.Lock()
	c.seen++
	if c.seen == c.arrivals {
		close(c.released)
	}
	if c.seen == c.arrivals {
		c.mu.Unlock()
		<-c.released
	} else {
		c.mu.Unlock()
		<-c.released
	}
	c.mu.Lock()
	c.seen--
	if c.seen == 0 {
		close(c.returned)
	}
	c.mu.Unlock()
	return application.PaymentView{}, false, nil
}

func (c *barrierMissCache) Put(context.Context, application.PaymentView) error { return nil }
func (c *barrierMissCache) Invalidate(context.Context, domain.PaymentID) error { return nil }

func TestConfirmPaymentInvalidatesCacheAfterSave(t *testing.T) {
	h := newHarness(t)
	view := h.mustCreate(t, alice, "cache-invalidation")
	cache := newTestPaymentCache()
	cache.views[view.ID] = view
	confirm := application.NewConfirmPayment(application.LifecycleDeps{Payments: h.payments, Clock: h.clock, Cache: cache})
	got, err := confirm.Execute(context.Background(), alice, view.ID)
	if err != nil || got.Status != domain.StatusCompleted {
		t.Fatalf("confirm = %+v, %v", got, err)
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if _, exists := cache.views[view.ID]; exists || len(cache.invalidated) != 1 || cache.invalidated[0] != view.ID {
		t.Fatalf("cache after committed confirmation = %+v", cache)
	}
}
