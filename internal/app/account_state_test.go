package app

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAppPageRedirectClassification(t *testing.T) {
	cookieWithOSID := "SID=a; SAPISID=b; OSID=c"
	cases := []struct {
		name           string
		status         int
		loc            string
		cookie         string
		wantKind       appPageBlockKind
		wantBlamesCk   bool
		wantBlamesExit bool
		wantMissingOS  bool
	}{
		{
			name:         "suspended account redirect",
			status:       302,
			loc:          "https://accounts.google.com/v3/signin/disabled/explanation?foo=1",
			cookie:       cookieWithOSID,
			wantKind:     appPageBlockSuspended,
			wantBlamesCk: true,
		},
		{
			name:         "support disabled account help",
			status:       302,
			loc:          "https://support.google.com/accounts/answer/40695",
			cookie:       cookieWithOSID,
			wantKind:     appPageBlockSuspended,
			wantBlamesCk: true,
		},
		{
			name:         "consent wall",
			status:       302,
			loc:          "https://consent.google.com/m?continue=https://gemini.google.com/app",
			cookie:       cookieWithOSID,
			wantKind:     appPageBlockConsent,
			wantBlamesCk: true,
		},
		{
			name:         "region unavailable",
			status:       302,
			loc:          "https://gemini.google.com/unavailable",
			cookie:       cookieWithOSID,
			wantKind:     appPageBlockUnavailable,
			wantBlamesCk: true,
		},
		{
			name:           "sorry exit block",
			status:         302,
			loc:            "https://www.google.com/sorry/index?continue=https://gemini.google.com/app",
			cookie:         cookieWithOSID,
			wantKind:       appPageBlockExit,
			wantBlamesExit: true,
		},
		{
			name:           "429 exit rate limit",
			status:         429,
			loc:            "",
			cookie:         cookieWithOSID,
			wantKind:       appPageBlockExit,
			wantBlamesExit: true,
		},
		{
			name:          "normal login missing OSID",
			status:        302,
			loc:           "https://accounts.google.com/ServiceLogin?osid=1",
			cookie:        "SID=a; SAPISID=b",
			wantKind:      appPageBlockLogin,
			wantBlamesCk:  true,
			wantMissingOS: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := appPageError(tc.status, tc.loc, tc.cookie)
			if e.BlockKind != tc.wantKind {
				t.Fatalf("BlockKind = %q, want %q", e.BlockKind, tc.wantKind)
			}
			if got := xsrfErrBlamesCookie(e); got != tc.wantBlamesCk {
				t.Fatalf("xsrfErrBlamesCookie = %v, want %v", got, tc.wantBlamesCk)
			}
			if got := xsrfErrBlamesExit(e); got != tc.wantBlamesExit {
				t.Fatalf("xsrfErrBlamesExit = %v, want %v", got, tc.wantBlamesExit)
			}
			if e.MissingOSID != tc.wantMissingOS {
				t.Fatalf("MissingOSID = %v, want %v", e.MissingOSID, tc.wantMissingOS)
			}
		})
	}
}

func TestAccountBlockQuarantineAnd1061Failover(t *testing.T) {
	id := addTestAccount(t, "state-suspended")
	t.Cleanup(func() { clearAccountBlocked(id); forgetSessionProof(id) })
	note1PSIDTSProof(id, []string{"__Secure-1PSIDTS"}, nil)

	suspErr := appPageError(302, "https://accounts.google.com/v3/signin/disabled/explanation", "SID=a; SAPISID=b; OSID=c")
	markXSRFFailure(id, suspErr)
	entry, blocked := accountBlockInfo(id)
	if !blocked || entry.Reason != string(appPageBlockSuspended) {
		t.Fatalf("expected immediate quarantine with reason=%s, got blocked=%v entry=%+v", appPageBlockSuspended, blocked, entry)
	}
	if expl := explainCookieFailure(suspErr); !strings.Contains(expl, "封禁或停用") {
		t.Fatalf("unexpected explainCookieFailure for suspended: %q", expl)
	}
	if expl := explainCookieFailure(appPageError(302, "https://consent.google.com/m", "SID=a; OSID=c")); !strings.Contains(expl, "隐私/条款") {
		t.Fatalf("unexpected explainCookieFailure for consent: %q", expl)
	}
	if expl := explainCookieFailure(appPageError(302, "https://gemini.google.com/unavailable", "SID=a; OSID=c")); !strings.Contains(expl, "不可用 Gemini") {
		t.Fatalf("unexpected explainCookieFailure for unavailable: %q", expl)
	}

	// 1061 retryOnAnotherAccount triggers failover when unpinned and nothing emitted.
	bad := addTestAccount(t, "state-1061")
	good := addTestAccount(t, "state-good")
	t.Cleanup(func() { clearAccountBlocked(bad); clearAccountBlocked(good) })
	_, mc, err := resolveModel("gemini-4-hydrogen")
	if err != nil {
		t.Fatal(err)
	}
	exclude := map[int64]bool{}
	if !retryOnAnotherAccount(&StreamResult{AccountID: bad}, errAccountNoGemini, mc, exclude) {
		t.Fatal("expected retryOnAnotherAccount=true for 1061 on unpinned account")
	}
	if !exclude[bad] {
		t.Fatal("expected bad account to be added to exclude set")
	}
	if retryOnAnotherAccount(&StreamResult{AccountID: bad, Emitted: "partial"}, errAccountNoGemini, mc, map[int64]bool{}) {
		t.Fatal("must not fail over after emitting output")
	}
	mcPinned := mc
	mcPinned.PinAccountID = bad
	if retryOnAnotherAccount(&StreamResult{AccountID: bad}, errAccountNoGemini, mcPinned, map[int64]bool{}) {
		t.Fatal("must not fail over when account is pinned")
	}

	// Quarantine skips blocked account in pool selection and picks healthy account.
	markAccountBlocked(bad, string(appPageBlockUnavailable), errAccountNoGemini.Error(), 10*time.Minute)
	picked, _, err := pickAccountForModel(mc, nil)
	if err != nil || picked == nil || picked.ID == bad || picked.ID == id {
		t.Fatalf("expected healthy account #%d, got %v, %v", good, picked, err)
	}

	// When all enabled accounts are quarantined, fail closed instead of falling back to anon.
	markAccountBlocked(good, string(appPageBlockSuspended), "suspended", 10*time.Minute)
	oldStrict := rtCfg().StrictModel
	rtMu.Lock()
	rtVal.StrictModel = false
	rtMu.Unlock()
	t.Cleanup(func() {
		rtMu.Lock()
		rtVal.StrictModel = oldStrict
		rtMu.Unlock()
	})
	if a, _, err := pickAccountForModel(mc, nil); a != nil || !errors.Is(err, errAccountNoGemini) {
		t.Fatalf("expected errAccountNoGemini when all accounts blocked, got a=%+v err=%v", a, err)
	}

	// Re-enabling or succeeding clears quarantine.
	if err := accountSetStatus(good, "enabled"); err != nil {
		t.Fatal(err)
	}
	if _, blocked := accountBlockInfo(good); blocked {
		t.Fatal("accountSetStatus(enabled) should clear quarantine")
	}
	markAccountResult(bad, true, "")
	if _, blocked := accountBlockInfo(bad); blocked {
		t.Fatal("markAccountResult(ok=true) should clear quarantine")
	}
}

func TestAdminAccountStateViewAndLoopbackGuard(t *testing.T) {
	acctID := addTestAccount(t, "state-admin-view")
	t.Cleanup(func() { clearAccountBlocked(acctID) })
	acct := accountByID(acctID)
	if acct == nil {
		t.Fatal("accountByID failed")
	}
	markAccountBlocked(acctID, string(appPageBlockConsent), "consent wall", 10*time.Minute)
	viewBlocked := cookieAcctView(*acct)
	if viewBlocked["state"] != "blocked" || viewBlocked["block_reason"] != string(appPageBlockConsent) || viewBlocked["block_until"].(int64) == 0 {
		t.Fatalf("unexpected blocked view: %+v", viewBlocked)
	}
	clearAccountBlocked(acctID)

	downgradeMu.Lock()
	downgradeUntil[downgradeKey{acctID, "4 Carbon"}] = time.Now().Add(15 * time.Minute)
	downgradeMu.Unlock()
	t.Cleanup(func() {
		downgradeMu.Lock()
		delete(downgradeUntil, downgradeKey{acctID, "4 Carbon"})
		downgradeMu.Unlock()
	})
	viewCool := cookieAcctView(*acct)
	if viewCool["state"] != "quota_cooling" {
		t.Fatalf("expected state=quota_cooling, got %+v", viewCool)
	}

	// Unauthenticated admin mode must reject forwarded and non-loopback requests.
	old := cfg.AdminToken
	cfg.AdminToken = ""
	t.Cleanup(func() { cfg.AdminToken = old })
	local := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8084/admin/api/stats", nil)
	local.RemoteAddr = "127.0.0.1:54321"
	if !authOK(local) {
		t.Fatal("expected direct loopback request to be allowed when admin_token is empty")
	}
	for _, hdr := range []string{"X-Forwarded-For", "X-Real-IP", "Forwarded", "CF-Connecting-IP", "X-Forwarded-Host"} {
		proxied := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8084/admin/api/stats", nil)
		proxied.RemoteAddr = "127.0.0.1:54321"
		proxied.Header.Set(hdr, "198.51.100.7")
		if authOK(proxied) {
			t.Fatalf("expected %s header to block unauthenticated loopback bypass", hdr)
		}
	}
	remote := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8084/admin/api/stats", nil)
	remote.RemoteAddr = "198.51.100.7:54321"
	if authOK(remote) {
		t.Fatal("expected non-loopback RemoteAddr to be rejected when admin_token is empty")
	}
}
