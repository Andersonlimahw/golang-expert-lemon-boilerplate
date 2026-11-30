// Package wiremocktest starts a disposable WireMock container loaded with the
// repository's deploy/wiremock mappings for adapter integration tests. It
// needs Docker; without it the test fails, it never skips.
package wiremocktest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// Image is the pinned WireMock image (docs/platform-versions.md).
const Image = "wiremock/wiremock:3.13.2"

// Server is a running WireMock container.
type Server struct {
	// BaseURL is the http://host:port of the mapped container port.
	BaseURL string
}

// MappingsDir returns the absolute deploy/wiremock/mappings directory.
func MappingsDir(t testing.TB) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("wiremocktest: cannot locate source file")
	}
	// file = <repo>/internal/payments/adapters/internal/wiremocktest/wiremocktest.go
	return filepath.Join(filepath.Dir(file), "..", "..", "..", "..", "..", "deploy", "wiremock", "mappings")
}

// Start runs WireMock with every mapping in deploy/wiremock/mappings that
// matches one of the glob patterns (for example "fraud-*.json").
func Start(t testing.TB, patterns ...string) *Server {
	t.Helper()
	dir := MappingsDir(t)
	var files []testcontainers.ContainerFile
	for _, pattern := range patterns {
		matches, err := filepath.Glob(filepath.Join(dir, pattern))
		if err != nil || len(matches) == 0 {
			t.Fatalf("wiremocktest: no mappings match %q in %s (%v)", pattern, dir, err)
		}
		for _, match := range matches {
			files = append(files, testcontainers.ContainerFile{
				HostFilePath:      match,
				ContainerFilePath: "/home/wiremock/mappings/" + filepath.Base(match),
				FileMode:          0o644,
			})
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	container, err := testcontainers.Run(ctx, Image,
		testcontainers.WithExposedPorts("8080/tcp"),
		testcontainers.WithFiles(files...),
		testcontainers.WithWaitStrategy(
			wait.ForHTTP("/__admin/mappings").WithPort("8080/tcp").WithStartupTimeout(2*time.Minute),
		),
	)
	testcontainers.CleanupContainer(t, container)
	if err != nil {
		t.Fatalf("wiremocktest: start %s (Docker is required): %v", Image, err)
	}
	endpoint, err := container.PortEndpoint(ctx, "8080/tcp", "http")
	if err != nil {
		t.Fatalf("wiremocktest: resolve endpoint: %v", err)
	}
	return &Server{BaseURL: endpoint}
}

// AddStub registers an extra stub mapping (WireMock JSON).
func (s *Server) AddStub(t testing.TB, mapping string) {
	t.Helper()
	s.admin(t, "/__admin/mappings", mapping, http.StatusCreated, nil)
}

// Count returns how many journaled requests match the WireMock request
// pattern.
func (s *Server) Count(t testing.TB, pattern string) int {
	t.Helper()
	var out struct {
		Count int `json:"count"`
	}
	s.admin(t, "/__admin/requests/count", pattern, http.StatusOK, &out)
	return out.Count
}

// LoggedRequest is a journaled request.
type LoggedRequest struct {
	Method  string         `json:"method"`
	URL     string         `json:"url"`
	Headers map[string]any `json:"headers"`
	Body    string         `json:"body"`
}

// Find returns the journaled requests matching the pattern.
func (s *Server) Find(t testing.TB, pattern string) []LoggedRequest {
	t.Helper()
	var out struct {
		Requests []LoggedRequest `json:"requests"`
	}
	s.admin(t, "/__admin/requests/find", pattern, http.StatusOK, &out)
	return out.Requests
}

func (s *Server) admin(t testing.TB, path, body string, wantStatus int, out any) {
	t.Helper()
	resp, err := http.Post(s.BaseURL+path, "application/json", bytes.NewBufferString(body))
	if err != nil {
		t.Fatalf("wiremocktest: POST %s: %v", path, err)
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			t.Errorf("wiremocktest: close %s response body: %v", path, err)
		}
	}()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("wiremocktest: read %s response body: %v", path, err)
	}
	if resp.StatusCode != wantStatus {
		t.Fatalf("wiremocktest: POST %s = %d, want %d: %s", path, resp.StatusCode, wantStatus, raw)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("wiremocktest: decode %s: %v", path, err)
		}
	}
}
