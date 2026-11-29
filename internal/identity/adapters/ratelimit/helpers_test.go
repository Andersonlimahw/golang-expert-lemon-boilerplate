package ratelimit

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// uniqueSuffix returns a random 1–254 value for unique test keys.
func uniqueSuffix() string {
	var b [1]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return fmt.Sprintf("%d", int(b[0])%254+1)
}

// hashForTest mirrors the account key derivation.
func hashForTest(email string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(email))))
	return hex.EncodeToString(sum[:])
}
