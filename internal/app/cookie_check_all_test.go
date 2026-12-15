package app

import (
	"errors"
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
