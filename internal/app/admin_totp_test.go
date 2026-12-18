package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTOTPGenerationAndVerification(t *testing.T) {
	secret := generateTOTPSecret()
	now := time.Now()
	code, err := totpCode(secret, now)
	if err != nil || len(code) != 6 {
		t.Fatalf("code=%q err=%v", code, err)
	}
	if !verifyTOTP(secret, code, now) {
		t.Fatal("valid TOTP rejected")
	}
	if verifyTOTP(secret, "000000", now) && code != "000000" {
		t.Fatal("invalid TOTP accepted")
	}
	if verifyTOTP(secret, code, now.Add(5*time.Minute)) {
		t.Fatal("expired TOTP accepted")
	}
}

func TestAdminLoginRequiresTOTPWhenEnabled(t *testing.T) {
	oldToken, oldTOTP := cfg.AdminToken, cfg.AdminTOTPSecret
	cfg.AdminToken, cfg.AdminTOTPSecret = "secret-token", generateTOTPSecret()
	adminLoginGuard.resetAll()
	t.Cleanup(func() { cfg.AdminToken, cfg.AdminTOTPSecret = oldToken, oldTOTP; adminLoginGuard.resetAll() })

	login := func(totp string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"token": "secret-token", "totp": totp})
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/admin/api/login", strings.NewReader(string(body)))
		req.RemoteAddr = "203.0.113.55:9999"
		handleAdminLogin(rec, req)
		return rec
	}
	if rec := login(""); rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "TOTP") {
		t.Fatalf("missing TOTP: status=%d body=%s", rec.Code, rec.Body.String())
	}
	code, _ := totpCode(cfg.AdminTOTPSecret, time.Now())
	if rec := login(code); rec.Code != http.StatusOK {
		t.Fatalf("valid TOTP: status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAdminSessionsAndAudit(t *testing.T) {
	t1, t2 := newSessionToken(), newSessionToken()
	createSession(t1, time.Minute)
	createSession(t2, time.Minute)
	t.Cleanup(func() {
		_, _ = getDB().Exec(`DELETE FROM sessions WHERE token IN (?,?)`, t1, t2)
		_, _ = getDB().Exec(`DELETE FROM admin_audit WHERE action='test_audit'`)
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/api/sessions", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: t1})
	handleAdminSessions(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), adminSessionID(t1)) || !strings.Contains(rec.Body.String(), `"current":true`) {
		t.Fatalf("sessions status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/admin/api/sessions?id="+adminSessionID(t2), nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: t1})
	handleAdminSessions(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"revoked":1`) {
		t.Fatalf("revoke status=%d body=%s", rec.Code, rec.Body.String())
	}
	if validSession(t2) {
		t.Fatal("revoked session still valid")
	}
	auditAdmin("test_audit", "127.0.0.1", "detail")
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/admin/api/audit?limit=10", nil)
	req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: t1})
	handleAdminAudit(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "test_audit") {
		t.Fatalf("audit status=%d body=%s", rec.Code, rec.Body.String())
	}
}
