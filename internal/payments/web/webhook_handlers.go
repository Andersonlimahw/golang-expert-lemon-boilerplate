package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strings"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	sharedweb "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/web"
	"github.com/gin-gonic/gin"
)

type processProviderWebhook interface {
	Execute(context.Context, application.WebhookCommand) (application.WebhookResult, error)
}

type WebhookHandlers struct{ process processProviderWebhook }

func NewWebhookHandlers(process processProviderWebhook) *WebhookHandlers {
	if process == nil {
		panic("payments/web: webhook use case is required")
	}
	return &WebhookHandlers{process: process}
}

// RegisterWebhookRoutes mounts the signature-authenticated endpoint without
// bearer middleware. The body limit is enforced before provider lookup.
func RegisterWebhookRoutes(router gin.IRouter, handlers *WebhookHandlers) {
	router.POST("/api/v1/webhooks/payments/:provider", handlers.receive)
}

func (h *WebhookHandlers) receive(c *gin.Context) {
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, application.MaxWebhookBodyBytes))
	if err != nil {
		sharedweb.Abort(c, http.StatusBadRequest, "Bad Request", "Invalid webhook request.")
		return
	}
	mediaType, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || !strings.EqualFold(mediaType, "application/json") {
		sharedweb.Abort(c, http.StatusUnsupportedMediaType, "Unsupported Media Type", "Webhook requests must use application/json.")
		return
	}
	result, err := h.process.Execute(c.Request.Context(), application.WebhookCommand{
		Provider:  c.Param("provider"),
		RawBody:   body,
		Signature: c.GetHeader("Stripe-Signature"),
	})
	if err != nil {
		switch {
		case errors.Is(err, application.ErrWebhookInvalidSignature), errors.Is(err, application.ErrWebhookInvalidPayload):
			sharedweb.Abort(c, http.StatusBadRequest, "Bad Request", "Invalid webhook request.")
		case errors.Is(err, application.ErrWebhookUnknownProvider):
			sharedweb.Abort(c, http.StatusNotFound, "Resource Not Found", "The requested provider was not found.")
		default:
			slog.Error("provider webhook processing failed", "provider", c.Param("provider"), "err", err)
			sharedweb.Abort(c, http.StatusInternalServerError, "Internal Server Error", "An unexpected error occurred.")
		}
		return
	}
	c.JSON(http.StatusOK, result)
}
