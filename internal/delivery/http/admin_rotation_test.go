package http

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAdminHandlerRotationAndXAdminSecret(t *testing.T) {
	h := NewAdminHandlerWithKeys(nil, nil, []string{"key-current-1, key-current-2", "key-prev-1"})

	if !h.VerifyKey("Bearer key-current-1") {
		t.Fatal("expected primary key 1 to succeed")
	}
	if !h.VerifyKey("key-current-2") {
		t.Fatal("expected primary key 2 to succeed")
	}
	if !h.VerifyKey("Bearer key-prev-1") {
		t.Fatal("expected previous key to succeed")
	}
	if h.VerifyKey("wrong-key") {
		t.Fatal("expected wrong key to fail")
	}

	req := httptest.NewRequest(http.MethodGet, "/v1/admin/services", nil)
	req.Header.Set("X-Admin-Secret", "key-prev-1")
	if !h.verifyAdminAuth(req) {
		t.Fatal("expected X-Admin-Secret fallback to succeed")
	}

	reqBad := httptest.NewRequest(http.MethodGet, "/v1/admin/services", nil)
	reqBad.Header.Set("X-Admin-Secret", "bad-secret")
	if h.verifyAdminAuth(reqBad) {
		t.Fatal("expected invalid X-Admin-Secret to fail")
	}
}
