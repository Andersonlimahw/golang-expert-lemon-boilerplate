package postgres

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

type txKey struct{}

// Transactor runs a function in one transaction carried by its context, so
// adapters of several modules called with that context join it. A nested
// WithinTx joins the outer transaction instead of opening a second one.
type Transactor struct {
	db TxBeginner
}

// NewTransactor returns a Transactor over db (normally the pgxpool.Pool).
func NewTransactor(db TxBeginner) *Transactor {
	if db == nil {
		panic("postgres: NewTransactor needs a database")
	}
	return &Transactor{db: db}
}

// WithinTx commits when fn returns nil and rolls back otherwise.
func (t *Transactor) WithinTx(ctx context.Context, fn func(ctx context.Context) error) error {
	if _, ok := TxFrom(ctx); ok {
		return fn(ctx)
	}
	return WithTx(ctx, t.db, func(tx pgx.Tx) error {
		return fn(context.WithValue(ctx, txKey{}, tx))
	})
}

// TxFrom returns the transaction carried by ctx, if any.
func TxFrom(ctx context.Context) (pgx.Tx, bool) {
	tx, ok := ctx.Value(txKey{}).(pgx.Tx)
	return tx, ok && tx != nil
}

// InTx runs fn in the transaction carried by ctx or, when there is none, in a
// new transaction on db. Write adapters use it so they always commit their
// statements atomically and still join a caller's unit of work.
func InTx(ctx context.Context, db TxBeginner, fn func(tx pgx.Tx) error) error {
	if tx, ok := TxFrom(ctx); ok {
		return fn(tx)
	}
	if db == nil {
		return errors.New("postgres: no transaction in context and no database")
	}
	return WithTx(ctx, db, fn)
}
