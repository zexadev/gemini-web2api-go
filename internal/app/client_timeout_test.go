package app

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	fhttp "github.com/bogdanfinn/fhttp"
	tls_client "github.com/bogdanfinn/tls-client"
)

// 面板改 request_timeout_sec 要立刻作用到新请求：缓存的客户端不能沿用旧超时。
func TestClientCacheFollowsTimeout(t *testing.T) {
	rtMu.Lock()
	saved := rtVal
	rtVal.RequestTimeout = 20
	rtMu.Unlock()
	defer func() { rtMu.Lock(); rtVal = saved; rtMu.Unlock() }()

	const proxy = "http://127.0.0.1:1"
	if got := getStdlibClient(proxy).Timeout; got != 20*time.Second {
		t.Fatalf("timeout = %v, want 20s", got)
	}
	rtMu.Lock()
	rtVal.RequestTimeout = 180
	rtMu.Unlock()
	if got := getStdlibClient(proxy).Timeout; got != 180*time.Second {
		t.Fatalf("after change timeout = %v, want 180s", got)
	}
	if getTLSClient() == nil {
		t.Fatal("tls client nil")
	}
}

type stubTLSClient struct {
	tls_client.HttpClient
	doErr  error
	closed int
}

func (s *stubTLSClient) Do(req *fhttp.Request) (*fhttp.Response, error) {
	return nil, s.doErr
}

func (s *stubTLSClient) CloseIdleConnections() {
	s.closed++
}

func TestAutoResetTLSClientEvictsOnTimeoutNotCancel(t *testing.T) {
	const key = "test_reset_key|10"
	defer func() {
		clientCacheMu.Lock()
		delete(clientCache, key)
		clientCacheMu.Unlock()
	}()

	// Caller-initiated cancel must NOT evict the cached client.
	stubCancel := &stubTLSClient{doErr: context.Canceled}
	wrappedCancel := &autoResetTLSClient{HttpClient: stubCancel, key: key}
	clientCacheMu.Lock()
	clientCache[key] = wrappedCancel
	clientCacheMu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req, _ := fhttp.NewRequestWithContext(ctx, "GET", "https://gemini.google.com/app", nil)
	if _, err := wrappedCancel.Do(req); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	clientCacheMu.RLock()
	stillCached := clientCache[key] == wrappedCancel
	clientCacheMu.RUnlock()
	if !stillCached || stubCancel.closed != 0 {
		t.Fatalf("caller cancel should not evict client: stillCached=%v closed=%d", stillCached, stubCancel.closed)
	}

	// Transport timeout / EOF MUST evict and close idle connections.
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"deadline", context.DeadlineExceeded},
		{"eof", io.EOF},
		{"h2_lost", errors.New("http2: client connection lost")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := &stubTLSClient{doErr: tc.err}
			wrapped := &autoResetTLSClient{HttpClient: stub, key: key}
			clientCacheMu.Lock()
			clientCache[key] = wrapped
			clientCacheMu.Unlock()

			req, _ := fhttp.NewRequest("GET", "https://gemini.google.com/app", nil)
			if _, err := wrapped.Do(req); err == nil {
				t.Fatal("expected error")
			}
			clientCacheMu.RLock()
			_, exists := clientCache[key]
			clientCacheMu.RUnlock()
			if exists || stub.closed != 1 {
				t.Fatalf("expected eviction and CloseIdleConnections: exists=%v closed=%d", exists, stub.closed)
			}
		})
	}
}
