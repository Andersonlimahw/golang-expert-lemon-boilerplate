package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/payments/application"
	"github.com/gin-gonic/gin"
)

type webhookProcessorStub struct {
	result application.WebhookResult
	err    error
	calls  int
	cmd    application.WebhookCommand
}

func (s *webhookProcessorStub) Execute(_ context.Context, command application.WebhookCommand) (application.WebhookResult, error) {
	s.calls++
	s.cmd = command
	return s.result, s.err
}

func webhookRouter(processor processProviderWebhook) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	RegisterWebhookRoutes(router, NewWebhookHandlers(processor))
	return router
}

func TestWebhookHandlerAcceptsSignatureWithoutBearerAndReturnsOutcome(t *testing.T) {
	processor := &webhookProcessorStub{result: application.WebhookResult{
		Provider: "stripe", EventID: "evt_1", Outcome: application.WebhookCompleted,
	}}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/payments/stripe", strings.NewReader(`{"id":"evt_1"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Stripe-Signature", "t=1,v1=signature")
	response := httptest.NewRecorder()
	webhookRouter(processor).ServeHTTP(response, request)
	if response.Code != http.StatusOK || processor.calls != 1 || processor.cmd.Provider != "stripe" ||
		processor.cmd.Signature != "t=1,v1=signature" || string(processor.cmd.RawBody) != `{"id":"evt_1"}` {
		t.Fatalf("response=%d %s; processor calls=%d command=%#v", response.Code, response.Body.String(), processor.calls, processor.cmd)
	}
	if !strings.Contains(response.Body.String(), `"outcome":"COMPLETED"`) {
		t.Fatalf("response body = %s", response.Body.String())
	}
}

func TestWebhookHandlerMapsErrorsAndChecksBodyLimit(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want int
	}{
		{name: "unknown provider", err: application.ErrWebhookUnknownProvider, want: http.StatusNotFound},
		{name: "invalid signature", err: application.ErrWebhookInvalidSignature, want: http.StatusBadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			processor := &webhookProcessorStub{err: test.err}
			request := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/payments/stripe", strings.NewReader(`{}`))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			webhookRouter(processor).ServeHTTP(response, request)
			if response.Code != test.want || processor.calls != 1 {
				t.Fatalf("status=%d calls=%d, want %d and one call", response.Code, processor.calls, test.want)
			}
		})
	}

	processor := &webhookProcessorStub{}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/payments/unknown", strings.NewReader(strings.Repeat("x", application.MaxWebhookBodyBytes+1)))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	webhookRouter(processor).ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest || processor.calls != 0 {
		t.Fatalf("oversized request status=%d processor calls=%d", response.Code, processor.calls)
	}

	processor.err = errors.New("database unavailable")
	request = httptest.NewRequest(http.MethodPost, "/api/v1/webhooks/payments/stripe", strings.NewReader(`{}`))
	request.Header.Set("Content-Type", "application/json")
	response = httptest.NewRecorder()
	webhookRouter(processor).ServeHTTP(response, request)
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("internal failure status = %d, want 500", response.Code)
	}
}
