package application_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/testsupport"
)

func TestCreateScreeningOutcomes(t *testing.T) {
	tests := []struct {
		name       string
		decision   domain.ScreeningDecision
		err        error
		wantStatus domain.Status
		wantEvent  string
	}{
		{"clear creates pending", domain.ScreeningCleared(), nil, domain.StatusPending, domain.EventPaymentInitiated},
		{"outage holds for review", domain.ScreeningNotAvailable("circuit open"), nil, domain.StatusUnderReview, domain.EventPaymentHeldForReview},
		{"screening error holds for review", domain.ScreeningCleared(), errors.New("timeout"), domain.StatusUnderReview, domain.EventPaymentHeldForReview},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.screening.Set(tc.decision, tc.err)
			result, err := h.create.Execute(context.Background(), alice, cmd(" key-1 ", "10", " brl ", "Coffee"))
			if err != nil {
				t.Fatal(err)
			}
			view := result.Payment
			if result.StatusCode != application.StatusCreated || result.Replayed {
				t.Fatalf("result = %+v", result)
			}
			if view.Status != tc.wantStatus || view.Amount != "10.00" || view.Currency != "BRL" ||
				view.UserID != alice.UserID || view.Version != 0 || view.Description == nil || *view.Description != "Coffee" {
				t.Fatalf("view = %+v", view)
			}
			if !view.CreatedAt.Equal(start.Truncate(time.Microsecond)) {
				t.Fatalf("createdAt = %s, want microsecond-truncated clock", view.CreatedAt)
			}
			if names := h.payments.StreamNames(view.ID); len(names) != 1 || names[0] != tc.wantEvent {
				t.Fatalf("stream = %v", names)
			}
			stored, err := h.get.Execute(context.Background(), alice, view.ID)
			if err != nil || !sameView(stored, view) {
				t.Fatalf("projection = %+v, %v; want %+v", stored, err, view)
			}
			if h.screening.Calls() != 1 || h.screening.CallsInTx() != 0 {
				t.Fatalf("screening calls = %d, inside tx = %d", h.screening.Calls(), h.screening.CallsInTx())
			}
			if h.idem.CompletesOutsideTx() != 0 || h.tx.Commits() != 1 {
				t.Fatalf("idempotency completion must commit with the payment (outside tx %d, commits %d)",
					h.idem.CompletesOutsideTx(), h.tx.Commits())
			}
		})
	}
}

func TestCreateDeclineIsGenericAndIdempotent(t *testing.T) {
	h := newHarness(t)
	h.screening.Set(domain.ScreeningDeclined("rule 42: card velocity"), nil)
	result, err := h.create.Execute(context.Background(), alice, cmd("decline", "10.00", "BRL", ""))
	requireKind(t, err, domain.ErrDeclined, domain.DeclinedPublicMessage)
	if result.StatusCode != application.StatusDeclined || result.Replayed {
		t.Fatalf("result = %+v", result)
	}
	if strings.Contains(err.Error(), "velocity") {
		t.Fatal("decline leaked fraud details")
	}
	if h.payments.Count() != 0 {
		t.Fatal("a declined payment must not be stored")
	}

	h.screening.Set(domain.ScreeningCleared(), nil)
	replayed, err := h.create.Execute(context.Background(), alice, cmd("decline", "10", "brl", ""))
	requireKind(t, err, domain.ErrDeclined, domain.DeclinedPublicMessage)
	if !replayed.Replayed || replayed.StatusCode != application.StatusDeclined {
		t.Fatalf("replayed decline = %+v", replayed)
	}
	if h.screening.Calls() != 1 || h.idem.Releases() != 0 {
		t.Fatalf("replay must not screen again or release (calls %d, releases %d)", h.screening.Calls(), h.idem.Releases())
	}
}

func TestCreateValidationNeverClaimsTheKey(t *testing.T) {
	tests := []struct {
		name    string
		command application.CreatePaymentCommand
		message string
	}{
		{"missing key", cmd("", "10", "BRL", ""), "Idempotency-Key header is required for payment creation"},
		{"blank key", cmd(" \t ", "10", "BRL", ""), "Idempotency-Key header is required for payment creation"},
		{"key too long", cmd(strings.Repeat("k", 121), "10", "BRL", ""), "Idempotency-Key header must not exceed 120 characters"},
		{"key too long after multibyte", cmd(strings.Repeat("é", 121), "10", "BRL", ""), "Idempotency-Key header must not exceed 120 characters"},
		{"amount below minimum", cmd("k", "0.004", "BRL", ""), "Amount must be at least 0.01"},
		{"negative amount", cmd("k", "-5", "BRL", ""), "Amount must be at least 0.01"},
		{"malformed amount", cmd("k", "ten", "BRL", ""), "Amount must be a decimal number"},
		{"bad currency", cmd("k", "10", "BR", ""), "Currency must be a 3-letter ISO code"},
		{"long description", cmd("k", "10", "BRL", strings.Repeat("d", 256)), "Description must not exceed 255 characters"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			_, err := h.create.Execute(context.Background(), alice, tc.command)
			requireKind(t, err, domain.ErrValidation, tc.message)
			if h.idem.Claims() != 0 || h.screening.Calls() != 0 || h.payments.Count() != 0 {
				t.Fatalf("validation must happen before claim/screening (claims %d, calls %d)", h.idem.Claims(), h.screening.Calls())
			}
		})
	}
}

func TestCreateKeyLengthBoundary(t *testing.T) {
	h := newHarness(t)
	key := strings.Repeat("k", 120)
	result, err := h.create.Execute(context.Background(), alice, cmd("  "+key+"  ", "1", "BRL", ""))
	if err != nil {
		t.Fatal(err)
	}
	scope := application.IdempotencyScope{Actor: alice.UserID, Operation: application.CreatePaymentOperation, Key: key}
	if !h.idem.Has(scope) || result.Replayed {
		t.Fatal("the trimmed 120-character key must be stored")
	}
}

func TestCreateRoleGate(t *testing.T) {
	for _, principal := range []application.Principal{reviewer, nobody, {Roles: []application.Role{application.RoleUser}}} {
		h := newHarness(t)
		_, err := h.create.Execute(context.Background(), principal, cmd("k", "10", "BRL", ""))
		requireKind(t, err, domain.ErrForbidden, "")
		if h.idem.Claims() != 0 {
			t.Fatal("a forbidden caller must not claim keys")
		}
	}
	h := newHarness(t)
	if _, err := h.create.Execute(context.Background(), admin, cmd("k", "10", "BRL", "")); err != nil {
		t.Fatalf("ADMIN may create: %v", err)
	}
}

func TestCreateReplayAndConflict(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	first, err := h.create.Execute(ctx, alice, cmd("same", "10", "brl", "Same charge"))
	if err != nil {
		t.Fatal(err)
	}

	t.Run("equivalent canonical request replays", func(t *testing.T) {
		replayed, err := h.create.Execute(ctx, alice, cmd(" same ", "10.000", "BRL", "Same charge"))
		if err != nil {
			t.Fatal(err)
		}
		if !replayed.Replayed || replayed.StatusCode != application.StatusCreated || !sameView(replayed.Payment, first.Payment) {
			t.Fatalf("replay = %+v, want %+v", replayed, first)
		}
		if h.payments.Count() != 1 || h.screening.Calls() != 1 {
			t.Fatal("a replay must not create or screen again")
		}
	})
	t.Run("different amount conflicts", func(t *testing.T) {
		_, err := h.create.Execute(ctx, alice, cmd("same", "11", "BRL", "Same charge"))
		requireKind(t, err, domain.ErrConflict, "Idempotency key payload mismatch for key: same")
	})
	t.Run("different description conflicts", func(t *testing.T) {
		_, err := h.create.Execute(ctx, alice, cmd("same", "10", "BRL", "Other"))
		requireKind(t, err, domain.ErrConflict, "Idempotency key payload mismatch for key: same")
	})
	t.Run("key is scoped by actor", func(t *testing.T) {
		other, err := h.create.Execute(ctx, bob, cmd("same", "10", "BRL", "Same charge"))
		if err != nil || other.Replayed || other.Payment.ID == first.Payment.ID {
			t.Fatalf("other actor = %+v, %v", other, err)
		}
	})
	t.Run("expired key starts a new payment", func(t *testing.T) {
		h.clock.Advance(testsupport.CompletedTTL + time.Second)
		again, err := h.create.Execute(ctx, alice, cmd("same", "11", "BRL", "Same charge"))
		if err != nil || again.Replayed || again.Payment.ID == first.Payment.ID || again.Payment.Amount != "11.00" {
			t.Fatalf("after expiry = %+v, %v", again, err)
		}
	})
}

func TestReplayKeepsOriginalUnderReviewBody(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	held := h.mustCreateHeld(t, alice, "held")

	if _, err := h.review.Execute(ctx, admin, held.ID, "APPROVE"); err != nil {
		t.Fatal(err)
	}
	current, err := h.get.Execute(ctx, alice, held.ID)
	if err != nil || current.Status != domain.StatusPending {
		t.Fatalf("after approve = %+v, %v", current, err)
	}

	replayed, err := h.create.Execute(ctx, alice, cmd("held", "10.00", "BRL", "charge held"))
	if err != nil {
		t.Fatal(err)
	}
	if !replayed.Replayed || replayed.StatusCode != application.StatusCreated ||
		replayed.Payment.Status != domain.StatusUnderReview || !sameView(replayed.Payment, held) {
		t.Fatalf("replay = %+v, want original %+v", replayed, held)
	}
	if _, err := h.confirm.Execute(ctx, alice, held.ID); err != nil {
		t.Fatalf("approved payment must be confirmable: %v", err)
	}
}

func TestCreateInFlightKeyConflictsUntilLeaseExpires(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	scope := application.IdempotencyScope{Actor: alice.UserID, Operation: application.CreatePaymentOperation, Key: "inflight"}
	money, _ := domain.NewMoney("10", "BRL")
	fingerprint := application.Fingerprint(alice.UserID, application.CreatePaymentOperation, money, "")
	if _, err := h.idem.Claim(ctx, scope, fingerprint); err != nil {
		t.Fatal(err)
	}

	_, err := h.create.Execute(ctx, alice, cmd("inflight", "10", "BRL", ""))
	requireKind(t, err, domain.ErrConflict, "Concurrent request in progress for idempotency key: inflight")
	_, err = h.create.Execute(ctx, alice, cmd("inflight", "99", "BRL", ""))
	requireKind(t, err, domain.ErrConflict, "Concurrent request in progress for idempotency key: inflight")
	if h.payments.Count() != 0 {
		t.Fatal("an in-flight key must not create")
	}

	h.clock.Advance(testsupport.ProcessingTTL + time.Second)
	result, err := h.create.Execute(ctx, alice, cmd("inflight", "10", "BRL", ""))
	if err != nil || result.Replayed {
		t.Fatalf("expired lease must be reclaimed: %+v, %v", result, err)
	}
}

func TestCreateFailureReleasesKey(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	h.payments.SaveErr = errors.New("database down")
	_, err := h.create.Execute(ctx, alice, cmd("retry", "10", "BRL", ""))
	if err == nil || !strings.Contains(err.Error(), "database down") {
		t.Fatalf("error = %v", err)
	}
	if h.idem.Releases() != 1 || h.tx.Rollbacks() != 1 || h.payments.Count() != 0 {
		t.Fatalf("releases %d rollbacks %d payments %d", h.idem.Releases(), h.tx.Rollbacks(), h.payments.Count())
	}
	scope := application.IdempotencyScope{Actor: alice.UserID, Operation: application.CreatePaymentOperation, Key: "retry"}
	if h.idem.Has(scope) {
		t.Fatal("the key must be free after a failed create")
	}

	h.payments.SaveErr = nil
	result, err := h.create.Execute(ctx, alice, cmd("retry", "10", "BRL", ""))
	if err != nil || result.Replayed || h.payments.Count() != 1 {
		t.Fatalf("retry = %+v, %v", result, err)
	}
}

func TestCreateLostLeaseRollsBackThePayment(t *testing.T) {
	h := newHarness(t)
	ctx := context.Background()
	// The screening call outlives the processing lease; another request
	// reclaims the key before this one tries to complete.
	h.screening.Hook = func(context.Context, application.ScreeningRequest) {
		if h.screening.Calls() == 1 {
			h.clock.Advance(testsupport.ProcessingTTL + time.Second)
			if _, err := h.create.Execute(ctx, alice, cmd("slow", "10", "BRL", "")); err != nil {
				t.Errorf("reclaiming request failed: %v", err)
			}
		}
	}
	_, err := h.create.Execute(ctx, alice, cmd("slow", "10", "BRL", ""))
	requireKind(t, err, domain.ErrTransient, "")
	if h.payments.Count() != 1 {
		t.Fatalf("only the reclaiming request's payment may persist, got %d", h.payments.Count())
	}
	replayed, err := h.create.Execute(ctx, alice, cmd("slow", "10", "BRL", ""))
	if err != nil || !replayed.Replayed {
		t.Fatalf("the surviving outcome must replay: %+v, %v", replayed, err)
	}
}

func TestConcurrentIdenticalRequestsHaveOneCreator(t *testing.T) {
	const callers = 16
	h := newHarness(t)
	ctx := context.Background()
	release := make(chan struct{})
	h.screening.Hook = func(context.Context, application.ScreeningRequest) { <-release }

	type outcome struct {
		result application.CreatePaymentResult
		err    error
	}
	results := make(chan outcome, callers)
	var wg sync.WaitGroup
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			result, err := h.create.Execute(ctx, alice, cmd("race", "25.50", "BRL", "race"))
			results <- outcome{result, err}
		}()
	}

	// The creator blocks inside screening; every other caller must fail fast
	// with the in-flight conflict.
	for range callers - 1 {
		got := <-results
		requireKind(t, got.err, domain.ErrConflict, "Concurrent request in progress for idempotency key: race")
	}
	close(release)
	creator := <-results
	wg.Wait()
	if creator.err != nil || creator.result.Replayed || creator.result.StatusCode != application.StatusCreated {
		t.Fatalf("creator = %+v, %v", creator.result, creator.err)
	}
	if h.payments.Count() != 1 || h.screening.Calls() != 1 {
		t.Fatalf("payments %d screening calls %d, want 1/1", h.payments.Count(), h.screening.Calls())
	}

	// After completion every identical retry replays the same payment.
	var replays sync.WaitGroup
	for range callers {
		replays.Add(1)
		go func() {
			defer replays.Done()
			result, err := h.create.Execute(ctx, alice, cmd("race", "25.5", "brl", "race"))
			if err != nil || !result.Replayed || !sameView(result.Payment, creator.result.Payment) {
				t.Errorf("replay = %+v, %v", result, err)
			}
		}()
	}
	replays.Wait()
	if h.payments.Count() != 1 {
		t.Fatalf("payments = %d after replays", h.payments.Count())
	}
}

func TestFingerprintIsCanonical(t *testing.T) {
	a, _ := domain.NewMoney("10", "brl")
	b, _ := domain.NewMoney("10.00", " BRL")
	c, _ := domain.NewMoney("10.01", "BRL")
	op := application.CreatePaymentOperation
	base := application.Fingerprint(alice.UserID, op, a, "x")
	if base != application.Fingerprint(alice.UserID, op, b, "x") {
		t.Fatal("equivalent requests must share a fingerprint")
	}
	for name, other := range map[string]string{
		"amount":      application.Fingerprint(alice.UserID, op, c, "x"),
		"actor":       application.Fingerprint(bob.UserID, op, a, "x"),
		"operation":   application.Fingerprint(alice.UserID, "payments.other", a, "x"),
		"description": application.Fingerprint(alice.UserID, op, a, "y"),
		"separator":   application.Fingerprint(alice.UserID, op, a, "x\"y"),
	} {
		if other == base {
			t.Fatalf("%s must change the fingerprint", name)
		}
	}
	if len(base) != 64 {
		t.Fatalf("fingerprint %q is not hex SHA-256", base)
	}
}

func TestPaymentViewJSONShape(t *testing.T) {
	h := newHarness(t)
	view := h.mustCreate(t, alice, "json")
	body, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"id", "userId", "amount", "currency", "description", "status", "createdAt", "updatedAt", "version"} {
		if _, ok := fields[name]; !ok {
			t.Fatalf("missing field %s in %s", name, body)
		}
	}
	if len(fields) != 9 || string(fields["amount"]) != "10.00" {
		t.Fatalf("unexpected body %s", body)
	}
	noDescription, err := h.create.Execute(context.Background(), alice, cmd("json-2", "1", "BRL", ""))
	if err != nil {
		t.Fatal(err)
	}
	body, _ = json.Marshal(noDescription.Payment)
	if !strings.Contains(string(body), `"description":null`) {
		t.Fatalf("absent description must be null: %s", body)
	}
}
