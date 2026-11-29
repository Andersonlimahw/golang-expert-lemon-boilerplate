package postgres

import (
	"context"
	"testing"
)

func TestOpenPoolRejectsMissingURL(t *testing.T) {
	_, err := OpenPool(context.Background(), " \t")
	if err == nil || err.Error() != "DATABASE_URL is required" {
		t.Fatalf("OpenPool() error = %v, want missing URL error", err)
	}
}

func TestOpenPoolDoesNotExposeInvalidURL(t *testing.T) {
	_, err := OpenPool(context.Background(), "postgres://user:secret@[invalid")
	if err == nil || err.Error() != "DATABASE_URL is invalid" {
		t.Fatalf("OpenPool() error = %v, want generic invalid URL error", err)
	}
	if got := err.Error(); got == "" || contains(got, "secret") {
		t.Fatalf("error exposes DSN material: %q", got)
	}
}

func contains(value, part string) bool {
	for i := 0; i+len(part) <= len(value); i++ {
		if value[i:i+len(part)] == part {
			return true
		}
	}
	return false
}
