package config

import (
	"strings"
	"testing"
	"time"
)

func env(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func TestDefaultsMatchTheReference(t *testing.T) {
	cfg, err := LoadFrom(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BcryptCost != 10 || cfg.IPRateLimit != 20 || cfg.AccountRateLimit != 15 {
		t.Fatalf("defaults = cost %d, ip %d, account %d", cfg.BcryptCost, cfg.IPRateLimit, cfg.AccountRateLimit)
	}
	if cfg.JWT.AccessTokenTTL != 15*time.Minute || cfg.RefreshTokenTTL != 7*24*time.Hour {
		t.Fatalf("TTLs = %v, %v", cfg.JWT.AccessTokenTTL, cfg.RefreshTokenTTL)
	}
	if cfg.JWT.Issuer != "https://api.payments.muse.com" || cfg.JWT.Audience != "payments-api" || cfg.JWT.KeyID != "payments-jwt-key-v1" {
		t.Fatalf("JWT defaults = %+v", cfg.JWT)
	}
}

func TestParsesReferenceDurationsAndProxies(t *testing.T) {
	cfg, err := LoadFrom(env(map[string]string{
		"ACCESS_TOKEN_TTL":    "PT5M",
		"REFRESH_TOKEN_TTL":   "P1D",
		"TRUSTED_PROXY_CIDRS": "10.0.0.0/8, 192.168.0.0/16",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.JWT.AccessTokenTTL != 5*time.Minute || cfg.RefreshTokenTTL != 24*time.Hour || len(cfg.TrustedProxies) != 2 {
		t.Fatalf("cfg = %+v", cfg)
	}
}

func TestRejectsInvalidConfiguration(t *testing.T) {
	cases := map[string]map[string]string{
		"non-numeric cost":        {"BCRYPT_COST": "ten"},
		"cost out of range":       {"BCRYPT_COST": "3"},
		"zero quota":              {"AUTH_IP_RATE_LIMIT_PER_MINUTE": "0"},
		"bad CIDR":                {"TRUSTED_PROXY_CIDRS": "10.0.0.1"},
		"bad duration":            {"ACCESS_TOKEN_TTL": "P1M"},
		"production without keys": {"PAYMENTS_ENV": "prod", "REDIS_URL": "redis://redis:6379/0"},
		"production without privacy key": {
			"PAYMENTS_ENV": "production", "REDIS_URL": "redis://redis:6379/0",
			"JWT_PRIVATE_KEY": "private", "JWT_PUBLIC_KEY": "public",
		},
		"production without redis": {
			"PAYMENTS_ENV": "production", "JWT_PRIVATE_KEY": "secret-private", "JWT_PUBLIC_KEY": "public",
		},
	}
	for name, values := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := LoadFrom(env(values))
			if err == nil {
				t.Fatal("configuration was accepted")
			}
			if strings.Contains(err.Error(), "secret-private") {
				t.Fatalf("error leaks a secret: %v", err)
			}
		})
	}
}
