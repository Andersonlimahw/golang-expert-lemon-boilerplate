// Package privacy protects user-derived event fields with per-user keys so
// destroying one wrapped key makes those fields unreadable without rewriting
// immutable event-store rows.
package privacy

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
)

const (
	Algorithm = "AES-256-GCM"
	keySize   = 32
	ivSize    = 12
	tagSize   = 16
)

var ErrIntegrity = errors.New("privacy: protected value failed integrity validation")

func NewDataKey() ([]byte, error) {
	key := make([]byte, keySize)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, fmt.Errorf("privacy: generate data key: %w", err)
	}
	return key, nil
}

func Seal(key, plaintext, aad []byte) ([]byte, error) {
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	iv := make([]byte, ivSize)
	if _, err := io.ReadFull(rand.Reader, iv); err != nil {
		return nil, fmt.Errorf("privacy: generate nonce: %w", err)
	}
	return aead.Seal(iv, iv, plaintext, aad), nil
}

func Open(key, sealed, aad []byte) ([]byte, error) {
	if len(sealed) < ivSize+tagSize {
		return nil, ErrIntegrity
	}
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	plaintext, err := aead.Open(nil, sealed[:ivSize], sealed[ivSize:], aad)
	if err != nil {
		return nil, ErrIntegrity
	}
	return plaintext, nil
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	if len(key) != keySize {
		return nil, errors.New("privacy: AES-256-GCM requires a 32-byte key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("privacy: create cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("privacy: create GCM: %w", err)
	}
	return aead, nil
}

func Encode(sealed []byte) string { return base64.StdEncoding.EncodeToString(sealed) }

func Decode(value string) ([]byte, error) {
	decoded, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return nil, ErrIntegrity
	}
	return decoded, nil
}
