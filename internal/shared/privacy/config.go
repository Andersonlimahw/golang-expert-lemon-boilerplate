package privacy

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	DefaultKEKID   = "lgpd-kek-v1"
	EphemeralKEKID = "ephemeral-local"
)

// KEKs contains the active wrapping key and one previous key accepted only
// for reads during rotation. Key bytes are never logged or formatted.
type KEKs struct {
	activeID   string
	active     []byte
	previousID string
	previous   []byte
	ephemeral  bool
}

func LoadKEKs(getenv func(string) string, production bool) (KEKs, error) {
	activeRaw := strings.TrimSpace(getenv("LGPD_KEK_BASE64"))
	activeID := strings.TrimSpace(getenv("LGPD_KEK_ID"))
	if activeID == "" {
		activeID = DefaultKEKID
	}
	previousRaw := strings.TrimSpace(getenv("LGPD_PREVIOUS_KEK_BASE64"))
	previousID := strings.TrimSpace(getenv("LGPD_PREVIOUS_KEK_ID"))
	if previousID == "" {
		previousID = "lgpd-kek-v0"
	}
	if activeRaw == "" {
		if production {
			return KEKs{}, errors.New("LGPD_KEK_BASE64 is required in production")
		}
		if previousRaw != "" {
			return KEKs{}, errors.New("LGPD_PREVIOUS_KEK_BASE64 requires LGPD_KEK_BASE64")
		}
		return ephemeralKEKs()
	}
	active, err := decodeKEK(activeRaw, "LGPD_KEK_BASE64")
	if err != nil {
		return KEKs{}, err
	}
	if !validID(activeID) {
		return KEKs{}, errors.New("LGPD_KEK_ID must contain 1..64 printable ASCII characters")
	}
	keys := KEKs{activeID: activeID, active: active}
	if previousRaw != "" {
		previous, err := decodeKEK(previousRaw, "LGPD_PREVIOUS_KEK_BASE64")
		if err != nil {
			return KEKs{}, err
		}
		if !validID(previousID) || previousID == activeID {
			return KEKs{}, errors.New("LGPD_PREVIOUS_KEK_ID must be valid and differ from LGPD_KEK_ID")
		}
		keys.previousID, keys.previous = previousID, previous
	}
	return keys, nil
}

func ephemeralKEKs() (KEKs, error) {
	ephemeralOnce.Do(func() {
		ephemeralKey = make([]byte, keySize)
		_, ephemeralErr = io.ReadFull(rand.Reader, ephemeralKey)
	})
	if ephemeralErr != nil {
		return KEKs{}, fmt.Errorf("privacy: initialize local ephemeral KEK: %w", ephemeralErr)
	}
	return KEKs{activeID: EphemeralKEKID, active: append([]byte(nil), ephemeralKey...), ephemeral: true}, nil
}

var (
	ephemeralOnce sync.Once
	ephemeralKey  []byte
	ephemeralErr  error
)

func decodeKEK(value, name string) ([]byte, error) {
	key, err := base64.StdEncoding.DecodeString(value)
	if err != nil || len(key) != keySize {
		return nil, fmt.Errorf("%s must be base64 for exactly 32 random bytes", name)
	}
	return key, nil
}

func validID(id string) bool {
	if id == "" || len(id) > 64 || !utf8.ValidString(id) {
		return false
	}
	for _, r := range id {
		if r < 0x21 || r > 0x7e {
			return false
		}
	}
	return true
}

func (k KEKs) Active() (string, []byte, error) {
	if k.activeID == "" || len(k.active) != keySize {
		return "", nil, errors.New("privacy: active KEK is invalid")
	}
	return k.activeID, append([]byte(nil), k.active...), nil
}

func (k KEKs) Find(id string) ([]byte, bool) {
	switch id {
	case k.activeID:
		return append([]byte(nil), k.active...), len(k.active) == keySize
	case k.previousID:
		return append([]byte(nil), k.previous...), len(k.previous) == keySize
	default:
		return nil, false
	}
}

func (k KEKs) String() string {
	return "KEKs{activeID=" + k.activeID + ", previousID=" + k.previousID + ", keyMaterial=[redacted]}"
}

func (k KEKs) GoString() string { return k.String() }

func (k KEKs) Format(state fmt.State, _ rune) { _, _ = io.WriteString(state, k.String()) }
