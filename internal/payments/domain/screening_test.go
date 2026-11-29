package domain

import (
	"errors"
	"testing"
)

func TestScreeningPolicy(t *testing.T) {
	tests := []struct {
		name            string
		decision        ScreeningDecision
		wantDisposition Disposition
		wantReason      string
	}{
		{"clear", ScreeningCleared(), DispositionCreatePending, ""},
		{"decline", ScreeningDeclined("velocity"), DispositionReject, "velocity"},
		{"unavailable", ScreeningNotAvailable("timeout"), DispositionHoldForReview, "timeout"},
		{"unavailable without reason", ScreeningNotAvailable("  "), DispositionHoldForReview, DefaultScreeningUnavailableReason},
		{"unknown outcome fails safe", ScreeningDecision{Outcome: "MAYBE"}, DispositionHoldForReview, DefaultScreeningUnavailableReason},
		{"zero value fails safe", ScreeningDecision{}, DispositionHoldForReview, DefaultScreeningUnavailableReason},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			disposition, reason := ScreeningPolicy(tc.decision)
			if disposition != tc.wantDisposition || reason != tc.wantReason {
				t.Fatalf("policy = %v %q, want %v %q", disposition, reason, tc.wantDisposition, tc.wantReason)
			}
		})
	}
}

func TestNewScreenedPayment(t *testing.T) {
	money := mustMoney(t)
	clear, err := NewScreenedPayment(pid, owner, money, "", ScreeningCleared(), t0)
	if err != nil || clear.Status() != StatusPending {
		t.Fatalf("clear = %v, %v", clear, err)
	}
	held, err := NewScreenedPayment(pid, owner, money, "", ScreeningNotAvailable("circuit open"), t0)
	if err != nil || held.Status() != StatusUnderReview || held.HeldReason() != "circuit open" {
		t.Fatalf("held = %v, %v", held, err)
	}
	declined, err := NewScreenedPayment(pid, owner, money, "", ScreeningDeclined("secret fraud rule 42"), t0)
	if declined != nil || !errors.Is(err, ErrDeclined) {
		t.Fatalf("decline = %v, %v", declined, err)
	}
	if err.Error() != DeclinedPublicMessage {
		t.Fatalf("decline message leaks details: %q", err.Error())
	}
}
