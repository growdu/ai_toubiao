package middleware

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The request id used to be stored under a package-local contextKey while
// the Logger read it back with logger.RequestIDFrom, which only knows the
// shared key. Every log line therefore carried an empty "rid" field.
func TestRequestIDIsReadableByLogger(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))

	h := RequestID(Logger(log)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))

	req := httptest.NewRequest(http.MethodGet, "/api/v1/kb/search", nil)
	req.Header.Set("X-Request-ID", "rid-123")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if got := w.Header().Get("X-Request-ID"); got != "rid-123" {
		t.Errorf("X-Request-ID header = %q, want %q", got, "rid-123")
	}
	if !strings.Contains(buf.String(), `"rid":"rid-123"`) {
		t.Fatalf("log output missing the request id: %s", buf.String())
	}
}

func TestRequestIDGeneratesOneWhenAbsent(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))

	h := RequestID(Logger(log)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/kb/search", nil))

	if w.Header().Get("X-Request-ID") == "" {
		t.Error("expected a generated X-Request-ID header")
	}
	if !strings.Contains(buf.String(), `"rid":"`) {
		t.Fatalf("log output missing a generated request id: %s", buf.String())
	}
}

func TestRecoverReturnsStructured500(t *testing.T) {
	log := slog.New(slog.NewJSONHandler(io.Discard, nil))
	h := Recover(log)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		panic("boom")
	}))

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/kb/search", nil))

	if w.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", w.Code)
	}
	if !strings.Contains(w.Body.String(), "INTERNAL_ERROR") {
		t.Errorf("body = %q, want the structured INTERNAL_ERROR envelope", w.Body.String())
	}
}
