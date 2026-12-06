package app

import (
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 满 15 分钟命中缓存：立刻返回旧 token，后台只刷新一次；刷新成功后换成新 token。
// 不到 15 分钟不刷新；刷新失败旧 token 照用、下一个请求可以再触发（#112）。
func TestGetXSRFRefreshAhead(t *testing.T) {
	old := fetchAppTokensFn
	t.Cleanup(func() { fetchAppTokensFn = old })
	const ck = "SAPISID=refresh-test; SID=x"
	key := xsrfKey(ck, 0)
	t.Cleanup(func() { xsrfMu.Lock(); delete(xsrfCache, key); xsrfMu.Unlock() })

	var calls atomic.Int32
	release := make(chan struct{})
	fail := atomic.Bool{}
	fetchAppTokensFn = func(string, int, string) (xsrfEntry, error) {
		calls.Add(1)
		<-release
		if fail.Load() {
			return xsrfEntry{}, errors.New("boom")
		}
		return xsrfEntry{signedIn: true, token: "new", fetched: time.Now()}, nil
	}
	put := func(age time.Duration) {
		xsrfMu.Lock()
		xsrfCache[key] = xsrfEntry{signedIn: true, token: "old", fetched: time.Now().Add(-age)}
		xsrfMu.Unlock()
	}
	cached := func() xsrfEntry {
		xsrfMu.Lock()
		defer xsrfMu.Unlock()
		return xsrfCache[key]
	}
	waitFor := func(cond func() bool) {
		for i := 0; i < 200 && !cond(); i++ {
			time.Sleep(5 * time.Millisecond)
		}
	}

	put(10 * time.Minute)
	if tok, _ := getXSRF(ck, 0, ""); tok != "old" || calls.Load() != 0 {
		t.Fatalf("不到 15 分钟不该刷新: tok=%q calls=%d", tok, calls.Load())
	}

	put(16 * time.Minute)
	for i := 0; i < 5; i++ {
		if tok, _ := getXSRF(ck, 0, ""); tok != "old" {
			t.Fatalf("刷新进行中应返回旧 token，得到 %q", tok)
		}
	}
	waitFor(func() bool { return calls.Load() == 1 })
	if n := calls.Load(); n != 1 {
		t.Fatalf("并发命中只该刷新一次，刷了 %d 次", n)
	}
	close(release)
	waitFor(func() bool { return cached().token == "new" })
	if e := cached(); e.token != "new" || e.refreshing {
		t.Fatalf("刷新成功后应换成新 token: %+v", e)
	}

	// 刷新失败：旧 token 照用，标记清掉，下一次命中可以再触发
	fail.Store(true)
	put(16 * time.Minute)
	getXSRF(ck, 0, "")
	waitFor(func() bool { return calls.Load() == 2 && !cached().refreshing })
	if e := cached(); e.token != "old" || e.refreshing {
		t.Fatalf("刷新失败应保留旧 token 并清标记: %+v", e)
	}
	getXSRF(ck, 0, "")
	waitFor(func() bool { return calls.Load() == 3 })
	if calls.Load() != 3 {
		t.Fatalf("失败后下一次命中应能再触发刷新，calls=%d", calls.Load())
	}
}

func TestPageRefreshSeparatesLoginFromLegacyToken(t *testing.T) {
	for _, signedIn := range []bool{false, true} {
		t.Run(fmt.Sprintf("signedIn=%v", signedIn), func(t *testing.T) {
			calls := 0
			proxy := withGenerationPage(t, true, func(r *http.Request) (*http.Response, error) {
				calls++
				return generationPage(200, "", fmt.Sprintf(`{"Lz8rbb":%v,"qKIAYe":"fresh-push"}`, signedIn))(r)
			})
			cookie := fmt.Sprintf("SAPISID=page-refresh-%v; OSID=test", signedIn)
			key := xsrfKey(cookie, 0)
			fetched := time.Now().Add(-16 * time.Minute)
			xsrfMu.Lock()
			xsrfCache[key] = xsrfEntry{signedIn: true, token: "old-token", fetched: fetched, refreshing: true}
			xsrfMu.Unlock()
			t.Cleanup(func() { invalidateXSRF(cookie) })
			refreshXSRF(key, cookie, 0, proxy, fetched)
			xsrfMu.Lock()
			cached, ok := xsrfCache[key]
			xsrfMu.Unlock()
			if !signedIn {
				if ok {
					t.Fatal("explicit sign-out must invalidate a previous successful login")
				}
				if _, err := getGenerationXSRF(cookie, 0, proxy, true); !errors.Is(err, errAccountSignedOut) {
					t.Fatalf("next generation must reject the signed-out page: %v", err)
				}
				return
			}
			if !ok || !cached.signedIn || cached.token != "" || cached.refreshing {
				t.Fatalf("refresh lost the separation of login and token: %+v", cached)
			}
			if token, err := getGenerationXSRF(cookie, 0, proxy, true); err != nil || token != "" {
				t.Fatalf("WebChannel rejected refreshed login: token=%q error=%v", token, err)
			}
			if _, err := getXSRF(cookie, 0, proxy); !errors.Is(err, errMissingXSRFToken) {
				t.Fatalf("legacy lookup accepted an empty refreshed token: %v", err)
			}
			if push, _, err := getUploadTokens(cookie, 0, proxy); err != nil || push != "fresh-push" || calls != 1 {
				t.Fatalf("refreshed upload parameters were not reused: push=%q calls=%d error=%v", push, calls, err)
			}
		})
	}
}

func TestPageRefreshDoesNotOverwriteInvalidationOrNewerPage(t *testing.T) {
	for _, newerPage := range []bool{false, true} {
		t.Run(fmt.Sprintf("newerPage=%v", newerPage), func(t *testing.T) {
			started, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var releaseOnce sync.Once
			unblock := func() { releaseOnce.Do(func() { close(release) }) }
			proxy := withGenerationPage(t, true, func(r *http.Request) (*http.Response, error) {
				close(started)
				<-release
				return generationPage(200, "", `{"Lz8rbb":true,"SNlM0e":"stale-refresh:1234567890"}`)(r)
			})
			cookie := fmt.Sprintf("SAPISID=refresh-invalidation-%v; OSID=test", newerPage)
			key := xsrfKey(cookie, 0)
			fetched := time.Now().Add(-16 * time.Minute)
			xsrfMu.Lock()
			xsrfCache[key] = xsrfEntry{signedIn: true, token: "old", fetched: fetched, refreshing: true}
			xsrfMu.Unlock()
			t.Cleanup(func() {
				unblock()
				select {
				case <-done:
				case <-time.After(time.Second):
					t.Error("background refresh did not stop")
				}
				invalidateXSRF(cookie)
			})
			go func() { refreshXSRF(key, cookie, 0, proxy, fetched); close(done) }()
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("background refresh did not start")
			}
			invalidateXSRF(cookie)
			if newerPage {
				xsrfMu.Lock()
				xsrfCache[key] = xsrfEntry{signedIn: true, token: "newer", fetched: time.Now()}
				xsrfMu.Unlock()
			}
			unblock()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("background refresh did not finish")
			}
			xsrfMu.Lock()
			cached, ok := xsrfCache[key]
			xsrfMu.Unlock()
			if ok != newerPage || (ok && cached.token != "newer") {
				t.Fatalf("old refresh overwrote cache invalidation or a newer page: exists=%v token=%q", ok, cached.token)
			}
		})
	}
}
