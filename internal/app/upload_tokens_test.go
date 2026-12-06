package app

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

type uploadPageTransport func(*http.Request) (*http.Response, error)

func (f uploadPageTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func withUploadTransport(t *testing.T, transport uploadPageTransport) string {
	t.Helper()
	const proxy = "http://upload-test.invalid"
	withTestProxySlot(t, Proxy{ID: 99901202, URL: proxy, Enabled: true}, func(c *RuntimeConfig) { c.RequestTimeout = 5 })
	key := fmt.Sprintf("%s|5", proxy)
	old, loaded := stdlibClientCache.Load(key)
	stdlibClientCache.Store(key, &http.Client{Transport: transport})
	t.Cleanup(func() {
		if loaded {
			stdlibClientCache.Store(key, old)
		} else {
			stdlibClientCache.Delete(key)
		}
	})
	return proxy
}

func TestUploadWithoutLegacyXSRF(t *testing.T) {
	const cookie = "SAPISID=upload-only-test"
	for _, pctx := range []string{"", "pctx-value"} {
		t.Run(pctx, func(t *testing.T) {
			invalidateXSRF(cookie)
			t.Cleanup(func() { invalidateXSRF(cookie) })
			proxy := withUploadTransport(t, func(r *http.Request) (*http.Response, error) {
				if r.URL.Path != "/u/2/app" || r.Header.Get("Cookie") != cookie {
					t.Error("wrong account routing")
				}
				page := fmt.Sprintf(`{"Lz8rbb":true,"qKIAYe":"push-value","Ylro7b":"%s"}`, pctx)
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(page)), Request: r}, nil
			})
			push, gotPctx, err := getUploadTokens(cookie, 2, proxy)
			if err != nil || push != "push-value" || gotPctx != pctx {
				t.Fatalf("upload parameters lost: push=%q pctx=%q err=%v", push, gotPctx, err)
			}
			if token, err := getXSRF(cookie, 2, proxy); err == nil {
				t.Fatalf("upload-only page made legacy validation succeed: token=%q", token)
			}
		})
	}
}

func TestUploadRefreshesIncompleteLegacyCache(t *testing.T) {
	const cookie = "SAPISID=upload-cache-test"
	invalidateXSRF(cookie)
	t.Cleanup(func() { invalidateXSRF(cookie) })
	calls := 0
	proxy := withUploadTransport(t, func(r *http.Request) (*http.Response, error) {
		calls++
		page := `{"Lz8rbb":true,"SNlM0e":"legacy-token:1234567890"}`
		if calls > 1 {
			page = `{"Lz8rbb":true,"SNlM0e":"legacy-token:1234567890","qKIAYe":"push-value"}`
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(page)), Request: r}, nil
	})
	if _, err := getXSRF(cookie, 0, proxy); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if push, _, err := getUploadTokens(cookie, 0, proxy); err != nil || push != "push-value" {
			t.Fatalf("upload cache not refreshed/reused: %q %v", push, err)
		}
	}
	if token, err := getXSRF(cookie, 0, proxy); err != nil || token != "legacy-token:1234567890" || calls != 2 {
		t.Fatalf("legacy cache changed: token=%q calls=%d err=%v", token, calls, err)
	}
}

func TestUploadParameterErrors(t *testing.T) {
	const cookie = "SAPISID=upload-error-test"
	for _, status := range []int{200, 401, 302, 429, 0} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			invalidateXSRF(cookie)
			t.Cleanup(func() { invalidateXSRF(cookie) })
			proxy := withUploadTransport(t, func(r *http.Request) (*http.Response, error) {
				if status == 0 {
					return nil, io.EOF
				}
				return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"Lz8rbb":true}`)), Request: r}, nil
			})
			if _, _, err := getUploadTokens(cookie, 0, proxy); err == nil || (status == 0 && !errors.Is(err, io.EOF)) {
				t.Fatalf("missing Push-ID/fetch error swallowed: %v", err)
			}
		})
	}
}

func TestUploadRefetchClearsConfirmedSignOut(t *testing.T) {
	calls := 0
	proxy := withUploadTransport(t, func(r *http.Request) (*http.Response, error) {
		calls++
		return generationPage(200, "", `{"Lz8rbb":false}`)(r)
	})
	const cookie = "SAPISID=upload-refetch-signout; OSID=test"
	xsrfMu.Lock()
	xsrfCache[xsrfKey(cookie, 0)] = xsrfEntry{signedIn: true, token: "cached-token", fetched: time.Now()}
	xsrfMu.Unlock()
	t.Cleanup(func() { invalidateXSRF(cookie) })
	if _, _, err := getUploadTokens(cookie, 0, proxy); !errors.Is(err, errAccountSignedOut) {
		t.Fatalf("upload must report the page's explicit sign-out: %v", err)
	}
	xsrfMu.Lock()
	_, cached := xsrfCache[xsrfKey(cookie, 0)]
	xsrfMu.Unlock()
	if cached {
		t.Error("upload refetch retained a cached signed-in conclusion after explicit sign-out")
	}
	if _, err := getGenerationXSRF(cookie, 0, proxy, true); !errors.Is(err, errAccountSignedOut) || calls != 2 {
		t.Fatalf("next generation must recheck the page and reject sign-out: calls=%d error=%v", calls, err)
	}
}

func TestUploadRefetchPreservesCacheOnInconclusiveFailure(t *testing.T) {
	for _, parseError := range []bool{false, true} {
		t.Run(fmt.Sprintf("parseError=%v", parseError), func(t *testing.T) {
			calls := 0
			proxy := withUploadTransport(t, func(r *http.Request) (*http.Response, error) {
				calls++
				if !parseError {
					return nil, io.EOF
				}
				return generationPage(200, "", `{}`)(r)
			})
			cookie := fmt.Sprintf("SAPISID=upload-refetch-unknown-%v; OSID=test", parseError)
			xsrfMu.Lock()
			xsrfCache[xsrfKey(cookie, 0)] = xsrfEntry{signedIn: true, token: "cached-token", fetched: time.Now()}
			xsrfMu.Unlock()
			t.Cleanup(func() { invalidateXSRF(cookie) })
			if _, _, err := getUploadTokens(cookie, 0, proxy); err == nil || xsrfErrBlamesCookie(err) {
				t.Fatalf("inconclusive upload check must fail without blaming the cookie: %v", err)
			}
			if token, err := getGenerationXSRF(cookie, 0, proxy, true); err != nil || token != "cached-token" || calls != 1 {
				t.Fatalf("inconclusive failure changed the unexpired cache: token=%q calls=%d error=%v", token, calls, err)
			}
		})
	}
}

func TestUploadRefetchDiscardsOutdatedResults(t *testing.T) {
	for _, newerPage := range []bool{false, true} {
		for _, signedOutResponse := range []bool{false, true} {
			t.Run(fmt.Sprintf("newerPage=%v/signedOut=%v", newerPage, signedOutResponse), func(t *testing.T) {
				started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
				var releaseOnce sync.Once
				unblock := func() { releaseOnce.Do(func() { close(release) }) }
				proxy := withUploadTransport(t, func(r *http.Request) (*http.Response, error) {
					close(started)
					<-release
					if signedOutResponse {
						return generationPage(200, "", `{"Lz8rbb":false}`)(r)
					}
					return generationPage(200, "", `{"Lz8rbb":true,"SNlM0e":"old-response:1234567890","qKIAYe":"old-push"}`)(r)
				})
				cookie := fmt.Sprintf("SAPISID=upload-refetch-order-%v-%v; OSID=test", newerPage, signedOutResponse)
				key := xsrfKey(cookie, 0)
				xsrfMu.Lock()
				xsrfCache[key] = xsrfEntry{signedIn: true, token: "cached-token", fetched: time.Now().Add(-time.Minute)}
				xsrfMu.Unlock()
				t.Cleanup(func() {
					unblock()
					select {
					case <-done:
					case <-time.After(time.Second):
						t.Error("upload refetch did not stop")
					}
					invalidateXSRF(cookie)
				})
				var push string
				var err error
				go func() { push, _, err = getUploadTokens(cookie, 0, proxy); close(done) }()
				select {
				case <-started:
				case <-time.After(time.Second):
					t.Fatal("upload refetch did not start")
				}
				invalidateXSRF(cookie)
				if newerPage {
					xsrfMu.Lock()
					xsrfCache[key] = xsrfEntry{signedIn: true, token: "new-token", pushID: "new-push", fetched: time.Now()}
					xsrfMu.Unlock()
				}
				unblock()
				select {
				case <-done:
				case <-time.After(time.Second):
					t.Fatal("upload refetch did not finish")
				}
				xsrfMu.Lock()
				cached, exists := xsrfCache[key]
				xsrfMu.Unlock()
				if newerPage {
					if err != nil || push != "new-push" || !exists || cached.token != "new-token" {
						t.Fatalf("outdated response replaced or rejected the newer page: push=%q cached=%+v error=%v", push, cached, err)
					}
				} else {
					if exists || err == nil || xsrfErrBlamesCookie(err) {
						t.Fatalf("invalidated page was reused or wrongly blamed: cached=%v push=%q error=%v", exists, push, err)
					}
				}
			})
		}
	}
}
