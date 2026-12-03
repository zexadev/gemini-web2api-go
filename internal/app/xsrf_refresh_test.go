package app

import (
	"errors"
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
		return xsrfEntry{token: "new", fetched: time.Now()}, nil
	}
	put := func(age time.Duration) {
		xsrfMu.Lock()
		xsrfCache[key] = xsrfEntry{token: "old", fetched: time.Now().Add(-age)}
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
