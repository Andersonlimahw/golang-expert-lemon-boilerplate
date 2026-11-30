// Package postgres stores wrapped per-user encryption keys in the shared
// schema. It never caches decrypted keys.
package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/privacy"
)

const destroyedKEKID = "none"

type Keys struct{ keks privacy.KEKs }

func NewKeys(keks privacy.KEKs) *Keys { return &Keys{keks: keks} }

func (k *Keys) KeyForWrite(ctx context.Context, tx privacy.Transaction, userID uuid.UUID) ([]byte, bool, error) {
	row, found, err := load(ctx, tx, userID, true, false)
	if err != nil {
		return nil, false, err
	}
	if !found {
		dek, err := privacy.NewDataKey()
		if err != nil {
			return nil, false, err
		}
		defer wipe(dek)
		kekID, kek, err := k.keks.Active()
		if err != nil {
			return nil, false, err
		}
		defer wipe(kek)
		sealed, err := privacy.Seal(kek, dek, wrapAAD(userID, kekID))
		if err != nil {
			return nil, false, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO user_crypto_keys (user_id, encrypted_data_key, kek_id, algorithm)
			VALUES ($1, $2, $3, $4) ON CONFLICT (user_id) DO NOTHING`, userID, sealed, kekID, privacy.Algorithm); err != nil {
			return nil, false, fmt.Errorf("privacy/postgres: insert user key: %w", err)
		}
		row, found, err = load(ctx, tx, userID, true, false)
		if err != nil {
			return nil, false, err
		}
		if !found {
			return nil, false, fmt.Errorf("privacy/postgres: key row vanished for user %s", userID)
		}
	}
	if row.destroyed {
		return nil, false, nil
	}
	dek, err := k.unwrap(userID, row)
	return dek, err == nil, err
}

func (k *Keys) KeyForRead(ctx context.Context, db privacy.QueryRower, userID uuid.UUID) ([]byte, bool, error) {
	row, found, err := load(ctx, db, userID, false, false)
	if err != nil || !found || row.destroyed {
		return nil, false, err
	}
	dek, err := k.unwrap(userID, row)
	return dek, err == nil, err
}

// Destroy locks the key row. If a writer created the row first, this waits for
// that append to commit; if erasure wins first, later writers observe the
// durable destroyed-key tombstone and cannot recreate it.
func (k *Keys) Destroy(ctx context.Context, tx privacy.Transaction, userID uuid.UUID, now time.Time) error {
	row, found, err := load(ctx, tx, userID, true, true)
	if err != nil {
		return err
	}
	if found {
		if row.destroyed {
			return nil
		}
		if _, err := tx.Exec(ctx, `UPDATE user_crypto_keys
			SET encrypted_data_key = ''::bytea, kek_id = $2, destroyed_at = $3
			WHERE user_id = $1 AND destroyed_at IS NULL`, userID, destroyedKEKID, now.UTC()); err != nil {
			return fmt.Errorf("privacy/postgres: destroy user key: %w", err)
		}
		return nil
	}
	if _, err := tx.Exec(ctx, `INSERT INTO user_crypto_keys (user_id, encrypted_data_key, kek_id, algorithm, destroyed_at)
		VALUES ($1, ''::bytea, $2, $3, $4) ON CONFLICT (user_id) DO NOTHING`, userID, destroyedKEKID, privacy.Algorithm, now.UTC()); err != nil {
		return fmt.Errorf("privacy/postgres: persist destroyed-key tombstone: %w", err)
	}
	// A concurrent writer may have won the insert; lock and destroy its row.
	row, found, err = load(ctx, tx, userID, true, true)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("privacy/postgres: key tombstone vanished for user %s", userID)
	}
	if row.destroyed {
		return nil
	}
	_, err = tx.Exec(ctx, `UPDATE user_crypto_keys SET encrypted_data_key = ''::bytea, kek_id = $2, destroyed_at = $3
		WHERE user_id = $1 AND destroyed_at IS NULL`, userID, destroyedKEKID, now.UTC())
	if err != nil {
		return fmt.Errorf("privacy/postgres: destroy concurrent user key: %w", err)
	}
	return nil
}

type keyRow struct {
	sealed    []byte
	kekID     string
	destroyed bool
}

func load(ctx context.Context, db privacy.QueryRower, userID uuid.UUID, lock, forUpdate bool) (keyRow, bool, error) {
	query := `SELECT encrypted_data_key, kek_id, destroyed_at IS NOT NULL FROM user_crypto_keys WHERE user_id = $1`
	if lock {
		if forUpdate {
			query += ` FOR UPDATE`
		} else {
			query += ` FOR SHARE`
		}
	}
	var row keyRow
	err := db.QueryRow(ctx, query, userID).Scan(&row.sealed, &row.kekID, &row.destroyed)
	if err == nil {
		return row, true, nil
	}
	if err == pgx.ErrNoRows {
		return keyRow{}, false, nil
	}
	return keyRow{}, false, fmt.Errorf("privacy/postgres: read user key: %w", err)
}

func (k *Keys) unwrap(userID uuid.UUID, row keyRow) ([]byte, error) {
	kek, ok := k.keks.Find(row.kekID)
	if !ok {
		return nil, fmt.Errorf("privacy/postgres: unknown KEK id %q; configure LGPD_KEK_BASE64 or LGPD_PREVIOUS_KEK_BASE64", row.kekID)
	}
	defer wipe(kek)
	dek, err := privacy.Open(kek, row.sealed, wrapAAD(userID, row.kekID))
	if err != nil {
		return nil, fmt.Errorf("privacy/postgres: wrapped DEK integrity check failed for user %s", userID)
	}
	return dek, nil
}

func wrapAAD(userID uuid.UUID, kekID string) []byte {
	return []byte("lgpd-dek|" + userID.String() + "|" + kekID)
}

func wipe(value []byte) {
	for i := range value {
		value[i] = 0
	}
}
