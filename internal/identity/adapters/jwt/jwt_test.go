package jwt

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"
)

func newTestIssuer(t *testing.T, keyID, previousKeyID, previousPublicPEM string, audience string) *Issuer {
	t.Helper()
	privatePEM, publicPEM, err := GenerateKeyPair(2048)
	if err != nil {
		t.Fatal(err)
	}
	issuer, err := New(Config{
		Issuer:               "https://issuer.test",
		Audience:             audience,
		KeyID:                keyID,
		PrivateKeyPEM:        privatePEM,
		PublicKeyPEM:         publicPEM,
		PreviousKeyID:        previousKeyID,
		PreviousPublicKeyPEM: previousPublicPEM,
		AccessTokenTTL:       15 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	return issuer
}

func TestIssueAndVerify(t *testing.T) {
	issuer := newTestIssuer(t, "key-v1", "", "", "payments-api")
	token, expiresIn, err := issuer.IssueAccessToken("user-1", []string{"USER", "ADMIN"})
	if err != nil {
		t.Fatal(err)
	}
	if expiresIn != int64((15 * time.Minute).Seconds()) {
		t.Fatalf("expiresIn = %d", expiresIn)
	}
	if strings.Count(token, ".") != 2 {
		t.Fatalf("malformed token %q", token)
	}

	claims, err := issuer.Verify(token)
	if err != nil {
		t.Fatal(err)
	}
	if claims.Subject != "user-1" || len(claims.Roles) != 2 {
		t.Fatalf("unexpected claims: %+v", claims)
	}
	if claims.TokenID == "" || claims.IssuedAt.IsZero() {
		t.Fatalf("missing registered claims: %+v", claims)
	}
}

func TestVerifyRejectsTampering(t *testing.T) {
	issuer := newTestIssuer(t, "key-v1", "", "", "payments-api")
	token, _, err := issuer.IssueAccessToken("user-1", []string{"USER"})
	if err != nil {
		t.Fatal(err)
	}

	parts := strings.Split(token, ".")
	tamperedClaims := parts[0] + "." + parts[1] + "x." + parts[2]
	if _, err := issuer.Verify(tamperedClaims); err == nil {
		t.Fatal("tampered token was accepted")
	}
	if _, err := issuer.Verify("not-a-token"); err == nil {
		t.Fatal("malformed token was accepted")
	}
}

func TestVerifyRejectsUnknownKey(t *testing.T) {
	signer := newTestIssuer(t, "key-v0", "", "", "payments-api")
	token, _, err := signer.IssueAccessToken("user-1", []string{"USER"})
	if err != nil {
		t.Fatal(err)
	}
	verifier := newTestIssuer(t, "key-v1", "", "", "payments-api")
	if _, err := verifier.Verify(token); err == nil {
		t.Fatal("token with an unknown key id was accepted")
	}
}

func TestVerifyAcceptsPreviousKeyDuringRotation(t *testing.T) {
	privatePEM, publicPEM, err := GenerateKeyPair(2048)
	if err != nil {
		t.Fatal(err)
	}
	oldIssuer, err := New(Config{
		Issuer: "https://issuer.test", Audience: "payments-api", KeyID: "key-v0",
		PrivateKeyPEM: privatePEM, PublicKeyPEM: publicPEM, AccessTokenTTL: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := oldIssuer.IssueAccessToken("user-1", []string{"USER"})
	if err != nil {
		t.Fatal(err)
	}

	newPrivate, newPublic, err := GenerateKeyPair(2048)
	if err != nil {
		t.Fatal(err)
	}
	rotated, err := New(Config{
		Issuer: "https://issuer.test", Audience: "payments-api", KeyID: "key-v1",
		PrivateKeyPEM: newPrivate, PublicKeyPEM: newPublic,
		PreviousKeyID: "key-v0", PreviousPublicKeyPEM: publicPEM,
		AccessTokenTTL: time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rotated.Verify(token); err != nil {
		t.Fatalf("previous key was not accepted: %v", err)
	}
}

func TestVerifyRejectsExpiredAndWrongAudience(t *testing.T) {
	issuer := newTestIssuer(t, "key-v1", "", "", "payments-api")
	token, _, err := issuer.IssueAccessToken("user-1", []string{"USER"})
	if err != nil {
		t.Fatal(err)
	}
	issuer.now = func() time.Time { return time.Now().Add(17 * time.Minute) }
	if _, err := issuer.Verify(token); err == nil {
		t.Fatal("expired token was accepted")
	}

	other := newTestIssuer(t, "key-v1", "", "", "another-api")
	// Same key id is irrelevant here: signature fails first, so use the same
	// issuer with a different audience to isolate the audience check.
	issuer.now = time.Now
	issuer.audience = "another-api"
	if _, err := issuer.Verify(token); err == nil {
		t.Fatal("token with a wrong audience was accepted")
	}
	_ = other
}

// craft signs arbitrary header/claims with the issuer's private key so each
// verification rule can be isolated from the signature check.
func craft(t *testing.T, issuer *Issuer, header, claims map[string]any) string {
	t.Helper()
	encodedHeader, err := encodeSegment(header)
	if err != nil {
		t.Fatal(err)
	}
	encodedClaims, err := encodeSegment(claims)
	if err != nil {
		t.Fatal(err)
	}
	input := encodedHeader + "." + encodedClaims
	digest := sha256.Sum256([]byte(input))
	signature, err := rsa.SignPKCS1v15(rand.Reader, issuer.private, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(signature)
}

func TestVerifyRejectsForgedHeadersAndClaims(t *testing.T) {
	issuer := newTestIssuer(t, "key-v1", "", "", "payments-api")
	now := time.Now()
	validClaims := func() map[string]any {
		return map[string]any{
			"iss": "https://issuer.test", "aud": []string{"payments-api"}, "sub": "user-1",
			"exp": now.Add(time.Minute).Unix(), "roles": []string{"USER"},
		}
	}
	header := map[string]any{"alg": "RS256", "kid": "key-v1"}
	if _, err := issuer.Verify(craft(t, issuer, header, validClaims())); err != nil {
		t.Fatalf("control token rejected: %v", err)
	}

	unsigned, _ := encodeSegment(map[string]any{"alg": "none", "kid": "key-v1"})
	body, _ := encodeSegment(validClaims())
	cases := map[string]struct {
		token string
		want  error
	}{
		"alg none":    {unsigned + "." + body + ".", ErrBadAlgorithm},
		"alg HS256":   {craft(t, issuer, map[string]any{"alg": "HS256", "kid": "key-v1"}, validClaims()), ErrBadAlgorithm},
		"missing kid": {craft(t, issuer, map[string]any{"alg": "RS256"}, validClaims()), ErrUnknownKey},
		"unknown kid": {craft(t, issuer, map[string]any{"alg": "RS256", "kid": "key-v9"}, validClaims()), ErrUnknownKey},
	}
	mutate := func(name string, change func(map[string]any), want error) {
		claims := validClaims()
		change(claims)
		cases[name] = struct {
			token string
			want  error
		}{craft(t, issuer, header, claims), want}
	}
	mutate("wrong issuer", func(c map[string]any) { c["iss"] = "https://evil.test" }, ErrBadIssuer)
	mutate("wrong audience", func(c map[string]any) { c["aud"] = []string{"other-api"} }, ErrBadAudience)
	mutate("missing audience", func(c map[string]any) { delete(c, "aud") }, ErrBadAudience)
	mutate("missing exp", func(c map[string]any) { delete(c, "exp") }, ErrExpired)
	mutate("expired beyond skew", func(c map[string]any) { c["exp"] = now.Add(-2 * time.Minute).Unix() }, ErrExpired)
	mutate("not yet valid", func(c map[string]any) { c["nbf"] = now.Add(5 * time.Minute).Unix() }, ErrExpired)
	mutate("refresh typ", func(c map[string]any) { c["typ"] = "refresh" }, ErrMalformed)
	mutate("missing subject", func(c map[string]any) { delete(c, "sub") }, ErrMalformed)

	for name, testCase := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := issuer.Verify(testCase.token); !errors.Is(err, testCase.want) {
				t.Fatalf("error = %v, want %v", err, testCase.want)
			}
		})
	}
}

func TestRotationRejectsRetiredAndSwappedKeys(t *testing.T) {
	oldIssuer := newTestIssuer(t, "key-v0", "", "", "payments-api")
	oldToken, _, err := oldIssuer.IssueAccessToken("user-1", []string{"USER"})
	if err != nil {
		t.Fatal(err)
	}
	// After the previous key is retired, its tokens are unknown.
	retired := newTestIssuer(t, "key-v1", "", "", "payments-api")
	if _, err := retired.Verify(oldToken); !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("retired key error = %v, want ErrUnknownKey", err)
	}
	// A token whose kid names the previous slot but is signed by another key
	// fails the signature check.
	_, otherPublic, err := GenerateKeyPair(2048)
	if err != nil {
		t.Fatal(err)
	}
	swapped := newTestIssuer(t, "key-v1", "key-v0", otherPublic, "payments-api")
	if _, err := swapped.Verify(oldToken); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("swapped key error = %v, want ErrBadSignature", err)
	}
}

func TestKeysAcceptEscapedNewlines(t *testing.T) {
	privatePEM, publicPEM, err := GenerateKeyPair(2048)
	if err != nil {
		t.Fatal(err)
	}
	_, err = New(Config{
		Issuer: "issuer", Audience: "audience", KeyID: "kid", AccessTokenTTL: time.Minute,
		PrivateKeyPEM: strings.ReplaceAll(privatePEM, "\n", `\n`),
		PublicKeyPEM:  strings.ReplaceAll(publicPEM, "\n", `\n`),
	})
	if err != nil {
		t.Fatalf("escaped PEM rejected: %v", err)
	}
}

func TestNewRejectsMismatchedKeys(t *testing.T) {
	privatePEM, _, err := GenerateKeyPair(2048)
	if err != nil {
		t.Fatal(err)
	}
	_, otherPublic, err := GenerateKeyPair(2048)
	if err != nil {
		t.Fatal(err)
	}
	_, err = New(Config{
		Issuer: "issuer", Audience: "audience", KeyID: "kid",
		PrivateKeyPEM: privatePEM, PublicKeyPEM: otherPublic, AccessTokenTTL: time.Minute,
	})
	if err == nil {
		t.Fatal("mismatched key pair was accepted")
	}
}
