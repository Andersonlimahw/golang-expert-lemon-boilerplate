// Package web exposes the identity HTTP contract.
package web

import (
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/identity/domain"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/apperr"
	sharedweb "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/web"
)

// maxBodyBytes bounds auth request bodies; the largest valid one is far
// smaller (255-char email, 100-char password, 120-char display name).
const maxBodyBytes = 16 << 10

// Handlers wires the auth endpoints.
type Handlers struct {
	service        *application.Service
	trustedProxies []*net.IPNet
}

// NewHandlers builds the HTTP adapter.
func NewHandlers(service *application.Service, trustedProxies []*net.IPNet) *Handlers {
	return &Handlers{service: service, trustedProxies: trustedProxies}
}

type registerRequest struct {
	Email       string `json:"email"`
	Password    string `json:"password"`
	DisplayName string `json:"displayName"`
}

type loginRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

type refreshRequest struct {
	RefreshToken string `json:"refreshToken"`
}

type userResponse struct {
	ID          string   `json:"id"`
	Email       string   `json:"email"`
	DisplayName string   `json:"displayName"`
	Roles       []string `json:"roles"`
}

// RegisterRoutes mounts the public auth surface.
func RegisterRoutes(router gin.IRouter, handlers *Handlers, verifiers ...sharedweb.TokenVerifier) {
	if len(verifiers) > 1 {
		panic("identity/web: at most one token verifier is allowed")
	}
	auth := router.Group("/api/v1/auth")
	auth.POST("/register", handlers.register)
	auth.POST("/login", handlers.login)
	auth.POST("/refresh", handlers.refresh)
	auth.POST("/logout", handlers.logout)
	if len(verifiers) == 1 && verifiers[0] != nil {
		users := router.Group("/api/v1/users")
		users.Use(sharedweb.RequireBearer(verifiers[0]))
		users.DELETE("/:userId", handlers.eraseUser)
	}
}

func (h *Handlers) eraseUser(c *gin.Context) {
	userID, err := uuid.Parse(c.Param("userId"))
	if err != nil || userID == uuid.Nil {
		sharedweb.Abort(c, http.StatusBadRequest, "Bad Request", "User id must be a UUID.")
		return
	}
	principal, ok := sharedweb.PrincipalFrom(c)
	if !ok {
		sharedweb.Abort(c, http.StatusUnauthorized, "Unauthorized", "Full authentication is required to access this resource.")
		return
	}
	if err := h.service.EraseUser(c.Request.Context(), userID.String(), principal.UserID, principal.HasRole("ADMIN")); err != nil {
		sharedweb.AbortProblem(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// Request DTOs are validated before any quota is consumed, matching the
// reference where bean validation runs before the controller body.

func (h *Handlers) register(c *gin.Context) {
	var request registerRequest
	if !bindJSON(c, &request) {
		return
	}
	if problem := validateRegister(request); problem != nil {
		sharedweb.AbortProblem(c, problem)
		return
	}
	user, err := h.service.Register(c.Request.Context(), ClientIP(c, h.trustedProxies), request.Email, request.Password, request.DisplayName)
	if err != nil {
		sharedweb.AbortProblem(c, err)
		return
	}
	c.Header("Location", "/api/v1/users/"+user.ID)
	c.JSON(http.StatusCreated, userResponse{
		ID:          user.ID,
		Email:       user.Email,
		DisplayName: user.DisplayName,
		Roles:       user.Roles,
	})
}

func (h *Handlers) login(c *gin.Context) {
	var request loginRequest
	if !bindJSON(c, &request) {
		return
	}
	if problem := validateLogin(request); problem != nil {
		sharedweb.AbortProblem(c, problem)
		return
	}
	tokens, err := h.service.Login(c.Request.Context(), ClientIP(c, h.trustedProxies), request.Email, request.Password)
	if err != nil {
		sharedweb.AbortProblem(c, err)
		return
	}
	c.JSON(http.StatusOK, tokens)
}

func (h *Handlers) refresh(c *gin.Context) {
	var request refreshRequest
	if !bindJSON(c, &request) {
		return
	}
	if strings.TrimSpace(request.RefreshToken) == "" {
		sharedweb.AbortProblem(c, invalid(map[string][]string{"refreshToken": {"Refresh token is required"}}))
		return
	}
	tokens, err := h.service.Refresh(c.Request.Context(), ClientIP(c, h.trustedProxies), request.RefreshToken)
	if err != nil {
		sharedweb.AbortProblem(c, err)
		return
	}
	c.JSON(http.StatusOK, tokens)
}

// logout accepts an absent body, an empty body or {"refreshToken": ...}.
func (h *Handlers) logout(c *gin.Context) {
	var request refreshRequest
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxBodyBytes))
	if err != nil {
		malformed(c)
		return
	}
	if len(strings.TrimSpace(string(body))) > 0 {
		if err := json.Unmarshal(body, &request); err != nil {
			malformed(c)
			return
		}
	}
	if err := h.service.Logout(c.Request.Context(), request.RefreshToken); err != nil {
		sharedweb.AbortProblem(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func validateRegister(request registerRequest) error {
	params := map[string][]string{}
	if strings.TrimSpace(request.Email) == "" {
		params["email"] = []string{"Email is required"}
	} else if _, err := domain.NormalizeEmail(request.Email); err != nil {
		params["email"] = []string{"Email must be valid"}
	}
	if strings.TrimSpace(request.Password) == "" {
		params["password"] = []string{"Password is required"}
	} else if err := domain.ValidatePassword(request.Password); err != nil {
		params["password"] = []string{"Password must be between 8 and 100 characters"}
	}
	if strings.TrimSpace(request.DisplayName) == "" {
		params["displayName"] = []string{"Display name is required"}
	} else if err := domain.ValidateDisplayName(request.DisplayName); err != nil {
		params["displayName"] = []string{"Display name must be between 2 and 120 characters"}
	}
	return invalid(params)
}

func validateLogin(request loginRequest) error {
	params := map[string][]string{}
	if strings.TrimSpace(request.Email) == "" {
		params["email"] = []string{"Email is required"}
	} else if _, err := domain.NormalizeEmail(request.Email); err != nil {
		params["email"] = []string{"Email must be valid"}
	}
	if strings.TrimSpace(request.Password) == "" {
		params["password"] = []string{"Password is required"}
	}
	return invalid(params)
}

func invalid(params map[string][]string) error {
	if len(params) == 0 {
		return nil
	}
	return apperr.FieldValidation("Invalid request parameters.", params)
}

func bindJSON(c *gin.Context, target any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxBodyBytes)
	if err := c.ShouldBindJSON(target); err != nil {
		malformed(c)
		return false
	}
	return true
}

func malformed(c *gin.Context) {
	sharedweb.Abort(c, http.StatusBadRequest, "Malformed Request", "Malformed JSON request body.")
}

// ClientIP returns the caller address used as the IP rate-limit key. Like
// Tomcat's RemoteIpValve in the reference, X-Forwarded-For is honored only
// when the socket peer is a trusted proxy, and the chain is walked from the
// right, skipping trusted proxies, so a client cannot choose its own key by
// prepending addresses.
func ClientIP(c *gin.Context, trusted []*net.IPNet) string {
	remoteHost, _, err := net.SplitHostPort(c.Request.RemoteAddr)
	if err != nil {
		remoteHost = c.Request.RemoteAddr
	}
	remoteIP := net.ParseIP(remoteHost)
	if remoteIP == nil {
		return strings.TrimSpace(remoteHost)
	}
	if !isTrusted(remoteIP, trusted) {
		return remoteIP.String()
	}
	var hops []string
	for _, header := range c.Request.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(header, ",")...)
	}
	client := remoteIP
	for index := len(hops) - 1; index >= 0; index-- {
		candidate := net.ParseIP(strings.TrimSpace(hops[index]))
		if candidate == nil {
			// An unparsable hop ends the trusted chain; keep the last good one.
			break
		}
		client = candidate
		if !isTrusted(candidate, trusted) {
			break
		}
	}
	return client.String()
}

func isTrusted(ip net.IP, trusted []*net.IPNet) bool {
	for _, network := range trusted {
		if network.Contains(ip) {
			return true
		}
	}
	return false
}
