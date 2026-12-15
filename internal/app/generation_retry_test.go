package app

import (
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

func TestXSRFRetryUpdatesTokenForConversationDeletion(t *testing.T) {
	const cookie = "SAPISID=xsrf-retry-cleanup; OSID=test"
	const oldToken = "old-token:1234567890"
	const newToken = "new-token:1234567890"
	deletionTokens := make(chan string, 1)
	var generationTokens []string
	raw := strings.ReplaceAll(conversationTestRaw(t, "OK"), "c_test", "c_retry123")
	withGenerationPage(t, false, func(r *http.Request) (*http.Response, error) {
		switch {
		case r.URL.Path == "/app":
			return generationPage(200, "", `{"Lz8rbb":true,"SNlM0e":"`+newToken+`"}`)(r)
		case r.URL.Query().Get("rpcids") == "jSf9Qc":
			return generationPage(200, "", testFrame(t, `[1,[],false]`))(r)
		case r.URL.Query().Get("rpcids") == "GzXR5e":
			if err := r.ParseForm(); err != nil {
				return nil, err
			}
			deletionTokens <- r.PostForm.Get("at")
			return generationPage(200, "", "[]")(r)
		case strings.HasSuffix(r.URL.Path, "/StreamGenerate"):
			if err := r.ParseForm(); err != nil {
				return nil, err
			}
			generationTokens = append(generationTokens, r.PostForm.Get("at"))
			if len(generationTokens) == 1 {
				return generationPage(400, "", `{"xsrf":"expired"}`)(r)
			}
			return generationPage(200, "", raw)(r)
		default:
			return nil, fmt.Errorf("unexpected request: %s", r.URL)
		}
	})
	rtMu.Lock()
	rtVal.RetryAttempts, rtVal.AutoDeleteConversation = 1, true
	rtMu.Unlock()
	id, err := accountAdd("xsrf-retry-cleanup", cookie, "")
	if err != nil {
		t.Fatal(err)
	}
	bindAccountProxy(id, 99901201)
	t.Cleanup(func() { _ = accountDelete(id); invalidateXSRF(cookie) })
	xsrfMu.Lock()
	xsrfCache[xsrfKey(cookie, 0)] = xsrfEntry{token: oldToken, fetched: time.Now()}
	xsrfMu.Unlock()
	_, err = streamGenerateOnce("hi", "hi", ModelConfig{Mode: 1, PinAccountID: id}, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("generation did not recover from the XSRF rejection: %v", err)
	}
	if len(generationTokens) != 2 || generationTokens[0] != oldToken || generationTokens[1] != newToken {
		t.Fatalf("XSRF recovery sent incorrect generation tokens: %q", generationTokens)
	}
	select {
	case token := <-deletionTokens:
		if token != newToken {
			t.Fatalf("conversation deletion reused the expired token: got=%q want=%q", token, newToken)
		}
	case <-time.After(time.Second):
		t.Fatal("conversation deletion was not requested after successful generation")
	}
}
