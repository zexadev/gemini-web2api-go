package app

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type generationPageTransport func(*http.Request) (*http.Response, error)

func (f generationPageTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

// Exercise the real /app fetch and token parser without reaching Google.
func withGenerationPage(t *testing.T, webChannel bool, transport generationPageTransport) string {
	t.Helper()
	const proxyURL = "http://generation-xsrf.invalid"
	withTestProxySlot(t, Proxy{ID: 99901201, Name: "test", URL: proxyURL, Enabled: true},
		func(c *RuntimeConfig) {
			c.RequestTimeout = 5
			c.WebChannel = webChannel
		})
	key := fmt.Sprintf("%s|5", proxyURL)
	old, loaded := stdlibClientCache.Load(key)
	stdlibClientCache.Store(key, &http.Client{Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }})
	t.Cleanup(func() {
		if loaded {
			stdlibClientCache.Store(key, old)
		} else {
			stdlibClientCache.Delete(key)
		}
	})
	return proxyURL
}

func generationPage(status int, location, body string) generationPageTransport {
	return func(r *http.Request) (*http.Response, error) {
		h := make(http.Header)
		if location != "" {
			h.Set("Location", location)
		}
		return &http.Response{StatusCode: status, Header: h,
			Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	}
}

func TestCookieCheckUnknownLoginDoesNotChangeHealth(t *testing.T) {
	withGenerationPage(t, true, generationPage(200, "", `<html>processSession page without legacy token</html>`))
	id, err := accountAdd("webchannel", "SAPISID=generation-check; OSID=test", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = accountDelete(id) })
	// An unrecognized page must neither add failures nor clear previous failures.
	markAccountResult(id, false, "previous failure")
	for i := 0; i < maxCookieAuthFailures+1; i++ {
		got := checkAccountCookie(*accountByID(id))
		if got.OK {
			t.Fatal("an unrecognized page does not establish login validity")
		}
		if !strings.Contains(got.Detail, "Lz8rbb") {
			t.Fatalf("check must explain the missing login flag: %q", got.Detail)
		}
	}
	a := accountByID(id)
	if a.Status != "enabled" || a.FailCount != 1 || a.LastOkAt != 0 || a.LastError != "previous failure" {
		t.Fatalf("inconclusive WebChannel checks changed account health: status=%s failures=%d last_ok=%d error=%q",
			a.Status, a.FailCount, a.LastOkAt, a.LastError)
	}
}

func TestCookieCheckRejectsEmptyCookie(t *testing.T) {
	calls := 0
	withGenerationPage(t, true, func(r *http.Request) (*http.Response, error) {
		calls++
		return generationPage(200, "", "")(r)
	})
	got := checkAccountCookie(CookieAccount{})
	if got.OK || calls != 0 {
		t.Fatalf("empty cookie must fail locally, not report a valid login: ok=%v requests=%d", got.OK, calls)
	}
}

func TestGenerationXSRFProtocolAndFetchErrors(t *testing.T) {
	const validCookie = "SAPISID=generation-token-test; OSID=test"
	const token = "legacy-token:1234567890"
	cases := []struct {
		name, cookie, body, location string
		webChannel                   bool
		status                       int
		networkError                 error
		wantToken                    string
		wantError, noRequest         bool
		wantCookieFailure            bool
		wantErr                      error
	}{
		{name: "legacy requires token", cookie: validCookie, status: 200, body: `{"Lz8rbb":true}`, wantError: true, wantErr: errMissingXSRFToken},
		{name: "WebChannel allows missing token when signed in", cookie: validCookie, webChannel: true, status: 200, body: `{"Lz8rbb":true}`},
		{name: "legacy retains token", cookie: validCookie, status: 200, body: `{"Lz8rbb":true,"SNlM0e":"` + token + `"}`, wantToken: token},
		{name: "WebChannel retains available token", cookie: validCookie, webChannel: true, status: 200, body: `{"Lz8rbb":true,"SNlM0e":"` + token + `"}`, wantToken: token},
		{name: "legacy rejects signed out page", cookie: validCookie, status: 200, body: `{"Lz8rbb":false}`, wantError: true, wantCookieFailure: true, wantErr: errAccountSignedOut},
		{name: "WebChannel rejects signed out page", cookie: validCookie, webChannel: true, status: 200, body: `{"Lz8rbb":false}`, wantError: true, wantCookieFailure: true, wantErr: errAccountSignedOut},
		{name: "token does not override sign out", cookie: validCookie, webChannel: true, status: 200, body: `{"Lz8rbb":false,"SNlM0e":"` + token + `"}`, wantError: true, wantCookieFailure: true, wantErr: errAccountSignedOut},
		{name: "missing login flag", cookie: validCookie, webChannel: true, status: 200, wantError: true},
		{name: "token does not establish login", cookie: validCookie, webChannel: true, status: 200, body: `{"SNlM0e":"` + token + `"}`, wantError: true},
		{name: "string login flag", cookie: validCookie, webChannel: true, status: 200, body: `{"Lz8rbb":"true"}`, wantError: true},
		{name: "invalid boolean suffix", cookie: validCookie, webChannel: true, status: 200, body: `{"Lz8rbb":falsehood}`, wantError: true},
		{name: "formatted bootstrap", cookie: validCookie, webChannel: true, status: 200, body: "<script>window.WIZ_global_data = {\"Lz8rbb\" : true\n};</script>"},
		{name: "WebChannel rejects 401", cookie: validCookie, webChannel: true, status: 401, wantError: true, wantCookieFailure: true},
		{name: "WebChannel rejects 403", cookie: validCookie, webChannel: true, status: 403, wantError: true, wantCookieFailure: true},
		{name: "WebChannel rejects login redirect", cookie: validCookie, webChannel: true, status: 302, location: "https://accounts.google.com/ServiceLogin", wantError: true, wantCookieFailure: true},
		{name: "WebChannel preserves rate limit", cookie: validCookie, webChannel: true, status: 429, wantError: true},
		{name: "WebChannel preserves server failure", cookie: validCookie, webChannel: true, status: 500, wantError: true},
		{name: "WebChannel preserves network failure", cookie: validCookie, webChannel: true, networkError: io.EOF, wantError: true},
		{name: "WebChannel requires SAPISID", cookie: "SID=only", webChannel: true, wantError: true, noRequest: true, wantCookieFailure: true},
		{name: "WebChannel rejects empty account", webChannel: true, wantError: true, noRequest: true, wantCookieFailure: true},
		{name: "legacy rejects empty account", wantError: true, noRequest: true, wantCookieFailure: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			proxy := withGenerationPage(t, tc.webChannel, func(r *http.Request) (*http.Response, error) {
				calls++
				if r.URL.Host != "gemini.google.com" || r.URL.Path != "/u/2/app" || r.Header.Get("Cookie") != tc.cookie {
					t.Errorf("incorrect account/credential routing: host=%s path=%s", r.URL.Host, r.URL.Path)
				}
				if tc.networkError != nil {
					return nil, tc.networkError
				}
				return generationPage(tc.status, tc.location, tc.body)(r)
			})
			invalidateXSRF(tc.cookie)
			t.Cleanup(func() { invalidateXSRF(tc.cookie) })
			got, err := getGenerationXSRF(tc.cookie, 2, proxy, tc.webChannel)
			if got != tc.wantToken || (err != nil) != tc.wantError {
				t.Fatalf("token=%q error=%v; want token=%q error=%v", got, err, tc.wantToken, tc.wantError)
			}
			if tc.networkError != nil && !errors.Is(err, tc.networkError) {
				t.Fatalf("network error was lost: %v", err)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("error=%v; want %v", err, tc.wantErr)
			}
			if got := xsrfErrBlamesCookie(err); got != tc.wantCookieFailure {
				t.Fatalf("cookie failure=%v; want %v (error=%v)", got, tc.wantCookieFailure, err)
			}
			if tc.noRequest && calls != 0 || !tc.noRequest && calls != 1 {
				t.Fatalf("unexpected page fetch count: %d", calls)
			}
		})
	}
}

func TestCookieCheckSignedOutDisablesAccount(t *testing.T) {
	for _, webChannel := range []bool{false, true} {
		for _, token := range []string{"", ",\"SNlM0e\":\"stale-token:1234567890\""} {
			t.Run(fmt.Sprintf("webChannel=%v/token=%v", webChannel, token != ""), func(t *testing.T) {
				withGenerationPage(t, webChannel, generationPage(200, "", `{"Lz8rbb":false`+token+`}`))
				cookie := fmt.Sprintf("SAPISID=signed-out-%v-%v; OSID=test", webChannel, token != "")
				id, err := accountAdd("signed-out", cookie, "")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = accountDelete(id) })
				// Manual checks must invalidate a previous successful cached page.
				xsrfMu.Lock()
				xsrfCache[xsrfKey(cookie, 0)] = xsrfEntry{signedIn: true, token: "cached-token", fetched: time.Now()}
				xsrfMu.Unlock()
				for i := 0; i < maxCookieAuthFailures; i++ {
					got := checkAccountCookie(*accountByID(id))
					if got.OK || !strings.Contains(got.Detail, "cookie 已失效") {
						t.Fatalf("signed-out page was not reported as an auth failure: %+v", got)
					}
				}
				if a := accountByID(id); a.Status != "disabled" || a.FailCount != maxCookieAuthFailures {
					t.Fatalf("auth failures were not recorded: status=%s failures=%d", a.Status, a.FailCount)
				}
			})
		}
	}
}

func TestCookieCheckSignedInWithoutLegacyToken(t *testing.T) {
	for _, webChannel := range []bool{false, true} {
		t.Run(fmt.Sprint(webChannel), func(t *testing.T) {
			withGenerationPage(t, webChannel, generationPage(200, "", `{"Lz8rbb":true}`))
			id, err := accountAdd("signed-in", fmt.Sprintf("SAPISID=signed-in-%v; OSID=test", webChannel), "")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = accountDelete(id) })
			markAccountResult(id, false, "previous failure")
			got := checkAccountCookie(*accountByID(id))
			if !got.OK || !strings.Contains(got.Detail, "依赖 at 的功能不可用") {
				t.Fatalf("login and legacy capability must be reported separately: %+v", got)
			}
			if a := accountByID(id); a.FailCount != 0 || a.LastOkAt == 0 || a.LastError != "" {
				t.Fatalf("confirmed page login did not update health: %+v", a)
			}
		})
	}
}

func TestSignedInPageCacheWithoutLegacyToken(t *testing.T) {
	calls := 0
	proxy := withGenerationPage(t, true, func(r *http.Request) (*http.Response, error) {
		calls++
		return generationPage(200, "", `{"Lz8rbb":true,"qKIAYe":"test-push-id","Ylro7b":"test-pctx"}`)(r)
	})
	const cookie = "SAPISID=cache-no-legacy; OSID=test"
	invalidateXSRF(cookie)
	t.Cleanup(func() { invalidateXSRF(cookie) })
	for i := 0; i < 2; i++ {
		if token, err := getGenerationXSRF(cookie, 2, proxy, true); err != nil || token != "" {
			t.Fatalf("WebChannel rejected a signed-in cached page: token=%q error=%v", token, err)
		}
	}
	if _, err := getXSRF(cookie, 2, proxy); !errors.Is(err, errMissingXSRFToken) {
		t.Fatalf("legacy token lookup must reject an empty cached token: %v", err)
	}
	if _, err := getGenerationXSRF(cookie, 2, proxy, false); !errors.Is(err, errMissingXSRFToken) {
		t.Fatalf("legacy generation must reject an empty cached token: %v", err)
	}
	pushID, pctx, err := getUploadTokens(cookie, 2, proxy)
	if err != nil || pushID != "test-push-id" || pctx != "test-pctx" {
		t.Fatalf("upload parameters lost: pushID=%q pctx=%q error=%v", pushID, pctx, err)
	}
	if calls != 1 {
		t.Fatalf("page cache was not shared: requests=%d", calls)
	}
	// A new page that explicitly signs out must replace the old conclusion.
	invalidateXSRF(cookie)
	withGenerationPage(t, true, generationPage(200, "", `{"Lz8rbb":false}`))
	if _, err := getGenerationXSRF(cookie, 2, proxy, true); !errors.Is(err, errAccountSignedOut) {
		t.Fatalf("sign-out was hidden by a stale cached page: %v", err)
	}
}

func TestCookieCheckWebChannelStillRecordsHTTPAuthFailures(t *testing.T) {
	for _, status := range []int{401, 403, 429, 500} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			withGenerationPage(t, true, generationPage(status, "", ""))
			id, err := accountAdd("http-check", fmt.Sprintf("SAPISID=generation-http-%d; OSID=test", status), "")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = accountDelete(id) })
			for i := 0; i < maxCookieAuthFailures; i++ {
				if got := checkAccountCookie(*accountByID(id)); got.OK {
					t.Fatal("failed HTTP check unexpectedly passed")
				}
			}
			a := accountByID(id)
			wantFailures, wantStatus := int64(0), "enabled"
			if status == 401 || status == 403 {
				wantFailures, wantStatus = maxCookieAuthFailures, "disabled"
			}
			if a.FailCount != wantFailures || a.Status != wantStatus {
				t.Fatalf("HTTP %d: status=%s failures=%d; want status=%s failures=%d", status, a.Status, a.FailCount, wantStatus, wantFailures)
			}
		})
	}
}
