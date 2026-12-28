package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHandleAdminLogoutCSRFProtection(t *testing.T) {
	_ = getDB()
	tok := "logout-csrf-test-token"
	createSession(tok, sessionTTL)
	t.Cleanup(func() {
		_, _ = getDB().Exec(`DELETE FROM sessions WHERE token=?`, tok)
	})

	// GET must be rejected with 405
	reqGet := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8083/admin/api/logout", nil)
	reqGet.AddCookie(&http.Cookie{Name: sessionCookieName, Value: tok})
	recGet := httptest.NewRecorder()
	handleAdminLogout(recGet, reqGet)
	if recGet.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET logout status = %d, want 405", recGet.Code)
	}
	if !validSession(tok) {
		t.Fatalf("GET logout invalidated session")
	}

	// Cross-origin POST with session cookie must be rejected with 403
	reqCross := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8083/admin/api/logout", nil)
	reqCross.Header.Set("Origin", "https://evil.example")
	reqCross.AddCookie(&http.Cookie{Name: sessionCookieName, Value: tok})
	recCross := httptest.NewRecorder()
	handleAdminLogout(recCross, reqCross)
	if recCross.Code != http.StatusForbidden {
		t.Fatalf("cross-origin POST logout status = %d, want 403", recCross.Code)
	}
	if !validSession(tok) {
		t.Fatalf("cross-origin POST logout invalidated session")
	}

	// Same-origin POST succeeds and deletes session
	reqSame := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8083/admin/api/logout", nil)
	reqSame.Header.Set("Origin", "http://127.0.0.1:8083")
	reqSame.AddCookie(&http.Cookie{Name: sessionCookieName, Value: tok})
	recSame := httptest.NewRecorder()
	handleAdminLogout(recSame, reqSame)
	if recSame.Code != http.StatusOK {
		t.Fatalf("same-origin POST logout status = %d, want 200", recSame.Code)
	}
	if validSession(tok) {
		t.Fatalf("same-origin POST logout did not delete session")
	}
}
