// Package web holds transport plumbing shared by the business modules:
// correlation identifiers and RFC 7807 problem responses.
package web

import (
	"regexp"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/id"
)

// CorrelationHeader is the request/response header carrying the correlation id.
const CorrelationHeader = "X-Correlation-Id"

const correlationKey = "correlationId"

var safeCorrelationID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// Correlation is a Gin middleware mirroring the reference filter: it keeps a
// safe incoming id or generates one, echoes it, and exposes it on the request
// context so problem responses can include it.
func Correlation() gin.HandlerFunc {
	return func(c *gin.Context) {
		correlationID := strings.TrimSpace(c.GetHeader(CorrelationHeader))
		if !safeCorrelationID.MatchString(correlationID) {
			correlationID = id.NewUUID()
		}
		c.Set(correlationKey, correlationID)
		c.Header(CorrelationHeader, correlationID)
		c.Next()
	}
}

// CorrelationID returns the id set by Correlation, or "" outside it.
func CorrelationID(c *gin.Context) string {
	if value, ok := c.Get(correlationKey); ok {
		if correlationID, ok := value.(string); ok {
			return correlationID
		}
	}
	return ""
}
