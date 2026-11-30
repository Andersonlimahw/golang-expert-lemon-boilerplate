package web_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/domain"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/testsupport"
	identityweb "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/web"
	sharedweb "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/web"
)

type harness struct {
	router  *gin.Engine
	limiter *testsupport.Limiter
	users   *testsupport.MemoryUsers
}

type tokenVerifier map[string]sharedweb.Principal

func (v tokenVerifier) VerifyAccessToken(token string) (sharedweb.Principal, error) {
	principal, ok := v[token]
	if !ok {
		return sharedweb.Principal{}, errors.New("invalid test token")
	}
	return principal, nil
}

func newHarness(t *testing.T, verifiers ...sharedweb.TokenVerifier) *harness {
	t.Helper()
	gin.SetMode(gin.TestMode)
	limiter := testsupport.NewLimiter(20, 15)
	users := testsupport.NewMemoryUsers()
	counter := 0
	service := application.NewService(application.Options{
		Users:           users,
		Families:        testsupport.NewMemoryFamilies(),
		Hasher:          testsupport.Hasher{},
		Issuer:          testsupport.Issuer{},
		Limiter:         limiter,
		AccessTokenTTL:  15 * time.Minute,
		RefreshTokenTTL: 7 * 24 * time.Hour,
		DummyHash:       "hash:dummy",
		Now:             func() time.Time { return time.Unix(1_700_000_000, 0).UTC() },
		NewID: func() string {
			counter++
			return "id-" + string(rune('a'+counter))
		},
		NewToken: func() string {
			counter++
			return "token-" + string(rune('a'+counter))
		},
	})
	router := gin.New()
	router.Use(sharedweb.Correlation())
	identityweb.RegisterRoutes(router, identityweb.NewHandlers(service, nil), verifiers...)
	return &harness{router: router, limiter: limiter, users: users}
}

func (h *harness) do(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	h.router.ServeHTTP(recorder, request)
	return recorder
}

func (h *harness) register(t *testing.T, email string) {
	t.Helper()
	recorder := h.do(t, http.MethodPost, "/api/v1/auth/register",
		`{"email":"`+email+`","password":"password123","displayName":"Ada Lovelace"}`)
	if recorder.Code != http.StatusCreated {
		t.Fatalf("register status = %d body = %s", recorder.Code, recorder.Body.String())
	}
}

func TestRegisterContract(t *testing.T) {
	h := newHarness(t)
	recorder := h.do(t, http.MethodPost, "/api/v1/auth/register",
		`{"email":"User@Example.com","password":"password123","displayName":"Ada Lovelace"}`)

	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d body = %s", recorder.Code, recorder.Body.String())
	}
	if location := recorder.Header().Get("Location"); !strings.HasPrefix(location, "/api/v1/users/") {
		t.Fatalf("Location = %q", location)
	}
	var body struct {
		ID          string   `json:"id"`
		Email       string   `json:"email"`
		DisplayName string   `json:"displayName"`
		Roles       []string `json:"roles"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Email != "user@example.com" || len(body.Roles) != 1 || body.Roles[0] != "USER" {
		t.Fatalf("unexpected body: %+v", body)
	}
}

func TestRegisterValidationAndConflict(t *testing.T) {
	h := newHarness(t)

	recorder := h.do(t, http.MethodPost, "/api/v1/auth/register", `{"email":"bad","password":"short","displayName":""}`)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d", recorder.Code)
	}
	if contentType := recorder.Header().Get("Content-Type"); contentType != "application/problem+json; charset=utf-8" {
		t.Fatalf("content type = %q", contentType)
	}
	var problem sharedweb.Problem
	if err := json.Unmarshal(recorder.Body.Bytes(), &problem); err != nil {
		t.Fatal(err)
	}
	if problem.Type != "urn:problem-type:400" || problem.Title != "Validation Error" {
		t.Fatalf("unexpected problem: %+v", problem)
	}
	if len(problem.InvalidParams["email"]) == 0 || len(problem.InvalidParams["password"]) == 0 || len(problem.InvalidParams["displayName"]) == 0 {
		t.Fatalf("missing field errors: %+v", problem.InvalidParams)
	}

	h.register(t, "user@example.com")
	duplicate := h.do(t, http.MethodPost, "/api/v1/auth/register",
		`{"email":"user@example.com","password":"password123","displayName":"Ada"}`)
	if duplicate.Code != http.StatusConflict {
		t.Fatalf("duplicate status = %d", duplicate.Code)
	}
}

func TestDeleteUserRequiresBearerAndEnforcesOwnerOrAdmin(t *testing.T) {
	verifier := tokenVerifier{}
	h := newHarness(t, verifier)
	user, err := domain.Create(uuid.NewString(), "erase@example.com", "Ada Lovelace", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := h.users.Create(context.Background(), user, "test-hash"); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/users/" + user.ID
	verifier["owner"] = sharedweb.Principal{UserID: user.ID, Roles: []string{"USER"}}
	verifier["other"] = sharedweb.Principal{UserID: uuid.NewString(), Roles: []string{"USER"}}
	verifier["admin"] = sharedweb.Principal{UserID: uuid.NewString(), Roles: []string{"ADMIN"}}

	request := func(token string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodDelete, path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		recorder := httptest.NewRecorder()
		h.router.ServeHTTP(recorder, req)
		return recorder
	}
	if got := request("").Code; got != http.StatusUnauthorized {
		t.Fatalf("unauthenticated DELETE status=%d, want 401", got)
	}
	if got := request("other").Code; got != http.StatusForbidden {
		t.Fatalf("other-user DELETE status=%d, want 403", got)
	}
	if got := request("owner").Code; got != http.StatusNoContent {
		t.Fatalf("owner DELETE status=%d, want 204", got)
	}
	if got := request("owner").Code; got != http.StatusNoContent {
		t.Fatalf("repeated owner DELETE status=%d, want 204", got)
	}
	if got := request("admin").Code; got != http.StatusNoContent {
		t.Fatalf("admin DELETE status=%d, want 204", got)
	}

	missing := "/api/v1/users/" + uuid.NewString()
	req := httptest.NewRequest(http.MethodDelete, missing, nil)
	req.Header.Set("Authorization", "Bearer owner")
	recorder := httptest.NewRecorder()
	h.router.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("unknown-user DELETE status=%d, want 404", recorder.Code)
	}
}

func TestLoginRefreshLogoutFlow(t *testing.T) {
	h := newHarness(t)
	h.register(t, "user@example.com")

	login := h.do(t, http.MethodPost, "/api/v1/auth/login",
		`{"email":"user@example.com","password":"password123"}`)
	if login.Code != http.StatusOK {
		t.Fatalf("login status = %d body = %s", login.Code, login.Body.String())
	}
	var tokens application.Tokens
	if err := json.Unmarshal(login.Body.Bytes(), &tokens); err != nil {
		t.Fatal(err)
	}
	if tokens.TokenType != "Bearer" || tokens.AccessToken == "" || tokens.RefreshToken == "" || tokens.ExpiresIn == 0 {
		t.Fatalf("unexpected tokens: %+v", tokens)
	}

	refresh := h.do(t, http.MethodPost, "/api/v1/auth/refresh",
		`{"refreshToken":"`+tokens.RefreshToken+`"}`)
	if refresh.Code != http.StatusOK {
		t.Fatalf("refresh status = %d body = %s", refresh.Code, refresh.Body.String())
	}
	var rotated application.Tokens
	if err := json.Unmarshal(refresh.Body.Bytes(), &rotated); err != nil {
		t.Fatal(err)
	}
	if rotated.RefreshToken == tokens.RefreshToken {
		t.Fatal("refresh token was not rotated")
	}

	reuse := h.do(t, http.MethodPost, "/api/v1/auth/refresh",
		`{"refreshToken":"`+tokens.RefreshToken+`"}`)
	if reuse.Code != http.StatusUnauthorized {
		t.Fatalf("reuse status = %d", reuse.Code)
	}

	logout := h.do(t, http.MethodPost, "/api/v1/auth/logout",
		`{"refreshToken":"`+rotated.RefreshToken+`"}`)
	if logout.Code != http.StatusNoContent {
		t.Fatalf("logout status = %d", logout.Code)
	}
	emptyLogout := h.do(t, http.MethodPost, "/api/v1/auth/logout", "")
	if emptyLogout.Code != http.StatusNoContent {
		t.Fatalf("empty logout status = %d", emptyLogout.Code)
	}
}

func TestLoginRejectsInvalidCredentials(t *testing.T) {
	h := newHarness(t)
	h.register(t, "user@example.com")

	recorder := h.do(t, http.MethodPost, "/api/v1/auth/login",
		`{"email":"user@example.com","password":"wrongpassword"}`)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d", recorder.Code)
	}
	var problem sharedweb.Problem
	if err := json.Unmarshal(recorder.Body.Bytes(), &problem); err != nil {
		t.Fatal(err)
	}
	if problem.Detail != "Authentication is required or credentials are invalid." {
		t.Fatalf("detail = %q", problem.Detail)
	}
}

func TestRateLimitReturnsRetryAfter(t *testing.T) {
	h := newHarness(t)
	h.register(t, "user@example.com")

	var recorder *httptest.ResponseRecorder
	for attempt := 0; attempt < 21; attempt++ {
		recorder = h.do(t, http.MethodPost, "/api/v1/auth/login",
			`{"email":"user@example.com","password":"password123"}`)
	}
	if recorder.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d", recorder.Code)
	}
	if retryAfter := recorder.Header().Get("Retry-After"); retryAfter != "60" {
		t.Fatalf("Retry-After = %q", retryAfter)
	}
}

func TestInvalidRequestsDoNotConsumeTheIPQuota(t *testing.T) {
	h := newHarness(t)
	for attempt := 0; attempt < 25; attempt++ {
		if recorder := h.do(t, http.MethodPost, "/api/v1/auth/login", `{"email":"bad","password":""}`); recorder.Code != http.StatusBadRequest {
			t.Fatalf("attempt %d status = %d", attempt, recorder.Code)
		}
	}
	h.register(t, "user@example.com")
}

func TestClientIPTrustsForwardedForOnlyFromTrustedProxies(t *testing.T) {
	_, proxies, err := net.ParseCIDR("10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	trusted := []*net.IPNet{proxies}
	cases := []struct {
		name, remote, forwarded, want string
	}{
		{"direct client cannot choose its key", "203.0.113.44:5000", "198.51.100.8", "203.0.113.44"},
		{"trusted proxy supplies the client", "10.1.2.3:5000", "198.51.100.23", "198.51.100.23"},
		{"spoofed left-most hop is ignored", "10.1.2.3:5000", "1.1.1.1, 198.51.100.23", "198.51.100.23"},
		{"trusted hops are skipped", "10.1.2.3:5000", "198.51.100.23, 10.9.9.9", "198.51.100.23"},
		{"no header keeps the proxy", "10.1.2.3:5000", "", "10.1.2.3"},
		{"garbage header keeps the proxy", "10.1.2.3:5000", "not-an-ip", "10.1.2.3"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
			c.Request.RemoteAddr = testCase.remote
			if testCase.forwarded != "" {
				c.Request.Header.Set("X-Forwarded-For", testCase.forwarded)
			}
			if got := identityweb.ClientIP(c, trusted); got != testCase.want {
				t.Fatalf("ClientIP = %q, want %q", got, testCase.want)
			}
		})
	}
}

func TestCorrelationIDIsEchoedAndIncludedInProblems(t *testing.T) {
	h := newHarness(t)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(`{}`))
	request.Header.Set("X-Correlation-Id", "corr-123")
	recorder := httptest.NewRecorder()
	h.router.ServeHTTP(recorder, request)

	if echoed := recorder.Header().Get("X-Correlation-Id"); echoed != "corr-123" {
		t.Fatalf("correlation header = %q", echoed)
	}
	var problem sharedweb.Problem
	if err := json.Unmarshal(recorder.Body.Bytes(), &problem); err != nil {
		t.Fatal(err)
	}
	if problem.CorrelationID != "corr-123" {
		t.Fatalf("correlationId = %q", problem.CorrelationID)
	}
}
