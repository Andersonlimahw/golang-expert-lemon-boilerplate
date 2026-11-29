// Package jwt issues and verifies RS256 access tokens with active and
// previous key IDs, matching the reference contract.
package jwt

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Errors returned by Verify. Callers must not distinguish them to clients.
var (
	ErrMalformed    = errors.New("jwt: malformed token")
	ErrUnknownKey   = errors.New("jwt: unknown key id")
	ErrBadSignature = errors.New("jwt: invalid signature")
	ErrExpired      = errors.New("jwt: token expired")
	ErrBadIssuer    = errors.New("jwt: invalid issuer")
	ErrBadAudience  = errors.New("jwt: invalid audience")
	ErrBadAlgorithm = errors.New("jwt: unsupported algorithm")
)

// clockSkew matches Spring Security's default JwtTimestampValidator.
const clockSkew = 60 * time.Second

// Config carries the signing material. In production every field is required.
type Config struct {
	Issuer               string
	Audience             string
	KeyID                string
	PrivateKeyPEM        string
	PublicKeyPEM         string
	PreviousKeyID        string
	PreviousPublicKeyPEM string
	AccessTokenTTL       time.Duration
}

// Claims is the verified subset of an access token.
type Claims struct {
	Subject   string
	Roles     []string
	ExpiresAt time.Time
	IssuedAt  time.Time
	TokenID   string
}

// Issuer signs with the active private key and verifies with the active and
// previous public keys during rotation.
type Issuer struct {
	issuer     string
	audience   string
	keyID      string
	ttl        time.Duration
	private    *rsa.PrivateKey
	publicKeys map[string]*rsa.PublicKey
	now        func() time.Time
}

// New parses the configured keys and fails closed on any inconsistency.
func New(cfg Config) (*Issuer, error) {
	if cfg.Issuer == "" || cfg.Audience == "" || cfg.KeyID == "" {
		return nil, errors.New("jwt: issuer, audience and key id are required")
	}
	if cfg.AccessTokenTTL <= 0 {
		return nil, errors.New("jwt: access token TTL must be positive")
	}
	privateKey, err := parsePrivateKey(cfg.PrivateKeyPEM)
	if err != nil {
		return nil, err
	}
	publicKey, err := parsePublicKey(cfg.PublicKeyPEM)
	if err != nil {
		return nil, err
	}
	if privateKey.PublicKey.N.Cmp(publicKey.N) != 0 || privateKey.PublicKey.E != publicKey.E {
		return nil, errors.New("jwt: public key does not match the private key")
	}
	keys := map[string]*rsa.PublicKey{cfg.KeyID: publicKey}
	if cfg.PreviousKeyID != "" && cfg.PreviousPublicKeyPEM != "" {
		if cfg.PreviousKeyID == cfg.KeyID {
			return nil, errors.New("jwt: previous key id must differ from the active key id")
		}
		previousKey, err := parsePublicKey(cfg.PreviousPublicKeyPEM)
		if err != nil {
			return nil, fmt.Errorf("jwt: previous key: %w", err)
		}
		keys[cfg.PreviousKeyID] = previousKey
	}
	return &Issuer{
		issuer:     cfg.Issuer,
		audience:   cfg.Audience,
		keyID:      cfg.KeyID,
		ttl:        cfg.AccessTokenTTL,
		private:    privateKey,
		publicKeys: keys,
		now:        time.Now,
	}, nil
}

// IssueAccessToken returns a signed token and its lifetime in seconds.
func (i *Issuer) IssueAccessToken(userID string, roles []string) (string, int64, error) {
	if userID == "" {
		return "", 0, errors.New("jwt: subject is required")
	}
	now := i.now().UTC()
	expiresAt := now.Add(i.ttl)
	if roles == nil {
		roles = []string{}
	}
	claims := map[string]any{
		"iss":   i.issuer,
		"aud":   []string{i.audience},
		"sub":   userID,
		"iat":   now.Unix(),
		"exp":   expiresAt.Unix(),
		"jti":   randomID(),
		"typ":   "access",
		"roles": roles,
	}
	header := map[string]any{"alg": "RS256", "typ": "JWT", "kid": i.keyID}

	encodedHeader, err := encodeSegment(header)
	if err != nil {
		return "", 0, err
	}
	encodedClaims, err := encodeSegment(claims)
	if err != nil {
		return "", 0, err
	}
	signingInput := encodedHeader + "." + encodedClaims
	digest := sha256.Sum256([]byte(signingInput))
	signature, err := rsa.SignPKCS1v15(rand.Reader, i.private, crypto.SHA256, digest[:])
	if err != nil {
		return "", 0, err
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(signature), int64(i.ttl.Seconds()), nil
}

// Verify checks algorithm, key id, signature, issuer, audience and expiry.
func (i *Issuer) Verify(rawToken string) (*Claims, error) {
	parts := strings.Split(rawToken, ".")
	if len(parts) != 3 {
		return nil, ErrMalformed
	}
	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, ErrMalformed
	}
	var header struct {
		Algorithm string `json:"alg"`
		KeyID     string `json:"kid"`
	}
	if err := json.Unmarshal(headerBytes, &header); err != nil {
		return nil, ErrMalformed
	}
	if header.Algorithm != "RS256" {
		return nil, ErrBadAlgorithm
	}
	publicKey, ok := i.publicKeys[header.KeyID]
	if !ok {
		return nil, ErrUnknownKey
	}

	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, ErrMalformed
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(publicKey, crypto.SHA256, digest[:], signature); err != nil {
		return nil, ErrBadSignature
	}

	claimsBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, ErrMalformed
	}
	var payload struct {
		Issuer    string          `json:"iss"`
		Audience  json.RawMessage `json:"aud"`
		Subject   string          `json:"sub"`
		IssuedAt  int64           `json:"iat"`
		Expires   int64           `json:"exp"`
		NotBefore int64           `json:"nbf"`
		TokenID   string          `json:"jti"`
		Type      *string         `json:"typ"`
		Roles     []string        `json:"roles"`
	}
	if err := json.Unmarshal(claimsBytes, &payload); err != nil {
		return nil, ErrMalformed
	}
	if payload.Issuer != i.issuer {
		return nil, ErrBadIssuer
	}
	if !audienceMatches(payload.Audience, i.audience) {
		return nil, ErrBadAudience
	}
	// Same rule as the reference: typ is absent or "access".
	if payload.Type != nil && *payload.Type != "access" {
		return nil, ErrMalformed
	}
	// The reference's JwtTimestampValidator allows 60 s of clock skew. Unlike
	// it, a missing exp is rejected: every token this service issues has one.
	now := i.now()
	if payload.Expires == 0 || !time.Unix(payload.Expires, 0).Add(clockSkew).After(now) {
		return nil, ErrExpired
	}
	if payload.NotBefore != 0 && time.Unix(payload.NotBefore, 0).Add(-clockSkew).After(now) {
		return nil, ErrExpired
	}
	if payload.Subject == "" {
		return nil, ErrMalformed
	}
	return &Claims{
		Subject:   payload.Subject,
		Roles:     payload.Roles,
		ExpiresAt: time.Unix(payload.Expires, 0).UTC(),
		IssuedAt:  time.Unix(payload.IssuedAt, 0).UTC(),
		TokenID:   payload.TokenID,
	}, nil
}

func audienceMatches(raw json.RawMessage, expected string) bool {
	if len(raw) == 0 {
		return false
	}
	var single string
	if err := json.Unmarshal(raw, &single); err == nil {
		return single == expected
	}
	var multiple []string
	if err := json.Unmarshal(raw, &multiple); err != nil {
		return false
	}
	for _, audience := range multiple {
		if audience == expected {
			return true
		}
	}
	return false
}

func encodeSegment(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(encoded), nil
}

// normalizePEM accepts keys passed through environment variables with
// literal "\n" escapes, as the reference does.
func normalizePEM(pemText string) []byte {
	pemText = strings.ReplaceAll(pemText, `\r`, "")
	return []byte(strings.ReplaceAll(pemText, `\n`, "\n"))
}

func parsePrivateKey(pemText string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(normalizePEM(pemText))
	if block == nil {
		return nil, errors.New("jwt: private key is not valid PEM")
	}
	if key, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		rsaKey, ok := key.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("jwt: private key is not RSA")
		}
		return rsaKey, nil
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	return nil, errors.New("jwt: unsupported private key format")
}

func parsePublicKey(pemText string) (*rsa.PublicKey, error) {
	block, _ := pem.Decode(normalizePEM(pemText))
	if block == nil {
		return nil, errors.New("jwt: public key is not valid PEM")
	}
	if key, err := x509.ParsePKIXPublicKey(block.Bytes); err == nil {
		rsaKey, ok := key.(*rsa.PublicKey)
		if !ok {
			return nil, errors.New("jwt: public key is not RSA")
		}
		return rsaKey, nil
	}
	if key, err := x509.ParsePKCS1PublicKey(block.Bytes); err == nil {
		return key, nil
	}
	return nil, errors.New("jwt: unsupported public key format")
}

func randomID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(fmt.Sprintf("jwt: crypto/rand unavailable: %v", err))
	}
	return base64.RawURLEncoding.EncodeToString(b[:])
}

// GenerateKeyPair returns a fresh PKCS#8 private key and PKIX public key in
// PEM. It exists for local development and tests; production supplies keys.
func GenerateKeyPair(bits int) (privatePEM, publicPEM string, err error) {
	privateKey, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		return "", "", err
	}
	privateDER, err := x509.MarshalPKCS8PrivateKey(privateKey)
	if err != nil {
		return "", "", err
	}
	publicDER, err := x509.MarshalPKIXPublicKey(&privateKey.PublicKey)
	if err != nil {
		return "", "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: privateDER})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER})),
		nil
}
