package app

import (
	"testing"
	"time"
)

// 桶结构取自 2026-12-02 Ultra 号实测的 jSf9Qc 响应，剩余量按需改。
func TestExhaustedQuotaReset(t *testing.T) {
	cases := []struct {
		name string
		body string
		want int64 // 0 = 期望没用完
	}{
		{"两档都有剩余",
			`[["wrb.fr","jSf9Qc","[6,[[241920,0,2,[[1796709877,411443000]],null,null,241920],[12000,0,1,[[1796198677,411282000]],null,null,12000]],false]",null,null,null,"generic"]]`, 0},
		{"5 小时桶剩余为 0",
			`[["wrb.fr","jSf9Qc","[6,[[100000,0.58,2,[[1796709877,0]],null,null,241920],[0,1,1,[[1796198677,0]],null,null,12000]],false]",null,null,null,"generic"]]`, 1796198677},
		{"剩余被省成 null 也算用完",
			`[["wrb.fr","jSf9Qc","[1,[[5000,0.6,2,[[1796709877,0]],null,null,12096],[null,1,1,[[1796198677,0]],null,null,600]],false,[[true]]]",null,null,null,"generic"]]`, 1796198677},
		{"已用比例到 0.99 算用完",
			`[["wrb.fr","jSf9Qc","[6,[[241920,0,2,[[1796709877,0]],null,null,241920],[30,0.9975,1,[[1796198677,0]],null,null,12000]],false]",null,null,null,"generic"]]`, 1796198677},
		{"两档都用完取较晚的",
			`[["wrb.fr","jSf9Qc","[6,[[0,1,2,[[1796709877,0]],null,null,241920],[0,1,1,[[1796198677,0]],null,null,12000]],false]",null,null,null,"generic"]]`, 1796709877},
		{"响应里没有 payload", `[["wrb.fr","jSf9Qc",null,null,null,null,"generic"]]`, 0},
	}
	for _, c := range cases {
		got, ok := exhaustedQuotaReset(c.body)
		if c.want == 0 {
			if ok {
				t.Errorf("%s: 不该判用完，得到 %v", c.name, got)
			}
			continue
		}
		if !ok || got.Unix() != c.want {
			t.Errorf("%s: 得到 %v %v，期望 %d", c.name, got.Unix(), ok, c.want)
		}
	}
}

// 用完时冷却改成重置时间 + 余量；没用完维持固定值。
func TestMarkDowngradedUsesQuotaReset(t *testing.T) {
	setStrictModel(t, true)
	rtMu.Lock()
	rtVal.StrictModelCooldownMin = 300
	rtMu.Unlock()
	resetDowngrades(t)
	old := quotaResetFn
	t.Cleanup(func() { quotaResetFn = old })
	neon := Models["gemini-4-neon"]

	reset := time.Now().Add(42 * time.Minute).Truncate(time.Second)
	done := make(chan struct{})
	quotaResetFn = func(int64) (time.Time, bool) { defer close(done); return reset, true }
	markDowngraded(11, neon)
	<-done
	waitUntil := func(id int64) time.Time {
		for i := 0; i < 100; i++ {
			downgradeMu.Lock()
			u := downgradeUntil[downgradeKey{id, neon.Upstream}]
			downgradeMu.Unlock()
			if u.Equal(reset.Add(quotaResetMargin)) {
				return u
			}
			time.Sleep(5 * time.Millisecond)
		}
		downgradeMu.Lock()
		defer downgradeMu.Unlock()
		return downgradeUntil[downgradeKey{id, neon.Upstream}]
	}
	if u := waitUntil(11); !u.Equal(reset.Add(quotaResetMargin)) {
		t.Fatalf("用完时应冷却到 %v，得到 %v", reset.Add(quotaResetMargin), u)
	}

	done2 := make(chan struct{})
	quotaResetFn = func(int64) (time.Time, bool) { defer close(done2); return time.Time{}, false }
	before := time.Now()
	markDowngraded(12, neon)
	<-done2
	time.Sleep(10 * time.Millisecond)
	downgradeMu.Lock()
	u := downgradeUntil[downgradeKey{12, neon.Upstream}]
	downgradeMu.Unlock()
	if d := u.Sub(before); d < 299*time.Minute || d > 301*time.Minute {
		t.Fatalf("没用完应维持 300 分钟，得到 %v", d)
	}
}
