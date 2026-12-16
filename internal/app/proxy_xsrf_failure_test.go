package app

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// withDeadProxies 装 n 个出口，地址是 127.0.0.1 的 1、2、3… 号端口（真发请求立刻连不上），返回它们的 id。
func withDeadProxies(t *testing.T, strict bool, n int) []int64 {
	t.Helper()
	ids := make([]int64, n)
	list := make([]Proxy, n)
	for i := range ids {
		ids[i] = int64(99913200 + i + 1)
		list[i] = Proxy{ID: ids[i], Name: fmt.Sprintf("P%d", i+1), URL: fmt.Sprintf("http://127.0.0.1:%d", i+1), Enabled: true}
	}
	proxyMu.Lock()
	old := proxyCache
	proxyCache = list
	proxyMu.Unlock()
	rtMu.Lock()
	oldCfg := rtVal
	rtVal = RuntimeConfig{PerIPConcurrent: 5, PerIPRPM: 30, PerIPRPH: 80, ProxyCooldownMin: 120,
		StrictProxyBinding: strict, RequestTimeout: 5, RetryAttempts: 1}
	rtMu.Unlock()
	t.Cleanup(func() {
		proxyMu.Lock()
		proxyCache = old
		proxyMu.Unlock()
		rtMu.Lock()
		rtVal = oldCfg
		rtMu.Unlock()
		slotsMu.Lock()
		for _, id := range ids {
			delete(slots, id)
		}
		slotsMu.Unlock()
	})
	return ids
}

func proxyFailCount(id int64) int {
	for _, p := range listProxies() {
		if p.ID == id {
			return p.FailCount
		}
	}
	return -1
}

func TestXSRFErrBlamesExit(t *testing.T) {
	eof := errors.New(`Get "https://gemini.google.com/app": EOF`)
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"网络层 EOF", eof, true},
		{"等别人那次抓取", &sharedXSRFError{err: eof}, false},
		{"缺 SNlM0e", errMissingXSRFToken, false},
		{"抓取中途中断", errXSRFFlightAborted, false},
		{"跳登录页", newAppPageStatusError(302, "https://accounts.google.com/ServiceLogin?osid=1"), false},
		{"跳 /sorry", newAppPageStatusError(302, "https://www.google.com/sorry/index?continue=x"), true},
		{"429", newAppPageStatusError(429, ""), true},
		{"403", newAppPageStatusError(403, ""), false},
		{"500", newAppPageStatusError(500, ""), false},
		{"多轮包一层的 EOF", &convAccountUnusableError{AccountID: 1, Err: eof}, true},
		{"多轮包一层的缺 SNlM0e", &convAccountUnusableError{AccountID: 1, Err: errMissingXSRFToken}, false},
	}
	for _, c := range cases {
		if got := xsrfErrBlamesExit(c.err); got != c.want {
			t.Errorf("%s：得到 %v，应为 %v", c.name, got, c.want)
		}
	}
}

// #132：出口在抓 /app 时就断了，这次失败要记到出口上，连续几次才能熔断；cookie 的错不记。
func TestXSRFNetworkFailureCountsAgainstExit(t *testing.T) {
	ids := withDeadProxies(t, false, 1)
	acct := addTestAccount(t, "xsrfExit")
	bindAccountProxy(acct, ids[0])

	if _, err := streamGenerateOnce("hi", "hi", Models["gemini-3.6-flash"], nil, nil, nil, map[int64]bool{}); err == nil {
		t.Fatal("出口连不上，请求不该成功")
	}
	if n := proxyFailCount(ids[0]); n != 1 {
		t.Fatalf("抓 /app 连不上应记出口失败 1 次，实际 %d", n)
	}

	old := fetchAppTokensFn
	fetchAppTokensFn = func(string, int, string) (xsrfEntry, error) { return xsrfEntry{}, errMissingXSRFToken }
	t.Cleanup(func() { fetchAppTokensFn = old })
	if _, err := streamGenerateOnce("hi", "hi", Models["gemini-3.6-flash"], nil, nil, nil, map[int64]bool{}); err == nil {
		t.Fatal("cookie 失效，请求不该成功")
	}
	if n := proxyFailCount(ids[0]); n != 1 {
		t.Fatalf("cookie 的错不该记到出口上，出口失败次数应仍是 1，实际 %d", n)
	}
}

// 多轮路径同一判据：登录号的会话抓 /app 连不上，记到会话的出口上。
func TestConvXSRFNetworkFailureCountsAgainstExit(t *testing.T) {
	ids := withDeadProxies(t, false, 1)
	acct := addTestAccount(t, "convXsrfExit")
	a := accountByID(acct)
	conv := &convState{cookie: a.Cookie, sapisid: extractSAPISID(a.Cookie), isLogin: true,
		accountID: acct, proxyID: ids[0]}
	_, err := streamGenerateConv("hi", Models["gemini-3.6-flash"], conv, nil, nil)
	var unusable *convAccountUnusableError
	if !errors.As(err, &unusable) {
		t.Fatalf("应报取 XSRF 失败，得到 %v", err)
	}
	if n := proxyFailCount(ids[0]); n != 1 {
		t.Fatalf("多轮抓 /app 连不上应记出口失败 1 次，实际 %d", n)
	}
}

// 最后一个号栽在出口上时，提示指向出口；栽在 cookie 上时仍指向 Cookie 池。
func TestXSRFFailureMessageNamesTheExit(t *testing.T) {
	ids := withDeadProxies(t, false, 1)
	acct := addTestAccount(t, "xsrfMsg")
	bindAccountProxy(acct, ids[0])

	_, err := streamGenerateOnce("hi", "hi", Models["gemini-3.6-flash"], nil, nil, nil, map[int64]bool{})
	if err == nil || !strings.Contains(err.Error(), "像是出口的问题") || !strings.Contains(err.Error(), "检查出口 P1") {
		t.Fatalf("出口连不上时提示应指向出口 P1，得到 %v", err)
	}
	t.Logf("出口：%v", err)

	old := fetchAppTokensFn
	fetchAppTokensFn = func(string, int, string) (xsrfEntry, error) { return xsrfEntry{}, errMissingXSRFToken }
	t.Cleanup(func() { fetchAppTokensFn = old })
	_, err = streamGenerateOnce("hi", "hi", Models["gemini-3.6-flash"], nil, nil, nil, map[int64]bool{})
	if err == nil || strings.Contains(err.Error(), "出口的问题") || !strings.Contains(err.Error(), "「Cookie 池」用「检测」") {
		t.Fatalf("cookie 失效时提示应指向 Cookie 池，得到 %v", err)
	}
	t.Logf("cookie：%v", err)
}
