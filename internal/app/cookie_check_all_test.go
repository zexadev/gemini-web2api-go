package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// 出口并发满了：检测等槽位，等到了照常拿；等不到按原样报 RateLimitError。
func TestAcquireCheckSlotWaitsForConcurrency(t *testing.T) {
	withTestProxySlot(t, Proxy{ID: 99901301, Name: "check", URL: "http://check-slot.invalid", Enabled: true},
		func(c *RuntimeConfig) { c.PerIPConcurrent = 1 })
	held, ok, err := acquireSlot(0)
	if !ok {
		t.Fatal(err)
	}
	if _, ok, _ := acquireSlot(0); ok {
		t.Fatal("slot should be full")
	}
	go func() {
		time.Sleep(300 * time.Millisecond)
		releaseSlot(held.ID)
	}()
	start := time.Now()
	got, ok, err := acquireCheckSlot(0, 5*time.Second)
	if !ok {
		t.Fatalf("should get the slot once it is released: %v", err)
	}
	if waited := time.Since(start); waited < 200*time.Millisecond {
		t.Fatalf("returned after %v, before the slot was released", waited)
	}

	// 槽位一直不放：等满 wait 后报原来的错误。
	_, ok, err = acquireCheckSlot(0, 300*time.Millisecond)
	var rl *RateLimitError
	if ok || !errors.As(err, &rl) || rl.Reason != "concurrent" {
		t.Fatalf("ok=%v err=%v, want the concurrent RateLimitError", ok, err)
	}
	releaseSlot(got.ID)
}

// 一键检测：并行跑，按页面结果分成有效 / 失效 / 检测不了；出口问题不算失效。
func TestCheckAllAccountsClassifies(t *testing.T) {
	withTestProxySlot(t, Proxy{ID: 99901302, Name: "check", URL: "http://check-all.invalid", Enabled: true}, nil)
	old := fetchAppTokensFn
	t.Cleanup(func() { fetchAppTokensFn = old })
	cookies := map[string]string{
		"valid":   "SAPISID=check-all-valid; SID=1",
		"dead":    "SAPISID=check-all-dead; SID=1",
		"network": "SAPISID=check-all-network; SID=1",
	}
	ids := map[string]int64{}
	for name, c := range cookies {
		id, err := accountAdd("check-all-"+name, c, "")
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = id
		c := c
		t.Cleanup(func() { _ = accountDelete(id); invalidateXSRF(c) })
	}
	var mu sync.Mutex
	inflight, peak := 0, 0
	fetchAppTokensFn = func(cookie string, _ int, _ string) (xsrfEntry, error) {
		mu.Lock()
		inflight++
		if inflight > peak {
			peak = inflight
		}
		mu.Unlock()
		time.Sleep(150 * time.Millisecond)
		mu.Lock()
		inflight--
		mu.Unlock()
		switch cookie {
		case cookies["valid"]:
			return xsrfEntry{token: "t", fetched: time.Now()}, nil
		case cookies["dead"]:
			return xsrfEntry{}, errMissingXSRFToken
		}
		return xsrfEntry{}, errors.New("fetch /app: EOF")
	}

	got := map[int64]CookieCheck{}
	for _, c := range checkAllAccounts() {
		got[c.ID] = c
	}
	if c := got[ids["valid"]]; !c.OK || c.Dead || c.Label != "check-all-valid" {
		t.Errorf("valid account: %+v", c)
	}
	if c := got[ids["dead"]]; c.OK || !c.Dead {
		t.Errorf("dead account: %+v", c)
	}
	if c := got[ids["network"]]; c.OK || c.Dead {
		t.Errorf("a network error must not count as dead: %+v", c)
	}
	if peak < 2 {
		t.Errorf("checks ran one at a time (peak %d)", peak)
	}
}

// 删除已失效：只删自动停用的、检测判死且之后没成功过的；手动停用、只失败过一次、
// 检测判死后又成功过的都不删。POST 只删此刻仍是候选的 id。
func TestDeleteDeadAccounts(t *testing.T) {
	withTestProxySlot(t, Proxy{ID: 99901303, Name: "check", URL: "http://delete-dead.invalid", Enabled: true}, nil)
	old := fetchAppTokensFn
	t.Cleanup(func() { fetchAppTokensFn = old })
	fetchAppTokensFn = func(string, int, string) (xsrfEntry, error) { return xsrfEntry{}, errMissingXSRFToken }

	add := func(name string) CookieAccount {
		c := "SAPISID=delete-dead-" + name + "; SID=1"
		id, err := accountAdd("dd-"+name, c, "")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = accountDelete(id); invalidateXSRF(c); clearCheckDead(id) })
		return *accountByID(id)
	}
	autoOff, manualOff, checkedDead, failedOnce, recovered := add("auto"), add("manual"), add("checked"), add("once"), add("recovered")
	for i := 0; i < maxCookieAuthFailures; i++ {
		markAccountResult(autoOff.ID, false, "no SNlM0e")
	}
	if err := accountSetStatus(manualOff.ID, "disabled"); err != nil {
		t.Fatal(err)
	}
	markAccountResult(failedOnce.ID, false, "no SNlM0e")
	for _, a := range []CookieAccount{checkedDead, recovered} {
		if c := checkAccountCookie(a); !c.Dead {
			t.Fatalf("check should report #%d dead: %+v", a.ID, c)
		}
	}
	markAccountResult(recovered.ID, true, "")

	rec := httptest.NewRecorder()
	handleAdminCookieDead(rec, httptest.NewRequest("GET", "/admin/api/cookies/dead", nil))
	var list struct{ Items []deadCandidate }
	_ = json.Unmarshal(rec.Body.Bytes(), &list)
	candidates := map[int64]bool{}
	for _, c := range list.Items {
		candidates[c.ID] = true
	}
	for _, a := range []CookieAccount{autoOff, checkedDead} {
		if !candidates[a.ID] {
			t.Errorf("#%d (%s) should be a candidate: %s", a.ID, a.Label, rec.Body.String())
		}
	}
	for _, a := range []CookieAccount{manualOff, failedOnce, recovered} {
		if candidates[a.ID] {
			t.Errorf("#%d (%s) must not be a candidate", a.ID, a.Label)
		}
	}

	body, _ := json.Marshal(map[string][]int64{"ids": {autoOff.ID, manualOff.ID, checkedDead.ID, recovered.ID}})
	rec = httptest.NewRecorder()
	handleAdminCookieDead(rec, httptest.NewRequest("POST", "/admin/api/cookies/dead", bytes.NewReader(body)))
	var res struct{ Deleted, Skipped []int64 }
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	if len(res.Deleted) != 2 || len(res.Skipped) != 2 || accountByID(autoOff.ID) != nil || accountByID(checkedDead.ID) != nil ||
		accountByID(manualOff.ID) == nil || accountByID(recovered.ID) == nil {
		t.Fatalf("delete result %s", rec.Body.String())
	}
}
