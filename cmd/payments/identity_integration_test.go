package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/config"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/adapters/jwt"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/id"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/testinfra"
	sharedweb "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/web"
)

const problemJSON = "application/problem+json; charset=utf-8"

// api drives the real composition root (newRouter + newIdentityModule) on
// disposable PostgreSQL and Redis containers. A test-only protected route
// proves the bearer middleware that later slices mount.
type api struct {
	t      *testing.T
	router *gin.Engine
	module *identityModule
}

func newAPI(t *testing.T, pool *pgxpool.Pool, values map[string]string) *api {
	t.Helper()
	cfg, err := config.LoadFrom(func(name string) string { return values[name] })
	if err != nil {
		t.Fatal(err)
	}
	module, err := newIdentityModule(context.Background(), pool, cfg, func(name string) string { return values[name] })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(module.Close)
	protected := func(router gin.IRouter) {
		router.GET("/test/me", sharedweb.RequireBearer(module.Verifier), func(c *gin.Context) {
			principal, _ := sharedweb.PrincipalFrom(c)
			c.JSON(http.StatusOK, gin.H{"userId": principal.UserID, "roles": principal.Roles})
		})
	}
	return &api{t: t, router: newRouter(pool, module.Mount, protected), module: module}
}

type response struct {
	code   int
	header http.Header
	body   map[string]any
}

func (a *api) call(method, path, clientIP, body string, headers ...string) response {
	a.t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.RemoteAddr = clientIP + ":40000"
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	for index := 0; index+1 < len(headers); index += 2 {
		request.Header.Set(headers[index], headers[index+1])
	}
	recorder := httptest.NewRecorder()
	a.router.ServeHTTP(recorder, request)
	result := response{code: recorder.Code, header: recorder.Header()}
	if recorder.Body.Len() > 0 {
		if err := json.Unmarshal(recorder.Body.Bytes(), &result.body); err != nil {
			a.t.Fatalf("%s %s: invalid JSON body %q", method, path, recorder.Body.String())
		}
	}
	return result
}

func (a *api) register(clientIP, email string) response {
	return a.call(http.MethodPost, "/api/v1/auth/register", clientIP,
		fmt.Sprintf(`{"email":%q,"password":"password123","displayName":"Ada Lovelace"}`, email))
}

func (a *api) login(clientIP, email, password string) response {
	return a.call(http.MethodPost, "/api/v1/auth/login", clientIP,
		fmt.Sprintf(`{"email":%q,"password":%q}`, email, password))
}

func (a *api) refresh(clientIP, token string) response {
	return a.call(http.MethodPost, "/api/v1/auth/refresh", clientIP, fmt.Sprintf(`{"refreshToken":%q}`, token))
}

func (a *api) mustLogin(clientIP, email string) (access, refresh string) {
	a.t.Helper()
	if got := a.register(clientIP, email); got.code != http.StatusCreated {
		a.t.Fatalf("register %s = %d %v", email, got.code, got.body)
	}
	got := a.login(clientIP, email, "password123")
	if got.code != http.StatusOK {
		a.t.Fatalf("login %s = %d %v", email, got.code, got.body)
	}
	return got.body["accessToken"].(string), got.body["refreshToken"].(string)
}

func expectProblem(t *testing.T, got response, status int) {
	t.Helper()
	if got.code != status {
		t.Fatalf("status = %d, want %d (body %v)", got.code, status, got.body)
	}
	if contentType := got.header.Get("Content-Type"); contentType != problemJSON {
		t.Fatalf("content type = %q, want %q", contentType, problemJSON)
	}
	for _, field := range []string{"type", "title", "status", "detail", "instance"} {
		if _, ok := got.body[field]; !ok {
			t.Fatalf("problem lacks %q: %v", field, got.body)
		}
	}
	if got.body["type"] != fmt.Sprintf("urn:problem-type:%d", status) || got.body["status"] != float64(status) {
		t.Fatalf("problem type/status = %v/%v", got.body["type"], got.body["status"])
	}
}

func uniqueEmail(prefix string) string { return prefix + "-" + id.NewUUID() + "@example.com" }

var ipCounter atomic.Uint32

// uniqueIP gives every scenario its own IP quota bucket.
func uniqueIP() string {
	n := ipCounter.Add(1)
	return fmt.Sprintf("10.%d.%d.%d", (n>>16)&0xff, (n>>8)&0xff, n&0xff)
}

// TestIdentityHTTPIntegration covers the auth contract end to end. It needs
// Docker and fails, never skips, without it.
func TestIdentityHTTPIntegration(t *testing.T) {
	pool := testinfra.Postgres(t)
	redisURL := testinfra.RedisURL(t)
	privatePEM, publicPEM, err := jwt.GenerateKeyPair(2048)
	if err != nil {
		t.Fatal(err)
	}
	baseEnv := map[string]string{
		"REDIS_URL":       redisURL,
		"JWT_KEY_ID":      "payments-jwt-key-v1",
		"JWT_PRIVATE_KEY": privatePEM,
		"JWT_PUBLIC_KEY":  publicPEM,
	}
	a := newAPI(t, pool, baseEnv)

	t.Run("register returns 201, Location and roles; duplicate is 409", func(t *testing.T) {
		ip := uniqueIP()
		email := uniqueEmail("Register")
		got := a.register(ip, email)
		if got.code != http.StatusCreated {
			t.Fatalf("register = %d %v", got.code, got.body)
		}
		userID, _ := got.body["id"].(string)
		if got.header.Get("Location") != "/api/v1/users/"+userID || userID == "" {
			t.Fatalf("Location = %q, id = %q", got.header.Get("Location"), userID)
		}
		if got.body["email"] != strings.ToLower(email) || got.body["displayName"] != "Ada Lovelace" {
			t.Fatalf("body = %v", got.body)
		}
		if roles, _ := got.body["roles"].([]any); len(roles) != 1 || roles[0] != "USER" {
			t.Fatalf("roles = %v", got.body["roles"])
		}
		if _, leaked := got.body["password"]; leaked {
			t.Fatal("response leaks password")
		}
		expectProblem(t, a.register(ip, strings.ToUpper(email)), http.StatusConflict)

		invalid := a.call(http.MethodPost, "/api/v1/auth/register", ip, `{"email":"bad","password":"short","displayName":"A"}`)
		expectProblem(t, invalid, http.StatusBadRequest)
		params, _ := invalid.body["invalidParams"].(map[string]any)
		for _, field := range []string{"email", "password", "displayName"} {
			if _, ok := params[field]; !ok {
				t.Fatalf("invalidParams lacks %s: %v", field, invalid.body)
			}
		}
		expectProblem(t, a.call(http.MethodPost, "/api/v1/auth/register", ip, `{"email":`), http.StatusBadRequest)
	})

	t.Run("login issues a verifiable RS256 bearer; bad credentials are 401", func(t *testing.T) {
		ip := uniqueIP()
		email := uniqueEmail("login")
		access, refresh := a.mustLogin(ip, email)
		got := a.login(ip, email, "password123")
		if got.body["tokenType"] != "Bearer" || got.body["expiresIn"] != float64(900) || refresh == "" {
			t.Fatalf("login body = %v", got.body)
		}
		me := a.call(http.MethodGet, "/test/me", ip, "", "Authorization", "Bearer "+access)
		if me.code != http.StatusOK || me.body["userId"] == "" {
			t.Fatalf("protected route = %d %v", me.code, me.body)
		}
		for _, attempt := range []response{
			a.login(ip, email, "wrong-password"),
			a.login(ip, uniqueEmail("ghost"), "password123"),
		} {
			expectProblem(t, attempt, http.StatusUnauthorized)
			if attempt.body["detail"] != "Authentication is required or credentials are invalid." {
				t.Fatalf("401 detail = %v", attempt.body["detail"])
			}
		}
		expectProblem(t, a.call(http.MethodGet, "/test/me", ip, ""), http.StatusUnauthorized)
		expectProblem(t, a.call(http.MethodGet, "/test/me", ip, "", "Authorization", "Bearer "+access+"x"), http.StatusUnauthorized)
	})

	t.Run("refresh rotates once; reuse revokes the whole family durably", func(t *testing.T) {
		ip := uniqueIP()
		_, first := a.mustLogin(ip, uniqueEmail("rotate"))
		rotated := a.refresh(ip, first)
		if rotated.code != http.StatusOK {
			t.Fatalf("refresh = %d %v", rotated.code, rotated.body)
		}
		second := rotated.body["refreshToken"].(string)
		if second == first || rotated.body["accessToken"] == "" {
			t.Fatal("refresh token was not rotated")
		}
		expectProblem(t, a.refresh(ip, first), http.StatusUnauthorized)
		expectProblem(t, a.refresh(ip, second), http.StatusUnauthorized)

		var revoked bool
		var reason string
		if err := pool.QueryRow(context.Background(), `SELECT f.revoked, f.revoked_reason
			FROM refresh_token_families f JOIN refresh_tokens t ON t.family_id = f.id
			WHERE t.token_hash = encode(sha256($1::bytea), 'hex')`, second).Scan(&revoked, &reason); err != nil {
			t.Fatal(err)
		}
		if !revoked || reason != "Refresh token reuse detected" {
			t.Fatalf("family revoked = %t reason = %q", revoked, reason)
		}
		var liveTokens int
		if err := pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM refresh_tokens t
			WHERE t.family_id = (SELECT family_id FROM refresh_tokens WHERE token_hash = encode(sha256($1::bytea), 'hex'))
			AND NOT t.is_revoked`, second).Scan(&liveTokens); err != nil {
			t.Fatal(err)
		}
		if liveTokens != 0 {
			t.Fatalf("live tokens after reuse = %d", liveTokens)
		}
		expectProblem(t, a.refresh(ip, "never-issued"), http.StatusUnauthorized)
		expectProblem(t, a.call(http.MethodPost, "/api/v1/auth/refresh", ip, `{"refreshToken":"  "}`), http.StatusBadRequest)
	})

	t.Run("concurrent refresh has exactly one winner and one family revocation", func(t *testing.T) {
		ip := uniqueIP()
		_, token := a.mustLogin(ip, uniqueEmail("race"))
		statuses := make([]int, 3)
		var wg sync.WaitGroup
		start := make(chan struct{})
		for index := range statuses {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				request := httptest.NewRequest(http.MethodPost, "/api/v1/auth/refresh",
					strings.NewReader(fmt.Sprintf(`{"refreshToken":%q}`, token)))
				request.RemoteAddr = ip + ":40000"
				request.Header.Set("Content-Type", "application/json")
				recorder := httptest.NewRecorder()
				a.router.ServeHTTP(recorder, request)
				statuses[index] = recorder.Code
			}()
		}
		close(start)
		wg.Wait()
		sort.Ints(statuses)
		if fmt.Sprint(statuses) != "[200 401 401]" {
			t.Fatalf("statuses = %v, want [200 401 401]", statuses)
		}
		var familyRevoked int
		if err := pool.QueryRow(context.Background(), `SELECT COUNT(*) FROM event_store e
			WHERE e.event_type = 'identity.family-revoked' AND e.stream_id =
			(SELECT family_id FROM refresh_tokens WHERE token_hash = encode(sha256($1::bytea), 'hex'))`, token).Scan(&familyRevoked); err != nil {
			t.Fatal(err)
		}
		if familyRevoked != 1 {
			t.Fatalf("family-revoked events = %d, want 1", familyRevoked)
		}
	})

	t.Run("logout is 204 with or without a body and revokes the family", func(t *testing.T) {
		ip := uniqueIP()
		_, token := a.mustLogin(ip, uniqueEmail("logout"))
		if got := a.call(http.MethodPost, "/api/v1/auth/logout", ip, fmt.Sprintf(`{"refreshToken":%q}`, token)); got.code != http.StatusNoContent {
			t.Fatalf("logout = %d", got.code)
		}
		expectProblem(t, a.refresh(ip, token), http.StatusUnauthorized)
		for _, body := range []string{"", `{}`, `{"refreshToken":"unknown"}`} {
			if got := a.call(http.MethodPost, "/api/v1/auth/logout", ip, body); got.code != http.StatusNoContent {
				t.Fatalf("logout body %q = %d", body, got.code)
			}
		}
	})

	t.Run("erasure destroys user data and invalidates payment cache and rate limit", func(t *testing.T) {
		ip := uniqueIP()
		email := uniqueEmail("erase")
		registered := a.register(ip, email)
		if registered.code != http.StatusCreated {
			t.Fatalf("register = %d %v", registered.code, registered.body)
		}
		userID := registered.body["id"].(string)
		loggedIn := a.login(ip, email, "password123")
		if loggedIn.code != http.StatusOK {
			t.Fatalf("login = %d %v", loggedIn.code, loggedIn.body)
		}
		access := loggedIn.body["accessToken"].(string)
		refresh := loggedIn.body["refreshToken"].(string)
		paymentID := id.NewUUID()
		if _, err := pool.Exec(context.Background(), `INSERT INTO payments
			(id, user_id, amount, currency, description, status, created_at, updated_at, version)
			VALUES ($1::uuid, $2::uuid, 10.00, 'BRL', 'private', 'PENDING', NOW(), NOW(), 1)`, paymentID, userID); err != nil {
			t.Fatal(err)
		}
		cacheKey := paymentCacheKeyPrefix + paymentID
		rateKey := "ratelimit:payments:write:v1:" + userID
		if err := a.module.redis.Set(context.Background(), cacheKey, `{"description":"private"}`, time.Minute).Err(); err != nil {
			t.Fatal(err)
		}
		if err := a.module.redis.Set(context.Background(), rateKey, 7, time.Minute).Err(); err != nil {
			t.Fatal(err)
		}
		if got := a.call(http.MethodDelete, "/api/v1/users/"+userID, ip, "", "Authorization", "Bearer "+access); got.code != http.StatusNoContent {
			t.Fatalf("delete user = %d %v", got.code, got.body)
		}
		if exists, err := a.module.redis.Exists(context.Background(), cacheKey, rateKey).Result(); err != nil || exists != 0 {
			t.Fatalf("cache/rate keys remaining = %d, %v", exists, err)
		}
		expectProblem(t, a.refresh(ip, refresh), http.StatusUnauthorized)
	})

	t.Run("IP and account quotas return 429 with Retry-After 60", func(t *testing.T) {
		ip := uniqueIP()
		var last response
		for attempt := 0; attempt < 21; attempt++ {
			last = a.login(ip, uniqueEmail("quota"), "password123")
		}
		expectProblem(t, last, http.StatusTooManyRequests)
		if last.header.Get("Retry-After") != "60" {
			t.Fatalf("Retry-After = %q", last.header.Get("Retry-After"))
		}
		// The IP quota is shared by every auth route.
		expectProblem(t, a.register(ip, uniqueEmail("quota")), http.StatusTooManyRequests)

		email := uniqueEmail("Account")
		for attempt := 0; attempt < 15; attempt++ {
			if got := a.login(uniqueIP(), email, "wrong-password"); got.code != http.StatusUnauthorized {
				t.Fatalf("attempt %d = %d", attempt, got.code)
			}
		}
		blocked := a.login(uniqueIP(), "  "+strings.ToUpper(email)+" ", "wrong-password")
		expectProblem(t, blocked, http.StatusTooManyRequests)
		if blocked.header.Get("Retry-After") != "60" {
			t.Fatalf("account Retry-After = %q", blocked.header.Get("Retry-After"))
		}
	})

	t.Run("forwarded IP is trusted only from configured proxies", func(t *testing.T) {
		env := map[string]string{"TRUSTED_PROXY_CIDRS": "172.31.0.0/16"}
		for key, value := range baseEnv {
			env[key] = value
		}
		proxied := newAPI(t, pool, env)
		spoofed := uniqueIP()
		loginBody := func() string {
			return fmt.Sprintf(`{"email":%q,"password":"p"}`, uniqueEmail("xff"))
		}
		for attempt := 0; attempt < 20; attempt++ {
			// An untrusted peer rotates X-Forwarded-For but keeps its socket IP.
			proxied.call(http.MethodPost, "/api/v1/auth/login", "203.0.113.77", loginBody(),
				"X-Forwarded-For", fmt.Sprintf("198.51.100.%d", attempt+1))
		}
		expectProblem(t, proxied.call(http.MethodPost, "/api/v1/auth/login", "203.0.113.77", loginBody(),
			"X-Forwarded-For", spoofed), http.StatusTooManyRequests)

		// Behind a trusted proxy the forwarded client address is the key.
		got := proxied.call(http.MethodPost, "/api/v1/auth/register", "172.31.0.5",
			fmt.Sprintf(`{"email":%q,"password":"password123","displayName":"Ada"}`, uniqueEmail("proxied")),
			"X-Forwarded-For", spoofed)
		if got.code != http.StatusCreated {
			t.Fatalf("trusted proxy register = %d %v", got.code, got.body)
		}
		options, err := redis.ParseURL(redisURL)
		if err != nil {
			t.Fatal(err)
		}
		client := redis.NewClient(options)
		t.Cleanup(func() {
			if err := client.Close(); err != nil {
				t.Errorf("close Redis client: %v", err)
			}
		})
		keys, err := client.Exists(context.Background(), "ratelimit:auth:"+spoofed).Result()
		if err != nil || keys != 1 {
			t.Fatalf("forwarded-client bucket exists = %d, %v", keys, err)
		}
		if keys, _ := client.Exists(context.Background(), "ratelimit:auth:172.31.0.5").Result(); keys != 0 {
			t.Fatal("trusted proxy address was used as the client key")
		}
	})

	t.Run("JWT key rotation accepts the previous kid and rejects unknown kids", func(t *testing.T) {
		ip := uniqueIP()
		access, _ := a.mustLogin(ip, uniqueEmail("rotation"))

		nextPrivate, nextPublic, err := jwt.GenerateKeyPair(2048)
		if err != nil {
			t.Fatal(err)
		}
		rotatedEnv := map[string]string{
			"REDIS_URL":               redisURL,
			"JWT_KEY_ID":              "payments-jwt-key-v2",
			"JWT_PRIVATE_KEY":         nextPrivate,
			"JWT_PUBLIC_KEY":          nextPublic,
			"JWT_PREVIOUS_KEY_ID":     "payments-jwt-key-v1",
			"JWT_PREVIOUS_PUBLIC_KEY": publicPEM,
		}
		rotated := newAPI(t, pool, rotatedEnv)
		if got := rotated.call(http.MethodGet, "/test/me", ip, "", "Authorization", "Bearer "+access); got.code != http.StatusOK {
			t.Fatalf("previous-key token after rotation = %d", got.code)
		}
		newAccess, _ := rotated.mustLogin(ip, uniqueEmail("rotation-new"))
		if got := rotated.call(http.MethodGet, "/test/me", ip, "", "Authorization", "Bearer "+newAccess); got.code != http.StatusOK {
			t.Fatalf("active-key token = %d", got.code)
		}
		// The old deployment does not know kid v2; after retirement, v1 is unknown.
		expectProblem(t, a.call(http.MethodGet, "/test/me", ip, "", "Authorization", "Bearer "+newAccess), http.StatusUnauthorized)
		delete(rotatedEnv, "JWT_PREVIOUS_PUBLIC_KEY")
		retired := newAPI(t, pool, rotatedEnv)
		expectProblem(t, retired.call(http.MethodGet, "/test/me", ip, "", "Authorization", "Bearer "+access), http.StatusUnauthorized)
	})
}
