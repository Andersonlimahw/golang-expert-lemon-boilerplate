// Package id generates opaque identifiers and tokens. Only the standard
// library is used so pure domain code can depend on it.
package id

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
)

// NewUUID returns a random RFC 4122 version 4 UUID string.
func NewUUID() string {
	var b [16]byte
	mustRead(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%s-%s-%s-%s-%s",
		hex.EncodeToString(b[0:4]),
		hex.EncodeToString(b[4:6]),
		hex.EncodeToString(b[6:8]),
		hex.EncodeToString(b[8:10]),
		hex.EncodeToString(b[10:16]),
	)
}

// NewOpaqueToken returns a 256-bit URL-safe token, matching the reference's
// 32 random bytes without padding.
func NewOpaqueToken() string {
	var b [32]byte
	mustRead(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func mustRead(b []byte) {
	if _, err := rand.Read(b); err != nil {
		// Without a secure entropy source, tokens and identifiers are unsafe.
		panic(fmt.Sprintf("crypto/rand unavailable: %v", err))
	}
}
