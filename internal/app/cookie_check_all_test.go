package app

import (
	"errors"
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
