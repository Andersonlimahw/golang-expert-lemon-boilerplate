// Package config loads the identity runtime configuration with production
// fail-closed checks. Secrets come only from the environment and are never
// included in returned errors.
package config

import (
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/adapters/jwt"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/privacy"
)

// Config is the resolved identity configuration.
type Config struct {
	Env              string
	RedisURL         string
	JWT              jwt.Config
	RefreshTokenTTL  time.Duration
	BcryptCost       int
	IPRateLimit      int
	AccountRateLimit int
	TrustedProxies   []*net.IPNet
	PrivacyKEKs      privacy.KEKs
}

// IsProduction reports whether fail-closed production rules apply. The
// reference forbids ephemeral JWT keys under its "prod" profile.
func (c *Config) IsProduction() bool {
	return strings.EqualFold(c.Env, "prod") || strings.EqualFold(c.Env, "production")
}

// Load reads the process environment.
func Load() (*Config, error) { return LoadFrom(os.Getenv) }

// LoadFrom reads configuration through getenv. Defaults match the reference
// (BCrypt cost 10, IP 20/min, account 15/min, access 15 min, refresh 7 days).
func LoadFrom(getenv func(string) string) (*Config, error) {
	env := func(name, fallback string) string {
		if value := strings.TrimSpace(getenv(name)); value != "" {
			return value
		}
		return fallback
	}
	cfg := &Config{
		Env:      env("PAYMENTS_ENV", "local"),
		RedisURL: strings.TrimSpace(getenv("REDIS_URL")),
	}
	var err error
	if cfg.BcryptCost, err = intEnv(getenv, "BCRYPT_COST", 10); err != nil {
		return nil, err
	}
	if cfg.IPRateLimit, err = intEnv(getenv, "AUTH_IP_RATE_LIMIT_PER_MINUTE", 20); err != nil {
		return nil, err
	}
	if cfg.AccountRateLimit, err = intEnv(getenv, "AUTH_ACCOUNT_RATE_LIMIT_PER_MINUTE", 15); err != nil {
		return nil, err
	}
	accessTTL, err := durationEnv(getenv, "ACCESS_TOKEN_TTL", 15*time.Minute)
	if err != nil {
		return nil, err
	}
	if cfg.RefreshTokenTTL, err = durationEnv(getenv, "REFRESH_TOKEN_TTL", 7*24*time.Hour); err != nil {
		return nil, err
	}
	cfg.JWT = jwt.Config{
		Issuer:               env("JWT_ISSUER", "https://api.payments.muse.com"),
		Audience:             env("JWT_AUDIENCE", "payments-api"),
		KeyID:                env("JWT_KEY_ID", "payments-jwt-key-v1"),
		PrivateKeyPEM:        getenv("JWT_PRIVATE_KEY"),
		PublicKeyPEM:         getenv("JWT_PUBLIC_KEY"),
		PreviousKeyID:        env("JWT_PREVIOUS_KEY_ID", "payments-jwt-key-v0"),
		PreviousPublicKeyPEM: getenv("JWT_PREVIOUS_PUBLIC_KEY"),
		AccessTokenTTL:       accessTTL,
	}

	if cfg.IsProduction() {
		if cfg.RedisURL == "" {
			return nil, errors.New("config: REDIS_URL is required in production")
		}
		if strings.TrimSpace(cfg.JWT.PrivateKeyPEM) == "" || strings.TrimSpace(cfg.JWT.PublicKeyPEM) == "" {
			return nil, errors.New("config: JWT_PRIVATE_KEY and JWT_PUBLIC_KEY are required in production; ephemeral keys are forbidden")
		}
	}
	if cfg.PrivacyKEKs, err = privacy.LoadKEKs(getenv, cfg.IsProduction()); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	if cfg.BcryptCost < 4 || cfg.BcryptCost > 31 {
		return nil, fmt.Errorf("config: BCRYPT_COST must be between 4 and 31, got %d", cfg.BcryptCost)
	}
	if cfg.IPRateLimit <= 0 || cfg.AccountRateLimit <= 0 {
		return nil, errors.New("config: auth rate limits must be positive")
	}
	if cfg.TrustedProxies, err = parseCIDRs(getenv("TRUSTED_PROXY_CIDRS")); err != nil {
		return nil, err
	}
	return cfg, nil
}

func parseCIDRs(value string) ([]*net.IPNet, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	var networks []*net.IPNet
	for _, entry := range strings.Split(value, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		_, network, err := net.ParseCIDR(entry)
		if err != nil {
			return nil, fmt.Errorf("config: invalid trusted proxy CIDR %q", entry)
		}
		networks = append(networks, network)
	}
	return networks, nil
}

func intEnv(getenv func(string) string, name string, fallback int) (int, error) {
	value := strings.TrimSpace(getenv(name))
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("config: %s must be an integer", name)
	}
	return parsed, nil
}

// durationEnv accepts Go durations and the ISO-8601 subset used by the
// reference configuration (for example PT15M and P7D).
func durationEnv(getenv func(string) string, name string, fallback time.Duration) (time.Duration, error) {
	value := strings.TrimSpace(getenv(name))
	if value == "" {
		return fallback, nil
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		parsed, err = parseISO8601Duration(value)
	}
	if err != nil || parsed <= 0 {
		return 0, fmt.Errorf("config: invalid %s %q", name, value)
	}
	return parsed, nil
}

func parseISO8601Duration(value string) (time.Duration, error) {
	if !strings.HasPrefix(value, "P") {
		return 0, errors.New("not ISO-8601")
	}
	var total time.Duration
	number := ""
	inTime := false
	for _, char := range value[1:] {
		if char == 'T' {
			inTime = true
			continue
		}
		if char >= '0' && char <= '9' {
			number += string(char)
			continue
		}
		if number == "" {
			return 0, errors.New("missing number")
		}
		amount, err := strconv.Atoi(number)
		if err != nil {
			return 0, err
		}
		number = ""
		switch char {
		case 'D':
			total += time.Duration(amount) * 24 * time.Hour
		case 'H':
			total += time.Duration(amount) * time.Hour
		case 'M':
			if !inTime {
				return 0, errors.New("months are not supported")
			}
			total += time.Duration(amount) * time.Minute
		case 'S':
			total += time.Duration(amount) * time.Second
		default:
			return 0, fmt.Errorf("unsupported unit %q", char)
		}
	}
	if number != "" || total == 0 {
		return 0, errors.New("invalid duration")
	}
	return total, nil
}
