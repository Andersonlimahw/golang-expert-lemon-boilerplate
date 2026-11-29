package web

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/notifications/application"
	sharedweb "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/web"
)

type listNotifications interface {
	Execute(context.Context, string) ([]application.Notification, error)
}

type Handlers struct {
	verifier sharedweb.TokenVerifier
	list     listNotifications
}

func NewHandlers(verifier sharedweb.TokenVerifier, list listNotifications) *Handlers {
	if verifier == nil || list == nil {
		panic("notifications/web: verifier and list use case are required")
	}
	return &Handlers{verifier: verifier, list: list}
}

func (h *Handlers) Mount(router gin.IRouter) {
	group := router.Group("/api/v1/notifications", sharedweb.RequireBearer(h.verifier))
	group.GET("", h.listNotifications)
}

func (h *Handlers) listNotifications(c *gin.Context) {
	principal, ok := sharedweb.PrincipalFrom(c)
	if !ok {
		sharedweb.Abort(c, http.StatusUnauthorized, "Unauthorized", "Authentication is required or credentials are invalid.")
		return
	}
	items, err := h.list.Execute(c.Request.Context(), principal.UserID)
	if err != nil {
		sharedweb.Abort(c, http.StatusInternalServerError, "Internal Server Error", "The notifications could not be loaded.")
		return
	}
	c.JSON(http.StatusOK, items)
}
