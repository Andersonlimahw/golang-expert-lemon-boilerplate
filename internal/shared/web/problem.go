package web

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/apperr"
)

// Problem is the RFC 7807 body used by the reference contract. Type is
// derived from the status so clients can branch on it.
type Problem struct {
	Type          string              `json:"type"`
	Title         string              `json:"title"`
	Status        int                 `json:"status"`
	Detail        string              `json:"detail"`
	Instance      string              `json:"instance,omitempty"`
	CorrelationID string              `json:"correlationId,omitempty"`
	InvalidParams map[string][]string `json:"invalidParams,omitempty"`
}

// Abort writes an RFC 7807 response and stops the Gin handler chain.
func Abort(c *gin.Context, status int, title, detail string) {
	problem := Problem{
		Type:          problemType(status),
		Title:         title,
		Status:        status,
		Detail:        detail,
		Instance:      c.Request.URL.Path,
		CorrelationID: CorrelationID(c),
	}
	writeProblem(c, status, problem)
}

const unauthorizedDetail = "Authentication is required or credentials are invalid."

// AbortProblem maps a classified application error to the contract response.
// Unknown errors become a generic 500 so internals never leak.
func AbortProblem(c *gin.Context, err error) {
	var classified *apperr.Error
	if !errors.As(err, &classified) {
		slog.Error("unhandled error", "path", c.Request.URL.Path, "err", err)
		Abort(c, http.StatusInternalServerError, "Internal Server Error", "An unexpected error occurred.")
		return
	}

	status, title := statusFor(classified.Kind)
	detail := classified.Detail
	switch classified.Kind {
	case apperr.KindUnauthorized:
		// The reference maps every AuthenticationException to one detail so
		// a client cannot tell unknown, revoked or expired credentials apart.
		detail = unauthorizedDetail
	case apperr.KindInternal, apperr.KindUnavailable:
		if classified.Cause != nil {
			slog.Error("request failed", "path", c.Request.URL.Path, "status", status, "err", classified.Cause)
		}
	}
	problem := Problem{
		Type:          problemType(status),
		Title:         title,
		Status:        status,
		Detail:        detail,
		Instance:      c.Request.URL.Path,
		CorrelationID: CorrelationID(c),
		InvalidParams: classified.InvalidParams,
	}
	if classified.Kind == apperr.KindRateLimit {
		c.Header("Retry-After", strconv.Itoa(classified.RetryAfterSecs))
	}
	writeProblem(c, status, problem)
}

// writeProblem sets the problem+json content type and aborts the chain.
func writeProblem(c *gin.Context, status int, problem Problem) {
	c.Header("Content-Type", "application/problem+json; charset=utf-8")
	c.AbortWithStatusJSON(status, problem)
}

func statusFor(kind apperr.Kind) (int, string) {
	switch kind {
	case apperr.KindValidation:
		return http.StatusBadRequest, "Validation Error"
	case apperr.KindUnauthorized:
		return http.StatusUnauthorized, "Unauthorized"
	case apperr.KindForbidden:
		return http.StatusForbidden, "Forbidden"
	case apperr.KindNotFound:
		return http.StatusNotFound, "Resource Not Found"
	case apperr.KindConflict:
		return http.StatusConflict, "Conflict"
	case apperr.KindRateLimit:
		return http.StatusTooManyRequests, "Rate Limit Exceeded"
	case apperr.KindUnavailable:
		return http.StatusServiceUnavailable, "Service Unavailable"
	default:
		return http.StatusInternalServerError, "Internal Server Error"
	}
}

func problemType(status int) string {
	return "urn:problem-type:" + strconv.Itoa(status)
}
