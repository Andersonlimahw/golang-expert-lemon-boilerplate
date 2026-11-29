package web

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
	sharedweb "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/web"
)

type getHistory interface {
	Execute(context.Context, application.Principal, domain.PaymentID, int, int) (application.PaymentHistoryPage, error)
}

type HistoryHandlers struct {
	verifier sharedweb.TokenVerifier
	history  getHistory
}

func NewHistoryHandlers(verifier sharedweb.TokenVerifier, history getHistory) *HistoryHandlers {
	if verifier == nil || history == nil {
		panic("payments/web: history verifier and use case are required")
	}
	return &HistoryHandlers{verifier: verifier, history: history}
}

func (h *HistoryHandlers) Mount(router gin.IRouter) {
	payments := router.Group("/api/v1/payments", sharedweb.RequireBearer(h.verifier))
	payments.GET("/:id/history", h.getPaymentHistory)
}

func (h *HistoryHandlers) getPaymentHistory(c *gin.Context) {
	principal, ok := principalFrom(c)
	if !ok {
		return
	}
	id, ok := parsePaymentID(c)
	if !ok {
		return
	}
	page, size := 0, application.DefaultPageSize
	if raw := c.Query("page"); raw != "" {
		parsed, err := optionalInt(raw, "page")
		if err != nil {
			sharedweb.AbortProblem(c, err)
			return
		}
		page = *parsed
	}
	if raw := c.Query("size"); raw != "" {
		parsed, err := optionalInt(raw, "size")
		if err != nil {
			sharedweb.AbortProblem(c, err)
			return
		}
		size = *parsed
	}
	result, err := h.history.Execute(c.Request.Context(), principal, id, page, size)
	if err != nil {
		abortDomain(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}
