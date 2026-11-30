package application

import (
	"context"
	"log/slog"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
)

func invalidatePaymentCache(ctx context.Context, cache PaymentCache, id domain.PaymentID) {
	if cache == nil {
		return
	}
	if err := cache.Invalidate(ctx, id); err != nil {
		// The payment transaction has already committed. Redis is an optional
		// optimization and must not turn a successful payment into a failed HTTP
		// response; the configured TTL bounds any stale entry.
		slog.WarnContext(ctx, "payment cache invalidation failed after commit", "payment_id", id, "error", err)
	}
}
