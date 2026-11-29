// Package web exposes the payments HTTP contract.
package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/domain"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/apperr"
	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/eventstore"
	sharedweb "github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/web"
)

const maxRequestBody = 16 << 10

type createPayment interface {
	Execute(context.Context, application.Principal, application.CreatePaymentCommand) (application.CreatePaymentResult, error)
}

type openProviderIntent interface {
	Execute(context.Context, domain.PaymentID) error
}

type getPayment interface {
	Execute(context.Context, application.Principal, domain.PaymentID) (application.PaymentView, error)
}

type listMyPayments interface {
	Execute(context.Context, application.Principal, application.PageRequest) (application.Page[application.PaymentView], error)
}

type listUnderReview interface {
	Execute(context.Context, application.Principal, application.PageRequest) (application.Page[application.PaymentView], error)
}

type reviewPayment interface {
	Execute(context.Context, application.Principal, domain.PaymentID, string) (application.PaymentView, error)
}

type confirmPayment interface {
	Execute(context.Context, application.Principal, domain.PaymentID) (application.PaymentView, error)
}

type cancelPayment interface {
	Execute(context.Context, application.Principal, domain.PaymentID, string) (application.PaymentView, error)
}

type writeLimiter interface {
	Allow(context.Context, string) (bool, int)
}

// Handlers contains the transport-facing payment operations.
type Handlers struct {
	verifier sharedweb.TokenVerifier
	limiter  writeLimiter
	create   createPayment
	provider openProviderIntent
	get      getPayment
	list     listMyPayments
	reviewQ  listUnderReview
	review   reviewPayment
	confirm  confirmPayment
	cancel   cancelPayment
}

// NewHandlers wires the HTTP adapter; every route dependency is required.
func NewHandlers(
	verifier sharedweb.TokenVerifier,
	limiter writeLimiter,
	create createPayment,
	provider openProviderIntent,
	get getPayment,
	list listMyPayments,
	reviewQ listUnderReview,
	review reviewPayment,
	confirm confirmPayment,
	cancel cancelPayment,
) *Handlers {
	if verifier == nil || limiter == nil || create == nil || provider == nil || get == nil || list == nil ||
		reviewQ == nil || review == nil || confirm == nil || cancel == nil {
		panic("payments/web: every dependency is required")
	}
	return &Handlers{verifier: verifier, limiter: limiter, create: create, provider: provider,
		get: get, list: list, reviewQ: reviewQ, review: review, confirm: confirm, cancel: cancel}
}

// RegisterRoutes mounts the authenticated payments surface.
func RegisterRoutes(router gin.IRouter, handlers *Handlers) {
	payments := router.Group("/api/v1/payments", sharedweb.RequireBearer(handlers.verifier))
	payments.POST("", handlers.createPayment)
	payments.GET("/under-review", handlers.listUnderReview)
	payments.GET("", handlers.listPayments)
	payments.GET("/:id", handlers.getPayment)
	payments.POST("/:id/review", handlers.reviewPayment)
	payments.POST("/:id/confirm", handlers.confirmPayment)
	payments.POST("/:id/cancel", handlers.cancelPayment)
}

type createRequest struct {
	Amount      json.Number `json:"amount"`
	Currency    string      `json:"currency"`
	Description *string     `json:"description"`
}

func (h *Handlers) createPayment(c *gin.Context) {
	principal, ok := principalFrom(c)
	if !ok || !requireRoles(c, principal, application.RoleUser, application.RoleAdmin) {
		return
	}
	var request createRequest
	if !bindJSON(c, &request) {
		return
	}
	description := ""
	if request.Description != nil {
		description = *request.Description
	}
	if problem := validateCreate(request, description); problem != nil {
		sharedweb.AbortProblem(c, problem)
		return
	}
	if !h.allowWrite(c, principal) {
		return
	}
	ctx := withActorMetadata(c, principal)
	result, err := h.create.Execute(ctx, principal, application.CreatePaymentCommand{
		IdempotencyKey: c.GetHeader("Idempotency-Key"),
		Amount:         request.Amount.String(),
		Currency:       request.Currency,
		Description:    description,
	})
	if err != nil {
		if errors.Is(err, domain.ErrDeclined) {
			if result.Replayed {
				c.Header("Idempotent-Replayed", "true")
			}
			problem(c, http.StatusUnprocessableEntity, "Payment Declined", domain.DeclinedPublicMessage)
			return
		}
		abortDomain(c, err)
		return
	}
	if result.Replayed {
		c.Header("Idempotent-Replayed", "true")
	} else if result.Payment.Status == domain.StatusPending {
		// CreatePayment has committed its event, projection and idempotency
		// response before this separate PSP call starts.
		if err := h.provider.Execute(ctx, result.Payment.ID); err != nil {
			slog.Warn("provider intent was not recorded after payment creation", "payment_id", result.Payment.ID)
		}
	}
	if result.StatusCode == http.StatusCreated {
		c.Header("Location", "/api/v1/payments/"+string(result.Payment.ID))
	}
	c.JSON(result.StatusCode, result.Payment)
}

func validateCreate(request createRequest, description string) error {
	params := make(map[string][]string)
	if strings.TrimSpace(request.Amount.String()) == "" {
		params["amount"] = []string{"Amount is required"}
	} else if _, err := domain.ParseAmount(request.Amount.String()); err != nil {
		params["amount"] = []string{err.Error()}
	}
	if strings.TrimSpace(request.Currency) == "" {
		params["currency"] = []string{"Currency is required"}
	} else if _, err := domain.ParseCurrency(request.Currency); err != nil {
		params["currency"] = []string{err.Error()}
	}
	if err := domain.ValidateDescription(description); err != nil {
		params["description"] = []string{err.Error()}
	}
	if len(params) == 0 {
		return nil
	}
	return apperr.FieldValidation("Invalid request parameters.", params)
}

func (h *Handlers) getPayment(c *gin.Context) {
	principal, ok := principalFrom(c)
	if !ok {
		return
	}
	id, ok := parsePaymentID(c)
	if !ok {
		return
	}
	view, err := h.get.Execute(c.Request.Context(), principal, id)
	if err != nil {
		abortDomain(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

func (h *Handlers) listPayments(c *gin.Context) {
	principal, ok := principalFrom(c)
	if !ok {
		return
	}
	page, ok := pageRequest(c)
	if !ok {
		return
	}
	result, err := h.list.Execute(c.Request.Context(), principal, page)
	if err != nil {
		abortDomain(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}

func (h *Handlers) listUnderReview(c *gin.Context) {
	principal, ok := principalFrom(c)
	if !ok {
		return
	}
	page, ok := pageRequest(c)
	if !ok {
		return
	}
	result, err := h.reviewQ.Execute(c.Request.Context(), principal, page)
	if err != nil {
		abortDomain(c, err)
		return
	}
	c.JSON(http.StatusOK, result)
}

func (h *Handlers) reviewPayment(c *gin.Context) {
	principal, ok := principalFrom(c)
	if !ok || !requireRoles(c, principal, application.RoleAdmin, application.RoleFraudReviewer) {
		return
	}
	id, ok := parsePaymentID(c)
	if !ok {
		return
	}
	decision := c.Query("decision")
	if decision != "APPROVE" && decision != "REJECT" {
		sharedweb.AbortProblem(c, apperr.FieldValidation("Invalid request parameters.", map[string][]string{
			"decision": {"decision must be one of: APPROVE, REJECT"},
		}))
		return
	}
	if !h.allowWrite(c, principal) {
		return
	}
	view, err := h.review.Execute(withActorMetadata(c, principal), principal, id, decision)
	if err != nil {
		abortDomain(c, err)
		return
	}
	if decision == "APPROVE" && view.Status == domain.StatusPending {
		if err := h.provider.Execute(withActorMetadata(c, principal), view.ID); err != nil {
			slog.Warn("provider intent was not recorded after payment review", "payment_id", view.ID)
		}
	}
	c.JSON(http.StatusOK, view)
}

func (h *Handlers) confirmPayment(c *gin.Context) {
	principal, ok := principalFrom(c)
	if !ok || !requireRoles(c, principal, application.RoleUser, application.RoleAdmin) {
		return
	}
	id, ok := parsePaymentID(c)
	if !ok || !h.allowWrite(c, principal) {
		return
	}
	view, err := h.confirm.Execute(withActorMetadata(c, principal), principal, id)
	if err != nil {
		abortDomain(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

func (h *Handlers) cancelPayment(c *gin.Context) {
	principal, ok := principalFrom(c)
	if !ok || !requireRoles(c, principal, application.RoleUser, application.RoleAdmin) {
		return
	}
	id, ok := parsePaymentID(c)
	if !ok || !h.allowWrite(c, principal) {
		return
	}
	view, err := h.cancel.Execute(withActorMetadata(c, principal), principal, id, c.Query("reason"))
	if err != nil {
		abortDomain(c, err)
		return
	}
	c.JSON(http.StatusOK, view)
}

func principalFrom(c *gin.Context) (application.Principal, bool) {
	principal, ok := sharedweb.PrincipalFrom(c)
	if !ok {
		sharedweb.Abort(c, http.StatusUnauthorized, "Unauthorized", "Authentication is required or credentials are invalid.")
		return application.Principal{}, false
	}
	roles := make([]application.Role, 0, len(principal.Roles))
	for _, role := range principal.Roles {
		roles = append(roles, application.Role(role))
	}
	return application.Principal{UserID: domain.UserID(principal.UserID), Roles: roles}, true
}

func requireRoles(c *gin.Context, principal application.Principal, allowed ...application.Role) bool {
	if principal.HasAnyRole(allowed...) {
		return true
	}
	sharedweb.AbortProblem(c, apperr.Forbidden("Access denied"))
	return false
}

func (h *Handlers) allowWrite(c *gin.Context, principal application.Principal) bool {
	allowed, retryAfter := h.limiter.Allow(c.Request.Context(), string(principal.UserID))
	if allowed {
		return true
	}
	sharedweb.AbortProblem(c, apperr.RateLimit("Too many payment writes. Please retry later.", retryAfter))
	return false
}

func withActorMetadata(c *gin.Context, principal application.Principal) context.Context {
	return eventstore.ContextWithMetadata(c.Request.Context(), eventstore.Metadata{
		CorrelationID: sharedweb.CorrelationID(c), ActorID: string(principal.UserID),
	})
}

func parsePaymentID(c *gin.Context) (domain.PaymentID, bool) {
	raw := c.Param("id")
	if _, err := uuid.Parse(raw); err != nil {
		sharedweb.AbortProblem(c, apperr.Validation("Payment id must be a UUID."))
		return "", false
	}
	return domain.PaymentID(raw), true
}

func pageRequest(c *gin.Context) (application.PageRequest, bool) {
	page, err := optionalInt(c.Query("page"), "page")
	if err != nil {
		sharedweb.AbortProblem(c, err)
		return application.PageRequest{}, false
	}
	size, err := optionalInt(c.Query("size"), "size")
	if err != nil {
		sharedweb.AbortProblem(c, err)
		return application.PageRequest{}, false
	}
	request, err := application.NewPageRequest(page, size, c.Query("sort"))
	if err != nil {
		abortDomain(c, err)
		return application.PageRequest{}, false
	}
	return request, true
}

func optionalInt(raw, name string) (*int, error) {
	if raw == "" {
		return nil, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return nil, apperr.FieldValidation("Invalid request parameters.", map[string][]string{
			name: {fmt.Sprintf("%s must be an integer", name)},
		})
	}
	return &value, nil
}

func bindJSON(c *gin.Context, target any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxRequestBody)
	decoder := json.NewDecoder(c.Request.Body)
	decoder.UseNumber()
	if err := decoder.Decode(target); err != nil {
		malformed(c)
		return false
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		malformed(c)
		return false
	}
	return true
}

func malformed(c *gin.Context) {
	sharedweb.Abort(c, http.StatusBadRequest, "Malformed Request", "Malformed JSON request body.")
}

func problem(c *gin.Context, status int, title, detail string) {
	sharedweb.Abort(c, status, title, detail)
}

func abortDomain(c *gin.Context, err error) {
	switch {
	case errors.Is(err, domain.ErrValidation):
		problem(c, http.StatusBadRequest, "Validation Error", err.Error())
	case errors.Is(err, domain.ErrNotFound):
		problem(c, http.StatusNotFound, "Resource Not Found", err.Error())
	case errors.Is(err, domain.ErrForbidden):
		problem(c, http.StatusForbidden, "Forbidden", err.Error())
	case errors.Is(err, domain.ErrConflict), errors.Is(err, domain.ErrInvalidState):
		problem(c, http.StatusConflict, "Conflict", err.Error())
	case errors.Is(err, domain.ErrDeclined):
		problem(c, http.StatusUnprocessableEntity, "Payment Declined", domain.DeclinedPublicMessage)
	case errors.Is(err, domain.ErrTransient):
		slog.Error("payment operation is temporarily unavailable", "path", c.Request.URL.Path)
		problem(c, http.StatusServiceUnavailable, "Service Unavailable", "The payment request could not be completed.")
	default:
		slog.Error("unhandled payments error", "path", c.Request.URL.Path, "err", err)
		problem(c, http.StatusInternalServerError, "Internal Server Error", "An unexpected error occurred.")
	}
}
