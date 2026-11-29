// Package maintenance coordinates serving instances with offline rebuilds.
package maintenance

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

const lockKey int64 = 0x5041594d454e5453

var ErrServingInstances = errors.New("maintenance: rebuild requires all serving instances to stop")

type Guard struct {
	conn   *pgxpool.Conn
	shared bool
}

func AcquireServing(ctx context.Context, pool *pgxpool.Pool) (*Guard, error) {
	return acquire(ctx, pool, true)
}

func AcquireRebuild(ctx context.Context, pool *pgxpool.Pool) (*Guard, error) {
	return acquire(ctx, pool, false)
}

func acquire(ctx context.Context, pool *pgxpool.Pool, shared bool) (*Guard, error) {
	if pool == nil {
		return nil, errors.New("maintenance: database pool is required")
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("maintenance: reserve database session: %w", err)
	}
	function := "pg_try_advisory_lock"
	if shared {
		function = "pg_try_advisory_lock_shared"
	}
	var acquired bool
	if err := conn.QueryRow(ctx, "SELECT "+function+"($1)", lockKey).Scan(&acquired); err != nil {
		conn.Release()
		return nil, fmt.Errorf("maintenance: acquire lock: %w", err)
	}
	if !acquired {
		conn.Release()
		if shared {
			return nil, errors.New("maintenance: projection rebuild is in progress")
		}
		return nil, ErrServingInstances
	}
	return &Guard{conn: conn, shared: shared}, nil
}

func (g *Guard) Close() error {
	if g == nil || g.conn == nil {
		return nil
	}
	function := "pg_advisory_unlock"
	if g.shared {
		function = "pg_advisory_unlock_shared"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var released bool
	err := g.conn.QueryRow(ctx, "SELECT "+function+"($1)", lockKey).Scan(&released)
	if err != nil {
		// Never return a session with an uncertain advisory-lock state to the
		// pool. Closing the detached connection releases any lock still held.
		conn := g.conn.Hijack()
		g.conn = nil
		closeCtx, closeCancel := context.WithTimeout(context.Background(), time.Second)
		defer closeCancel()
		if closeErr := conn.Close(closeCtx); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("discard locked connection: %w", closeErr))
		}
		return fmt.Errorf("maintenance: release lock: %w", err)
	}
	g.conn.Release()
	g.conn = nil
	if !released {
		return errors.New("maintenance: lock was not held by this session")
	}
	return nil
}
