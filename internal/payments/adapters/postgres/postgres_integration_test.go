package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	paypg "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/adapters/postgres"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/testsupport"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/eventstore"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/postgres"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/projection"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/testinfra"
)

type fixture struct {
	pool        *pgxpool.Pool
	store       *eventstore.Store
	repo        *paypg.Repository
	queries     *paypg.Queries
	idempotency *paypg.IdempotencyStore
	tx          *postgres.Transactor
}

func setup(t *testing.T) fixture {
	t.Helper()
	pool := testinfra.Postgres(t)
	registry := eventstore.NewRegistry()
	if err := paypg.RegisterEvents(registry); err != nil {
		t.Fatal(err)
	}
	store := eventstore.New(registry)
	return fixture{
		store:       store,
		pool:        pool,
		repo:        paypg.NewRepository(pool, store),
		queries:     paypg.NewQueries(pool),
		idempotency: paypg.NewIdempotencyStore(pool, 0, 0),
		tx:          postgres.NewTransactor(pool),
	}
}

func TestHistoryProjectorBuildsAndRebuildsPaymentHistoryIntegration(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	id := domain.PaymentID(uuid.NewString())
	owner := domain.UserID(uuid.NewString())
	payment, err := domain.Initiate(id, owner, mustMoney(t, "25.00", "BRL"), "history projection", at())
	if err != nil {
		t.Fatal(err)
	}
	ownerCtx := eventstore.ContextWithMetadata(ctx, eventstore.Metadata{ActorID: string(owner)})
	if err := f.repo.Save(ownerCtx, payment); err != nil {
		t.Fatal(err)
	}
	payment.MarkCommitted()
	if err := payment.Complete(at().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := f.repo.Save(ownerCtx, payment); err != nil {
		t.Fatal(err)
	}
	runner, err := projection.NewRunner(f.pool, f.store, []projection.Projector{paypg.HistoryProjector{}}, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if count, err := runner.Poll(ctx, paypg.ProjectionHistory); err != nil || count != 2 {
		t.Fatalf("project payment history = %d, %v; want 2", count, err)
	}
	items, total, err := f.queries.ListHistory(ctx, id, 0, 10)
	if err != nil || total != 2 || len(items) != 2 {
		t.Fatalf("payment history = %d entries, total %d, %v; want 2", len(items), total, err)
	}
	if items[0].Status != domain.StatusPending || items[0].EventType != domain.EventPaymentInitiated || items[0].Actor == nil || *items[0].Actor != string(owner) {
		t.Fatalf("initiated history entry = %+v", items[0])
	}
	if items[1].Status != domain.StatusCompleted || items[1].EventType != domain.EventPaymentCompleted || items[1].Actor == nil || *items[1].Actor != string(owner) {
		t.Fatalf("completed history entry = %+v", items[1])
	}
	if err := projection.Rebuild(ctx, f.pool, f.store, paypg.HistoryProjector{}, 1); err != nil {
		t.Fatalf("rebuild payment history: %v", err)
	}
	items, total, err = f.queries.ListHistory(ctx, id, 0, 10)
	if err != nil || total != 2 || len(items) != 2 {
		t.Fatalf("payment history after rebuild = %d entries, total %d, %v", len(items), total, err)
	}

	otherStreamID := uuid.New()
	payload, err := json.Marshal(domain.PaymentInitiated{PaymentID: id, UserID: owner, Amount: "1.00", Currency: "BRL", At: at()})
	if err != nil {
		t.Fatal(err)
	}
	var mismatched []eventstore.RecordedEvent
	if err := postgres.WithTx(ctx, f.pool, func(tx pgx.Tx) error {
		var err error
		mismatched, err = f.store.Append(ctx, tx, paypg.StreamType, otherStreamID, 0, []eventstore.NewEvent{{
			EventType: domain.EventPaymentInitiated, Payload: payload,
		}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := postgres.WithTx(ctx, f.pool, func(tx pgx.Tx) error {
		return paypg.HistoryProjector{}.Apply(ctx, tx, mismatched[0])
	}); err == nil {
		t.Fatal("history projector accepted an event whose payment id differs from its stream")
	}
}

func mustMoney(t *testing.T, amount, currency string) domain.Money {
	t.Helper()
	money, err := domain.NewMoney(amount, currency)
	if err != nil {
		t.Fatal(err)
	}
	return money
}

func at() time.Time { return time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC) }

func TestSaveLoadProjectsAndEnqueuesIntegration(t *testing.T) {
	f := setup(t)
	ctx := eventstore.ContextWithMetadata(context.Background(), eventstore.Metadata{CorrelationID: "corr-1", ActorID: "actor"})
	id := domain.PaymentID(uuid.NewString())
	owner := domain.UserID(uuid.NewString())

	payment, err := domain.HoldForReview(id, owner, mustMoney(t, "150.5", "brl"), "rent", "fraud service unavailable", at())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.repo.Save(ctx, payment); err != nil {
		t.Fatal(err)
	}
	payment.MarkCommitted()

	loaded, err := f.repo.Load(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := loaded.ReleaseFromReview(domain.UserID(uuid.NewString()), at().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := f.repo.Save(ctx, loaded); err != nil {
		t.Fatal(err)
	}
	loaded.MarkCommitted()

	view, err := f.queries.FindByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if view.Amount != "150.50" || view.Currency != "BRL" || view.Status != domain.StatusPending || view.Version != 1 {
		t.Fatalf("projection = %+v", view)
	}
	var screening *string
	if err := f.pool.QueryRow(ctx, `SELECT screening_reason FROM payments WHERE id = $1`, string(id)).Scan(&screening); err != nil || screening != nil {
		t.Fatalf("screening_reason after release = %v %v, want NULL", screening, err)
	}

	rows, err := f.pool.Query(ctx, `SELECT event_type, headers->>'X-Routing-Key', payload::text, headers->>'X-Correlation-Id'
		FROM outbox_events WHERE aggregate_id = $1 ORDER BY occurred_at`, string(id))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var eventType, routing, payload, correlation string
		if err := rows.Scan(&eventType, &routing, &payload, &correlation); err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err := json.Unmarshal([]byte(payload), &body); err != nil {
			t.Fatal(err)
		}
		if correlation != "corr-1" {
			t.Fatalf("correlation header = %q", correlation)
		}
		got = append(got, eventType+"@"+routing+":"+body["status"].(string))
	}
	want := []string{"PaymentHeldForReview@payment.held:UNDER_REVIEW", "PaymentCreated@payment.created:PENDING"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("outbox = %v, want %v", got, want)
	}

	var metadata string
	if err := f.pool.QueryRow(ctx, `SELECT metadata::text FROM event_store WHERE stream_id = $1 AND stream_version = 1`, string(id)).Scan(&metadata); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(metadata, `"correlationId": "corr-1"`) && !strings.Contains(metadata, `"correlationId":"corr-1"`) {
		t.Fatalf("event metadata = %s", metadata)
	}
}

func TestProviderIntentIsStoredButNotPublished(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	id := domain.PaymentID(uuid.NewString())
	payment, err := domain.Initiate(id, domain.UserID(uuid.NewString()), mustMoney(t, "10", "USD"), "", at())
	if err != nil {
		t.Fatal(err)
	}
	if err := payment.RecordProviderIntent("stripe", "pi_test_1", at().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := f.repo.Save(ctx, payment); err != nil {
		t.Fatal(err)
	}
	var events, messages int
	var reference string
	if err := f.pool.QueryRow(ctx, `SELECT
		(SELECT COUNT(*) FROM event_store WHERE stream_id = $1),
		(SELECT COUNT(*) FROM outbox_events WHERE aggregate_id = $1),
		(SELECT provider_reference FROM payments WHERE id = $1)`, string(id)).Scan(&events, &messages, &reference); err != nil {
		t.Fatal(err)
	}
	if events != 2 || messages != 1 || reference != "pi_test_1" {
		t.Fatalf("events=%d outbox=%d reference=%q, want 2, 1 (created only), pi_test_1", events, messages, reference)
	}
}

func TestConcurrentWritersConflictAndRollBackEverything(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	id := domain.PaymentID(uuid.NewString())
	owner := domain.UserID(uuid.NewString())
	payment, err := domain.Initiate(id, owner, mustMoney(t, "20", "EUR"), "", at())
	if err != nil {
		t.Fatal(err)
	}
	if err := f.repo.Save(ctx, payment); err != nil {
		t.Fatal(err)
	}

	first, _ := f.repo.Load(ctx, id)
	second, _ := f.repo.Load(ctx, id)
	if err := first.Complete(at().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := second.Cancel("changed my mind", at().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := f.repo.Save(ctx, first); err != nil {
		t.Fatal(err)
	}
	err = f.repo.Save(ctx, second)
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale save = %v, want ErrConflict", err)
	}
	var status string
	var cancelled int
	if err := f.pool.QueryRow(ctx, `SELECT status,
		(SELECT COUNT(*) FROM outbox_events WHERE aggregate_id = $1 AND event_type = 'PaymentCancelled')
		FROM payments WHERE id = $1`, string(id)).Scan(&status, &cancelled); err != nil {
		t.Fatal(err)
	}
	if status != "COMPLETED" || cancelled != 0 {
		t.Fatalf("status=%s cancelled outbox=%d: the losing writer leaked state", status, cancelled)
	}
}

func TestQueriesPageAndSortByOwnerAndStatus(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	owner := domain.UserID(uuid.NewString())
	other := domain.UserID(uuid.NewString())
	for i := range 3 {
		p, err := domain.Initiate(domain.PaymentID(uuid.NewString()), owner, mustMoney(t, "1", "BRL"), "", at().Add(time.Duration(i)*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.repo.Save(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	held, _ := domain.HoldForReview(domain.PaymentID(uuid.NewString()), other, mustMoney(t, "5", "BRL"), "", "review", at())
	if err := f.repo.Save(ctx, held); err != nil {
		t.Fatal(err)
	}

	page := application.PageRequest{Page: 0, Size: 2, Sort: application.SortCreatedAtDesc}
	items, total, err := f.queries.ListByOwner(ctx, owner, page)
	if err != nil || total != 3 || len(items) != 2 || !items[0].CreatedAt.After(items[1].CreatedAt) {
		t.Fatalf("owner desc = %d items, total %d, %v", len(items), total, err)
	}
	asc := application.PageRequest{Page: 1, Size: 2, Sort: application.SortCreatedAtAsc}
	items, _, err = f.queries.ListByOwner(ctx, owner, asc)
	if err != nil || len(items) != 1 || !items[0].CreatedAt.Equal(at().Add(2*time.Second)) {
		t.Fatalf("owner asc page 1 = %+v %v", items, err)
	}
	review, total, err := f.queries.ListByStatus(ctx, domain.StatusUnderReview, page)
	if err != nil || total != 1 || review[0].ID != held.ID() {
		t.Fatalf("under review = %+v %d %v", review, total, err)
	}
	if _, err := f.queries.FindByID(ctx, "not-a-uuid"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("bad id = %v", err)
	}
}

func TestIdempotencyClaimHasOneWinnerAndCompletesWithThePayment(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	scope := application.IdempotencyScope{Actor: domain.UserID(uuid.NewString()), Operation: application.CreatePaymentOperation, Key: "key-1"}

	const racers = 12
	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		acquired []application.IdempotencyClaim
		busy     int
	)
	for range racers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			claim, err := f.idempotency.Claim(ctx, scope, "fp")
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			switch claim.State {
			case application.ClaimAcquired:
				acquired = append(acquired, claim)
			case application.ClaimInProgress:
				busy++
			}
		}()
	}
	wg.Wait()
	if len(acquired) != 1 || busy != racers-1 {
		t.Fatalf("acquired=%d busy=%d, want exactly one winner", len(acquired), busy)
	}
	lease := acquired[0].LeaseID

	// A rollback of the unit of work also rolls back the completion.
	boom := errors.New("boom")
	err := f.tx.WithinTx(ctx, func(ctx context.Context) error {
		if err := f.idempotency.Complete(ctx, scope, lease, "fp", application.StoredResponse{StatusCode: 201, Body: []byte(`{"outcome":"created"}`)}); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if claim, _ := f.idempotency.Claim(ctx, scope, "fp"); claim.State != application.ClaimInProgress {
		t.Fatalf("after rollback state = %v, want still in progress", claim.State)
	}

	if err := f.idempotency.Complete(ctx, scope, lease, "fp", application.StoredResponse{StatusCode: 201, Body: []byte(`{"outcome":"created"}`)}); err != nil {
		t.Fatal(err)
	}
	claim, err := f.idempotency.Claim(ctx, scope, "other-fp")
	if err != nil || claim.State != application.ClaimCompleted || claim.Fingerprint != "fp" || claim.Response.StatusCode != 201 {
		t.Fatalf("replay claim = %+v %v", claim, err)
	}
	if err := f.idempotency.Complete(ctx, scope, lease, "fp", application.StoredResponse{StatusCode: 201, Body: []byte(`{}`)}); !errors.Is(err, domain.ErrTransient) {
		t.Fatalf("second complete = %v, want lost lease", err)
	}
}

func TestIdempotencyExpiredLeaseIsReclaimedAndReleaseFreesTheKey(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	short := paypg.NewIdempotencyStore(f.pool, 50*time.Millisecond, 0)
	scope := application.IdempotencyScope{Actor: domain.UserID(uuid.NewString()), Operation: application.CreatePaymentOperation, Key: "key-2"}

	first, err := short.Claim(ctx, scope, "fp")
	if err != nil || first.State != application.ClaimAcquired {
		t.Fatalf("first = %+v %v", first, err)
	}
	time.Sleep(120 * time.Millisecond)
	second, err := short.Claim(ctx, scope, "fp")
	if err != nil || second.State != application.ClaimAcquired || second.LeaseID == first.LeaseID {
		t.Fatalf("reclaim = %+v %v", second, err)
	}
	if err := short.Complete(ctx, scope, first.LeaseID, "fp", application.StoredResponse{StatusCode: 201, Body: []byte(`{}`)}); !errors.Is(err, domain.ErrTransient) {
		t.Fatalf("stale lease complete = %v", err)
	}
	if err := short.Release(ctx, scope, second.LeaseID, "fp"); err != nil {
		t.Fatal(err)
	}
	third, err := f.idempotency.Claim(ctx, scope, "fp")
	if err != nil || third.State != application.ClaimAcquired {
		t.Fatalf("after release = %+v %v", third, err)
	}
	time.Sleep(10 * time.Millisecond)
	if _, err := f.idempotency.DeleteExpired(ctx, 100); err != nil {
		t.Fatal(err)
	}
}

// TestCreatePaymentRaceHasSingleEffect drives the real use case against
// PostgreSQL: concurrent requests with one Idempotency-Key create exactly one
// payment, one event stream and one outbox message.
func TestCreatePaymentRaceHasSingleEffect(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	screening := testsupport.NewScreening()
	uc := application.NewCreatePayment(application.CreatePaymentDeps{
		Payments: f.repo, Tx: f.tx, Screening: screening, Idempotency: f.idempotency,
		Clock: testsupport.NewClock(at()), IDs: uuidIDs{},
	})
	principal := application.Principal{UserID: domain.UserID(uuid.NewString()), Roles: []application.Role{application.RoleUser}}
	cmd := application.CreatePaymentCommand{IdempotencyKey: "race", Amount: "42.00", Currency: "BRL"}

	const racers = 10
	var wg sync.WaitGroup
	results := make(chan error, racers)
	for range racers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := uc.Execute(ctx, principal, cmd)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	created := 0
	for err := range results {
		switch {
		case err == nil:
			created++
		case errors.Is(err, domain.ErrConflict):
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if created < 1 {
		t.Fatal("no request succeeded")
	}
	var payments, streams, messages int
	if err := f.pool.QueryRow(ctx, `SELECT
		(SELECT COUNT(*) FROM payments WHERE user_id = $1),
		(SELECT COUNT(DISTINCT stream_id) FROM event_store WHERE stream_type = 'Payment'),
		(SELECT COUNT(*) FROM outbox_events)`, string(principal.UserID)).Scan(&payments, &streams, &messages); err != nil {
		t.Fatal(err)
	}
	if payments != 1 || streams != 1 || messages != 1 {
		t.Fatalf("payments=%d streams=%d outbox=%d, want exactly one effect", payments, streams, messages)
	}

	replay, err := uc.Execute(ctx, principal, cmd)
	if err != nil || !replay.Replayed || replay.StatusCode != 201 {
		t.Fatalf("replay = %+v %v", replay, err)
	}
}

type uuidIDs struct{}

func (uuidIDs) NewPaymentID() domain.PaymentID { return domain.PaymentID(uuid.NewString()) }
