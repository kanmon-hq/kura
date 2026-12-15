package http

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCORSMiddlewareDisabledWhenEmpty(t *testing.T) {
	middleware := CORSMiddleware(nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/v1/admin/services", nil)
	req.Header.Set("Origin", "http://localhost:5173")
	rec := httptest.NewRecorder()
	middleware.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected no CORS header when disabled, got %q", got)
	}
}

func TestCORSMiddlewareWildcard(t *testing.T) {
	middleware := CORSMiddleware([]string{"*"}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodOptions, "/v1/admin/services", nil)
	req.Header.Set("Origin", "http://localhost:5173")
	req.Header.Set("Access-Control-Request-Method", "PATCH")
	rec := httptest.NewRecorder()
	middleware.ServeHTTP(rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("expected *, got %q", got)
	}
}

func TestCORSMiddlewareAllowedOriginAndRejection(t *testing.T) {
	middleware := CORSMiddleware([]string{"http://localhost:5173"}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Allowed preflight
	reqOK := httptest.NewRequest(http.MethodOptions, "/v1/admin/services", nil)
	reqOK.Header.Set("Origin", "http://localhost:5173")
	reqOK.Header.Set("Access-Control-Request-Method", "GET")
	recOK := httptest.NewRecorder()
	middleware.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusNoContent {
		t.Fatalf("expected 204, got %d", recOK.Code)
	}
	if got := recOK.Header().Get("Access-Control-Allow-Origin"); got != "http://localhost:5173" {
		t.Fatalf("expected http://localhost:5173, got %q", got)
	}

	// Disallowed preflight -> 403
	reqDeny := httptest.NewRequest(http.MethodOptions, "/v1/admin/services", nil)
	reqDeny.Header.Set("Origin", "https://evil.example.com")
	reqDeny.Header.Set("Access-Control-Request-Method", "GET")
	recDeny := httptest.NewRecorder()
	middleware.ServeHTTP(recDeny, reqDeny)
	if recDeny.Code != http.StatusForbidden {
		t.Fatalf("expected 403, got %d", recDeny.Code)
	}
}
