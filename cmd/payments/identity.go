package main

import (
	"context"
	"errors"
	"log/slog"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/config"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/adapters/jwt"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/adapters/password"
	identitypg "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/adapters/postgres"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/adapters/ratelimit"
	identityapp "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/application"
	identityweb "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/web"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/id"
	sharedweb "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/web"
)

// identityModule is the wired identity slice: auth routes plus the bearer
// verifier that later modules use through sharedweb.RequireBearer.
type identityModule struct {
	handlers *identityweb.Handlers
	Verifier sharedweb.TokenVerifier
	redis    *redis.Client
}

// newIdentityModule wires identity on the shared pool and schema.
func newIdentityModule(ctx context.Context, pool *pgxpool.Pool, cfg *config.Config) (*identityModule, error) {
	issuer, err := newIssuer(cfg)
	if err != nil {
		return nil, err
	}
	hasher, err := password.New(cfg.BcryptCost)
	if err != nil {
		return nil, err
	}
	dummyHash, err := hasher.Hash(id.NewOpaqueToken())
	if err != nil {
		return nil, err
	}
	client, err := newRedisClient(ctx, cfg.RedisURL)
	if err != nil {
		return nil, err
	}
	service := identityapp.NewService(identityapp.Options{
		Users:           identitypg.NewUsers(pool),
		Families:        identitypg.NewFamilies(pool),
		Hasher:          hasher,
		Issuer:          issuer,
		Limiter:         ratelimit.New(client, cfg.IPRateLimit, cfg.AccountRateLimit),
		AccessTokenTTL:  cfg.JWT.AccessTokenTTL,
		RefreshTokenTTL: cfg.RefreshTokenTTL,
		DummyHash:       dummyHash,
		NewID:           id.NewUUID,
		NewToken:        id.NewOpaqueToken,
	})
	return &identityModule{
		handlers: identityweb.NewHandlers(service, cfg.TrustedProxies),
		Verifier: tokenVerifier{issuer: issuer},
		redis:    client,
	}, nil
}

// Mount registers the public auth routes.
func (m *identityModule) Mount(router gin.IRouter) { identityweb.RegisterRoutes(router, m.handlers) }

// Close releases the Redis client.
func (m *identityModule) Close() {
	if m.redis != nil {
		_ = m.redis.Close()
	}
}

func newIssuer(cfg *config.Config) (*jwt.Issuer, error) {
	jwtConfig := cfg.JWT
	if jwtConfig.PrivateKeyPEM == "" || jwtConfig.PublicKeyPEM == "" {
		if cfg.IsProduction() {
			return nil, errors.New("JWT keys are required in production")
		}
		// Same policy as the reference: non-production may start with an
		// ephemeral 2048-bit key; tokens die with the process.
		privatePEM, publicPEM, err := jwt.GenerateKeyPair(2048)
		if err != nil {
			return nil, err
		}
		slog.Warn("JWT keys are not configured; using an ephemeral local key pair")
		jwtConfig.PrivateKeyPEM, jwtConfig.PublicKeyPEM = privatePEM, publicPEM
	}
	return jwt.New(jwtConfig)
}

// newRedisClient returns nil without REDIS_URL (non-production only; config
// enforces it in production). An unreachable Redis at startup is not fatal:
// every request retries Redis and falls back to the in-memory window, which
// is the reference failure policy.
func newRedisClient(ctx context.Context, redisURL string) (*redis.Client, error) {
	if redisURL == "" {
		slog.Warn("REDIS_URL is not configured; auth rate limits use the in-process fallback")
		return nil, nil
	}
	options, err := redis.ParseURL(redisURL)
	if err != nil {
		return nil, errors.New("REDIS_URL is invalid")
	}
	client := redis.NewClient(options)
	if err := client.Ping(ctx).Err(); err != nil {
		slog.Warn("redis is unreachable at startup; auth rate limits fall back per request until it recovers")
	}
	return client, nil
}

// tokenVerifier adapts the RS256 issuer to the shared bearer middleware.
type tokenVerifier struct{ issuer *jwt.Issuer }

func (v tokenVerifier) VerifyAccessToken(rawToken string) (sharedweb.Principal, error) {
	claims, err := v.issuer.Verify(rawToken)
	if err != nil {
		return sharedweb.Principal{}, err
	}
	return sharedweb.Principal{UserID: claims.Subject, Roles: claims.Roles}, nil
}
