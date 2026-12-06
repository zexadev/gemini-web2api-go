package app

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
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
