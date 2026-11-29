package domain

import (
	"errors"
	"time"
)

// Refresh-family failures. Adapters translate them to classified errors.
var (
	ErrTokenNotFound    = errors.New("refresh token not found")
	ErrTokenRevoked     = errors.New("refresh token was already revoked")
	ErrTokenExpired     = errors.New("refresh token is expired")
	ErrFamilyRevoked    = errors.New("refresh token family is revoked")
	ErrConcurrentRotate = errors.New("concurrent refresh token rotation")
)

// Token is one refresh token inside a family. Only the hash is stored.
type Token struct {
	ID        string
	Hash      string
	Revoked   bool
	ExpiresAt time.Time
}

// Family groups the refresh tokens produced by one login. Reusing a rotated
// token revokes every token of the family.
type Family struct {
	ID        string
	UserID    string
	Revoked   bool
	Version   int64
	CreatedAt time.Time
	Tokens    map[string]*Token

	events []Event
}

// StartFamily opens a family with its first refresh token.
func StartFamily(familyID, userID, tokenID, tokenHash string, expiresAt, now time.Time) *Family {
	family := &Family{
		ID:        familyID,
		UserID:    userID,
		Version:   1,
		CreatedAt: now.UTC(),
		Tokens: map[string]*Token{
			tokenHash: {ID: tokenID, Hash: tokenHash, ExpiresAt: expiresAt.UTC()},
		},
	}
	family.events = append(family.events, Event{
		Name:          EventFamilyStarted,
		SchemaVersion: 1,
		OccurredAt:    now.UTC(),
		Data: map[string]any{
			"familyId":  family.ID,
			"userId":    family.UserID,
			"tokenId":   tokenID,
			"tokenHash": tokenHash,
			"expiresAt": expiresAt.UTC(),
		},
	})
	return family
}

// Rehydrate rebuilds a family from persisted state.
func Rehydrate(familyID, userID string, revoked bool, version int64, createdAt time.Time, tokens []Token) *Family {
	family := &Family{
		ID:        familyID,
		UserID:    userID,
		Revoked:   revoked,
		Version:   version,
		CreatedAt: createdAt.UTC(),
		Tokens:    make(map[string]*Token, len(tokens)),
	}
	for index := range tokens {
		token := tokens[index]
		token.ExpiresAt = token.ExpiresAt.UTC()
		family.Tokens[token.Hash] = &token
	}
	return family
}

// Rotate consumes oldHash and issues newHash. A revoked token means reuse:
// the caller must revoke the whole family.
func (f *Family) Rotate(oldHash, newHash, newTokenID string, newExpiresAt, now time.Time) error {
	if f.Revoked {
		return ErrFamilyRevoked
	}
	existing, ok := f.Tokens[oldHash]
	if !ok {
		return ErrTokenNotFound
	}
	if existing.Revoked {
		return ErrTokenRevoked
	}
	if !existing.ExpiresAt.After(now) {
		return ErrTokenExpired
	}
	if _, duplicate := f.Tokens[newHash]; duplicate {
		return ErrConcurrentRotate
	}

	existing.Revoked = true
	f.Tokens[newHash] = &Token{ID: newTokenID, Hash: newHash, ExpiresAt: newExpiresAt.UTC()}
	// Rotation raises two events: the new token and the revoked old token.
	f.Version += 2
	f.events = append(f.events,
		Event{
			Name:          EventTokenRotated,
			SchemaVersion: 1,
			OccurredAt:    now.UTC(),
			Data: map[string]any{
				"familyId":   f.ID,
				"userId":     f.UserID,
				"oldTokenId": existing.ID,
				"newTokenId": newTokenID,
				"expiresAt":  newExpiresAt.UTC(),
			},
		},
		Event{
			Name:          EventTokenRevoked,
			SchemaVersion: 1,
			OccurredAt:    now.UTC(),
			Data: map[string]any{
				"familyId": f.ID,
				"tokenId":  existing.ID,
				"reason":   "Rotated",
			},
		},
	)
	return nil
}

// RevokeToken invalidates a single token without touching its siblings. It is
// used when a token expires, matching the reference behavior.
func (f *Family) RevokeToken(tokenHash, reason string, now time.Time) error {
	token, ok := f.Tokens[tokenHash]
	if !ok {
		return ErrTokenNotFound
	}
	if token.Revoked {
		return nil
	}
	token.Revoked = true
	f.Version++
	f.events = append(f.events, Event{
		Name:          EventTokenRevoked,
		SchemaVersion: 1,
		OccurredAt:    now.UTC(),
		Data: map[string]any{
			"familyId": f.ID,
			"tokenId":  token.ID,
			"reason":   reason,
		},
	})
	return nil
}

// RevokeFamily invalidates every token of the family once.
func (f *Family) RevokeFamily(reason string, now time.Time) {
	if f.Revoked {
		return
	}
	f.Revoked = true
	f.Version++
	for _, token := range f.Tokens {
		token.Revoked = true
	}
	f.events = append(f.events, Event{
		Name:          EventFamilyRevoked,
		SchemaVersion: 1,
		OccurredAt:    now.UTC(),
		Data: map[string]any{
			"familyId": f.ID,
			"userId":   f.UserID,
			"reason":   reason,
		},
	})
}

// Events returns the events raised since the last persistence boundary.
func (f *Family) Events() []Event { return f.events }

// ClearEvents drops persisted events from the aggregate.
func (f *Family) ClearEvents() { f.events = nil }
