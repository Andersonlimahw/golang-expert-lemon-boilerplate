package web

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

const principalKey = "auth.principal"

// authenticationRequired mirrors the reference authentication entry point.
const authenticationRequired = "Full authentication is required to access this resource."

// Principal is the caller identity proven by a verified bearer access token.
// It is the only source of userId and roles for business modules; request
// bodies, query strings and custom headers are never consulted.
type Principal struct {
	UserID string
	Roles  []string
}

// HasRole reports whether the principal holds role (for example "ADMIN").
func (p Principal) HasRole(role string) bool {
	for _, candidate := range p.Roles {
		if candidate == role {
			return true
		}
	}
	return false
}

// TokenVerifier validates a raw bearer access token. Implementations must
// check algorithm, key id, signature, issuer, audience and expiry.
type TokenVerifier interface {
	VerifyAccessToken(rawToken string) (Principal, error)
}

// RequireBearer authenticates the request with the Authorization: Bearer
// header and stores the verified Principal in the Gin context. Any failure is
// a 401 problem document without detail about why verification failed.
func RequireBearer(verifier TokenVerifier) gin.HandlerFunc {
	if verifier == nil {
		panic("web: RequireBearer needs a TokenVerifier")
	}
	return func(c *gin.Context) {
		scheme, rawToken, found := strings.Cut(c.GetHeader("Authorization"), " ")
		rawToken = strings.TrimSpace(rawToken)
		if !found || !strings.EqualFold(scheme, "Bearer") || rawToken == "" {
			Abort(c, http.StatusUnauthorized, "Unauthorized", authenticationRequired)
			return
		}
		principal, err := verifier.VerifyAccessToken(rawToken)
		if err != nil || strings.TrimSpace(principal.UserID) == "" {
			Abort(c, http.StatusUnauthorized, "Unauthorized", authenticationRequired)
			return
		}
		if principal.Roles == nil {
			principal.Roles = []string{}
		}
		c.Set(principalKey, principal)
		c.Next()
	}
}

// PrincipalFrom returns the verified caller set by RequireBearer.
func PrincipalFrom(c *gin.Context) (Principal, bool) {
	value, ok := c.Get(principalKey)
	if !ok {
		return Principal{}, false
	}
	principal, ok := value.(Principal)
	return principal, ok
}
