// Package outbound holds the HTTP plumbing shared by the payments provider
// adapters (fraud screening, PSP).
package outbound

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Andersonlimahw/golang-expert-lemon-boilerplate/internal/shared/resilience"
)

// MaxResponseBytes bounds how much of a provider response is read.
const MaxResponseBytes = 64 << 10

// NewHTTPClient returns a client with a dial timeout and no overall timeout:
// the resilience time limiter bounds each attempt through the request
// context. Redirects are not followed, so a 3xx is never a decision.
func NewHTTPClient(connectTimeout time.Duration, maxIdlePerHost int) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	dialer := &net.Dialer{Timeout: connectTimeout, KeepAlive: 30 * time.Second}
	transport.DialContext = dialer.DialContext
	transport.MaxIdleConnsPerHost = maxIdlePerHost
	return &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// ParseBaseURL validates an absolute http(s) base URL without query or
// fragment and returns it without a trailing slash. requireHTTPS rejects
// plain http (production).
func ParseBaseURL(name, raw string, requireHTTPS bool) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.RawQuery != "" || parsed.Fragment != "" || parsed.User != nil {
		return "", fmt.Errorf("%s must be an absolute http(s) URL without credentials, query or fragment", name)
	}
	if requireHTTPS && parsed.Scheme != "https" {
		return "", fmt.Errorf("%s must use https in production", name)
	}
	return strings.TrimRight(parsed.String(), "/"), nil
}

// Response is a provider status and bounded body.
type Response struct {
	Status int
	Body   []byte
}

// Do sends the request and reads at most MaxResponseBytes. Transport and
// read failures are marked transient (retried, breaker failures).
func Do(ctx context.Context, client *http.Client, request *http.Request) (Response, error) {
	resp, err := client.Do(request.WithContext(ctx))
	if err != nil {
		return Response{}, resilience.Transient(err)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxResponseBytes))
	closeErr := resp.Body.Close()
	if err != nil {
		return Response{}, resilience.Transient(err)
	}
	if closeErr != nil {
		return Response{}, resilience.Transient(closeErr)
	}
	return Response{Status: resp.StatusCode, Body: body}, nil
}
