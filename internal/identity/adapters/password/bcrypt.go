// Package password implements the PasswordHasher port with BCrypt.
package password

import (
	"fmt"

	"golang.org/x/crypto/bcrypt"
)

// Hasher uses the reference work factor (BCrypt cost 10 by default).
type Hasher struct {
	cost int
}

// New builds a hasher. A cost outside BCrypt's supported range is rejected at
// startup rather than at the first registration.
func New(cost int) (*Hasher, error) {
	if cost < bcrypt.MinCost || cost > bcrypt.MaxCost {
		return nil, fmt.Errorf("password: bcrypt cost %d out of range", cost)
	}
	return &Hasher{cost: cost}, nil
}

// Hash derives a BCrypt hash. It must run outside database transactions.
func (h *Hasher) Hash(password string) (string, error) {
	digest, err := bcrypt.GenerateFromPassword([]byte(password), h.cost)
	if err != nil {
		return "", err
	}
	return string(digest), nil
}

// Compare reports whether password matches hash.
func (h *Hasher) Compare(hash, password string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) == nil
}
