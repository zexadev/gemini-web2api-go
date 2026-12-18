package app

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAdminLoginRateLimit(t *testing.T) {
	oldToken := cfg.AdminToken
	cfg.AdminToken = "test-admin-token"
	adminLoginGuard.resetAll()
	t.Cleanup(func() {
		cfg.AdminToken = oldToken
		adminLoginGuard.resetAll()
	})

	doLogin := func(ip, token string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/admin/api/login", strings.NewReader(`{"token":"`+token+`"}`))
		req.RemoteAddr = ip + ":4242"
		handleAdminLogin(rec, req)
		return rec
	}

	for i := 0; i < adminLoginMaxFailures; i++ {
		rec := doLogin("203.0.113.10", "wrong")
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d status = %d, want 401", i+1, rec.Code)
		}
	}
	rec := doLogin("203.0.113.10", "wrong")
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("after %d failures status = %d, want 429", adminLoginMaxFailures, rec.Code)
	}
	retry, err := strconv.Atoi(rec.Header().Get("Retry-After"))
	if err != nil || retry <= 0 {
		t.Fatalf("expected positive Retry-After, got %q", rec.Header().Get("Retry-After"))
	}
	// A different client is unaffected and a correct token succeeds.
	if rec := doLogin("203.0.113.11", "test-admin-token"); rec.Code != http.StatusOK {
		t.Fatalf("other client login status = %d, want 200", rec.Code)
	}
	if rec := doLogin("203.0.113.10", "test-admin-token"); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("rate-limited client status = %d, want 429 until the window expires", rec.Code)
	}
}

func TestAdminLoginRateLimitSuccessResets(t *testing.T) {
	oldToken := cfg.AdminToken
	cfg.AdminToken = "test-admin-token"
	adminLoginGuard.resetAll()
	t.Cleanup(func() {
		cfg.AdminToken = oldToken
		adminLoginGuard.resetAll()
	})
	doLogin := func(token string) int {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/admin/api/login", strings.NewReader(`{"token":"`+token+`"}`))
		req.RemoteAddr = "203.0.113.20:4242"
		handleAdminLogin(rec, req)
		return rec.Code
	}
	for i := 0; i < adminLoginMaxFailures-1; i++ {
		if code := doLogin("wrong"); code != http.StatusUnauthorized {
			t.Fatalf("status = %d", code)
		}
	}
	if code := doLogin("test-admin-token"); code != http.StatusOK {
		t.Fatalf("success status = %d", code)
	}
	for i := 0; i < adminLoginMaxFailures; i++ {
		if code := doLogin("wrong"); code != http.StatusUnauthorized {
			t.Fatalf("after reset failures should start over, got %d", code)
		}
	}
}

func TestAdminCrossOriginCookieMutationRejected(t *testing.T) {
	oldToken := cfg.AdminToken
	cfg.AdminToken = "test-admin-token"
	adminLoginGuard.resetAll()
	t.Cleanup(func() { cfg.AdminToken = oldToken; adminLoginGuard.resetAll() })

	session := newSessionToken()
	createSession(session, time.Minute)
	token := newSessionToken()
	createSession(token, time.Minute)

	next := func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }
	protected := requireAuth(next)

	req := httptest.NewRequest(http.MethodPost, "http://example.test/admin/api/proxies", strings.NewReader(`{}`))
	req.Host = "example.test"
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session})
	req.Header.Set("Origin", "https://evil.test")
	rec := httptest.NewRecorder()
	protected(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin cookie mutation status = %d, want 403", rec.Code)
	}

	req.Header.Set("Origin", "http://example.test")
	rec = httptest.NewRecorder()
	protected(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("same-origin cookie mutation status = %d, want 200", rec.Code)
	}

	// Bearer-auth requests (scripts, browser extension) bypass the cookie CSRF check.
	req2 := httptest.NewRequest(http.MethodPost, "http://example.test/admin/api/cookies/sync", strings.NewReader(`{}`))
	req2.Host = "example.test"
	req2.Header.Set("Authorization", "Bearer test-admin-token")
	req2.Header.Set("Origin", "chrome-extension://abcdefghijklmnop")
	rec = httptest.NewRecorder()
	protected(rec, req2)
	if rec.Code != http.StatusOK {
		t.Fatalf("bearer cross-origin request status = %d, want 200", rec.Code)
	}
}

func TestAdminLoginRejectsGet(t *testing.T) {
	old := cfg.AdminToken
	cfg.AdminToken = "test-admin-token"
	defer func() { cfg.AdminToken = old }()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/api/login", nil)
	handleAdminLogin(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET login status = %d, want 405", rec.Code)
	}
}

func TestAdminUISecurityHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/", nil)
	handleAdminUI(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	for header, want := range map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "no-referrer",
		"Cache-Control":          "no-store",
	} {
		if got := rec.Header().Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
}
