package app

import (
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// 两个出口：A 并发占满，B 空闲。代理地址指向 127.0.0.1:1，真发请求会立刻连不上。
func withTwoProxies(t *testing.T, strict bool) (a, b int64) {
	t.Helper()
	a, b = 99901001, 99901002
	proxyMu.Lock()
	old := proxyCache
	proxyCache = []Proxy{
		{ID: a, Name: "A", URL: "http://127.0.0.1:1", Enabled: true},
		{ID: b, Name: "B", URL: "http://127.0.0.1:1", Enabled: true},
	}
	proxyMu.Unlock()
	rtMu.Lock()
	oldCfg := rtVal
	rtVal = RuntimeConfig{PerIPConcurrent: 1, PerIPRPM: 30, PerIPRPH: 80, ProxyCooldownMin: 120,
		StrictProxyBinding: strict, RequestTimeout: 5}
	rtMu.Unlock()
	s := getSlot(a)
	s.mu.Lock()
	s.inflight = 1
	s.mu.Unlock()
	t.Cleanup(func() {
		proxyMu.Lock()
		proxyCache = old
		proxyMu.Unlock()
		rtMu.Lock()
		rtVal = oldCfg
		rtMu.Unlock()
		slotsMu.Lock()
		delete(slots, a)
		delete(slots, b)
		slotsMu.Unlock()
	})
	return a, b
}

func setProxyField(id int64, f func(*Proxy)) {
	proxyMu.Lock()
	defer proxyMu.Unlock()
	for i := range proxyCache {
		if proxyCache[i].ID == id {
			f(&proxyCache[i])
		}
	}
}

func TestStrictBindingKeepsBoundProxy(t *testing.T) {
	a, b := withTwoProxies(t, true)
	_, ok, err := acquireSlot(a)
	var rle *RateLimitError
	if ok || !errors.As(err, &rle) || !rle.Bound || rle.ProxyID != a || rle.Reason != "concurrent" {
		t.Fatalf("严格绑定下绑定出口满了应报 Bound 错误，不换出口：ok=%v err=%v", ok, err)
	}

	// 冷却中的绑定出口同样不换。
	setProxyField(a, func(p *Proxy) { p.FailCount, p.LastUsed = proxyFailThreshold, time.Now().Unix() })
	if _, ok, err := acquireSlot(a); ok || !errors.As(err, &rle) || rle.Reason != "cooling" {
		t.Fatalf("冷却中应报 cooling：ok=%v err=%v", ok, err)
	}

	// 手动禁用 = 绑定失效，照常轮询到 B（调用方随后会重绑）。
	setProxyField(a, func(p *Proxy) { p.Enabled = false })
	p, ok, err := acquireSlot(a)
	if !ok || p.ID != b {
		t.Fatalf("绑定出口被禁用后应换到 B：p=%d ok=%v err=%v", p.ID, ok, err)
	}
	releaseSlot(p.ID)
}

func TestNonStrictBindingFallsBackToOtherProxy(t *testing.T) {
	a, b := withTwoProxies(t, false)
	p, ok, err := acquireSlot(a)
	if !ok || p.ID != b {
		t.Fatalf("默认（非严格）绑定出口满了应换到 B：p=%d ok=%v err=%v", p.ID, ok, err)
	}
	releaseSlot(p.ID)
}

func TestStrictBoundElsewhere(t *testing.T) {
	a, b := withTwoProxies(t, true)
	acct := &CookieAccount{ID: 1, ProxyID: a}
	if !strictBoundElsewhere(acct, b) {
		t.Error("绑在 A 的号不能借用 B")
	}
	if strictBoundElsewhere(acct, a) {
		t.Error("绑在 A 的号用 A 没问题")
	}
	if strictBoundElsewhere(&CookieAccount{ID: 2}, b) {
		t.Error("没绑定的号用哪个都行")
	}
	setProxyField(a, func(p *Proxy) { p.Enabled = false })
	if strictBoundElsewhere(acct, b) {
		t.Error("绑定的出口被禁用后，绑定不再算数")
	}
	rtMu.Lock()
	rtVal.StrictProxyBinding = false
	rtMu.Unlock()
	setProxyField(a, func(p *Proxy) { p.Enabled = true })
	if strictBoundElsewhere(acct, b) {
		t.Error("开关关着时不拦")
	}
}

// 端到端：号 1 绑 A（满），号 2 绑 B。严格绑定下请求应换成号 2、走 B，而不是让号 1 走 B。
func TestStrictBindingSwitchesAccountNotProxy(t *testing.T) {
	a, b := withTwoProxies(t, true)
	a1 := addTestAccount(t, "strictA")
	a2 := addTestAccount(t, "strictB")
	bindAccountProxy(a1, a)
	bindAccountProxy(a2, b)

	res, err := streamGenerateOnce("hi", "hi", Models["gemini-3.6-flash"], nil, nil, nil, map[int64]bool{})
	if err == nil {
		t.Fatal("出口地址是 127.0.0.1:1，请求不该成功")
	}
	if res.ProxyID != b || res.AccountID != a2 {
		t.Fatalf("应换成号 %d 走出口 %d，实际号 %d 出口 %d（err=%v）", a2, b, res.AccountID, res.ProxyID, err)
	}
	if acc := accountByID(a1); acc == nil || acc.ProxyID != a {
		t.Fatalf("号 1 的绑定不该被改：%+v", acc)
	}

	// 号 2 也不在了：只剩号 1，它的出口满着 → 报绑定出口不可用，不能借 B。
	_ = accountDelete(a2)
	_, err = streamGenerateOnce("hi", "hi", Models["gemini-3.6-flash"], nil, nil, nil, map[int64]bool{})
	var rle *RateLimitError
	if !errors.As(err, &rle) || !rle.Bound || rle.ProxyID != a {
		t.Fatalf("只剩绑在满出口上的号时应报 Bound 429，得到 %v", err)
	}
}

// 面板手动指定绑定：能设、能清（0），不存在的代理拒掉。
func TestPatchAccountProxyID(t *testing.T) {
	a, _ := withTwoProxies(t, false)
	id := addTestAccount(t, "manualBind")
	patch := func(body string) int {
		r := httptest.NewRequest("PATCH", fmt.Sprintf("/admin/api/cookies/%d", id), strings.NewReader(body))
		w := httptest.NewRecorder()
		handleAdminCookieItem(w, r)
		return w.Code
	}
	if c := patch(fmt.Sprintf(`{"proxy_id": %d}`, a)); c != 200 || accountByID(id).ProxyID != a {
		t.Fatalf("设绑定：code=%d proxy=%d", c, accountByID(id).ProxyID)
	}
	if c := patch(`{"proxy_id": 424242}`); c != 400 || accountByID(id).ProxyID != a {
		t.Fatalf("不存在的代理应 400 且不改绑定：code=%d proxy=%d", c, accountByID(id).ProxyID)
	}
	if c := patch(`{"label": "x"}`); c != 200 || accountByID(id).ProxyID != a {
		t.Fatalf("没传 proxy_id 不该动绑定：code=%d proxy=%d", c, accountByID(id).ProxyID)
	}
	if c := patch(`{"proxy_id": 0}`); c != 200 || accountByID(id).ProxyID != 0 {
		t.Fatalf("0 应清掉绑定：code=%d proxy=%d", c, accountByID(id).ProxyID)
	}
}

// 挑号时不收的号不能被记成刚用过，否则它在轮转里被白白推后。
func TestPickCookieAccountWhereDoesNotStampRejected(t *testing.T) {
	a1 := addTestAccount(t, "whereA")
	a2 := addTestAccount(t, "whereB")
	a3 := addTestAccount(t, "whereC")
	got, ok := pickCookieAccountWhere(nil, func(a *CookieAccount) bool { return a.ID == a3 })
	if !ok || got.ID != a3 {
		t.Fatalf("应挑到唯一被收的号 %d，得到 %+v", a3, got)
	}
	for _, id := range []int64{a1, a2} {
		if acc := accountByID(id); acc.LastUsedAt != 0 {
			t.Errorf("号 %d 没被收，不该记成刚用过：last_used_at=%d", id, acc.LastUsedAt)
		}
	}
	if acc := accountByID(a3); acc.LastUsedAt == 0 {
		t.Error("挑中的号应记成刚用过")
	}
	if _, ok := pickCookieAccountWhere(nil, func(*CookieAccount) bool { return false }); ok {
		t.Error("一个都不收时应返回没挑到")
	}
}

func slotInflight(id int64) int {
	s := getSlot(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inflight
}

// #132：三个号各绑一个出口、开严格绑定，出口全断。一个请求里三个号都要试到，每个号走自己的出口。
func TestStrictBindingTriesEachAccountOnItsOwnExit(t *testing.T) {
	ids := withDeadProxies(t, true, 3)
	accts := []int64{addTestAccount(t, "ownExitA"), addTestAccount(t, "ownExitB"), addTestAccount(t, "ownExitC")}
	for i, id := range accts {
		bindAccountProxy(id, ids[i])
	}
	_, err := streamGenerateOnce("hi", "hi", Models["gemini-3.6-flash"], nil, nil, nil, map[int64]bool{})
	if err == nil || !strings.Contains(err.Error(), "3 个账号") {
		t.Fatalf("三个号都该试到，得到 %v", err)
	}
	for i, id := range ids {
		if n := proxyFailCount(id); n != 1 {
			t.Errorf("出口 P%d 应各被自己的号用一次（失败 1 次），实际 %d", i+1, n)
		}
		if n := slotInflight(id); n != 0 {
			t.Errorf("出口 P%d 的 slot 没释放：inflight=%d", i+1, n)
		}
	}
}

// 号 1 的出口断了：换成号 2 时出口跟着换成号 2 自己的；号 2 的出口满着就跳过它（不记成刚用过），换号 3。
func TestStrictBindingSwitchesExitWithAccount(t *testing.T) {
	ids := withDeadProxies(t, true, 3)
	a1, a2, a3 := addTestAccount(t, "switchA"), addTestAccount(t, "switchB"), addTestAccount(t, "switchC")
	bindAccountProxy(a1, ids[0])
	bindAccountProxy(a2, ids[1])
	bindAccountProxy(a3, ids[2])
	deadCookie := accountByID(a1).Cookie
	usedURL := map[string]string{} // cookie → 抓 /app 走的出口地址
	old := fetchAppTokensFn
	fetchAppTokensFn = func(cookie string, _ int, proxyURL string) (xsrfEntry, error) {
		usedURL[cookie] = proxyURL
		if cookie == deadCookie {
			return xsrfEntry{}, errors.New(`Get "https://gemini.google.com/app": EOF`)
		}
		return xsrfEntry{token: "tok", fetched: time.Now()}, nil
	}
	t.Cleanup(func() {
		fetchAppTokensFn = old
		for _, id := range []int64{a2, a3} {
			invalidateXSRF(accountByID(id).Cookie)
		}
	})

	res, _ := streamGenerateOnce("hi", "hi", Models["gemini-3.6-flash"], nil, nil, nil, map[int64]bool{})
	if res.AccountID != a2 || res.ProxyID != ids[1] {
		t.Fatalf("应换成号 %d 走它自己的出口 %d，实际号 %d 出口 %d", a2, ids[1], res.AccountID, res.ProxyID)
	}
	if u := usedURL[accountByID(a2).Cookie]; u != proxyURLByID(ids[1]) {
		t.Fatalf("号 2 抓 /app 应走它自己的出口 %s，实际 %s", proxyURLByID(ids[1]), u)
	}
	for i, id := range ids {
		if n := slotInflight(id); n != 0 {
			t.Errorf("出口 P%d 的 slot 没释放：inflight=%d", i+1, n)
		}
	}

	// 号 2 的出口满着：跳过号 2，换号 3 走出口 3；号 2 不记成刚用过，满着的 slot 也不能被动。
	_, _ = getDB().Exec(`UPDATE accounts SET last_used_at=0 WHERE id IN (?,?,?)`, a1, a2, a3)
	s := getSlot(ids[1])
	s.mu.Lock()
	s.inflight = 5
	s.mu.Unlock()
	res, _ = streamGenerateOnce("hi", "hi", Models["gemini-3.6-flash"], nil, nil, nil, map[int64]bool{})
	if res.AccountID != a3 || res.ProxyID != ids[2] {
		t.Fatalf("号 2 的出口满着，应换成号 %d 走出口 %d，实际号 %d 出口 %d", a3, ids[2], res.AccountID, res.ProxyID)
	}
	if acc := accountByID(a2); acc.LastUsedAt != 0 {
		t.Errorf("号 2 被跳过，不该记成刚用过：last_used_at=%d", acc.LastUsedAt)
	}
	if n := slotInflight(ids[1]); n != 5 {
		t.Errorf("满着的出口 P2 占用数不该变：inflight=%d", n)
	}
}
