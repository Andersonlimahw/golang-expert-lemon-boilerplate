package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/postgres"
)

// Queries reads the synchronous payments projection.
type Queries struct {
	db postgres.DBTX
}

var _ application.PaymentQueries = (*Queries)(nil)

// NewQueries builds the read side over db.
func NewQueries(db postgres.DBTX) *Queries {
	if db == nil {
		panic("payments/postgres: NewQueries needs a database")
	}
	return &Queries{db: db}
}

const viewColumns = `id::text, user_id::text, amount::text, currency, description, status, created_at, updated_at, version`

// FindByID returns one payment view.
func (q *Queries) FindByID(ctx context.Context, id domain.PaymentID) (application.PaymentView, error) {
	if _, err := uuid.Parse(string(id)); err != nil {
		return application.PaymentView{}, domain.NewError(domain.ErrNotFound, "Payment not found: "+string(id))
	}
	view, err := scanView(q.db.QueryRow(ctx, `SELECT `+viewColumns+` FROM payments WHERE id = $1::uuid`, string(id)))
	if errors.Is(err, pgx.ErrNoRows) {
		return application.PaymentView{}, domain.NewError(domain.ErrNotFound, "Payment not found: "+string(id))
	}
	return view, err
}

// ListByOwner pages the owner's payments.
func (q *Queries) ListByOwner(ctx context.Context, owner domain.UserID, page application.PageRequest) ([]application.PaymentView, int64, error) {
	return q.list(ctx, "user_id = $1::uuid", string(owner), page)
}

// ListByStatus pages payments in one status.
func (q *Queries) ListByStatus(ctx context.Context, status domain.Status, page application.PageRequest) ([]application.PaymentView, int64, error) {
	return q.list(ctx, "status = $1", string(status), page)
}

func (q *Queries) list(ctx context.Context, where, arg string, page application.PageRequest) ([]application.PaymentView, int64, error) {
	order := "created_at DESC, id DESC"
	if page.Sort == application.SortCreatedAtAsc {
		order = "created_at ASC, id ASC"
	}
	var total int64
	if err := q.db.QueryRow(ctx, `SELECT COUNT(*) FROM payments WHERE `+where, arg).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("payments: count: %w", err)
	}
	if total == 0 || int64(page.Offset()) >= total {
		return []application.PaymentView{}, total, nil
	}
	rows, err := q.db.Query(ctx,
		`SELECT `+viewColumns+` FROM payments WHERE `+where+` ORDER BY `+order+` LIMIT $2 OFFSET $3`,
		arg, page.Size, page.Offset())
	if err != nil {
		return nil, 0, fmt.Errorf("payments: list: %w", err)
	}
	defer rows.Close()
	views := make([]application.PaymentView, 0, page.Size)
	for rows.Next() {
		view, err := scanView(rows)
		if err != nil {
			return nil, 0, err
		}
		views = append(views, view)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("payments: list rows: %w", err)
	}
	return views, total, nil
}

func scanView(row pgx.Row) (application.PaymentView, error) {
	var (
		view                 application.PaymentView
		id, userID, amount   string
		status               string
		description          *string
		createdAt, updatedAt time.Time
	)
	if err := row.Scan(&id, &userID, &amount, &view.Currency, &description, &status, &createdAt, &updatedAt, &view.Version); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return view, err
		}
		return view, fmt.Errorf("payments: scan view: %w", err)
	}
	view.ID = domain.PaymentID(id)
	view.UserID = domain.UserID(userID)
	view.Amount = json.Number(amount)
	view.Description = description
	view.Status = domain.Status(status)
	view.CreatedAt = createdAt.UTC()
	view.UpdatedAt = updatedAt.UTC()
	return view, nil
}
