package app

import "testing"

func TestApplyNoHangSlots(t *testing.T) {
	const ws = tierWorkspace
	cases := []struct {
		mode     int
		signedIn bool
		tier     int
		tw       int
		want49   interface{}
	}{
		{1, true, 6, thinkingNormal, 40},  // 付费号 Hydrogen
		{6, true, 6, thinkingNormal, 40},  // 付费号 mode 6（Auto）
		{1, true, 6, 2, nil},              // 付费号 Hydrogen High 不补，保住 High
		{1, true, 1, thinkingNormal, nil}, // 免费号不补
		{6, true, 1, thinkingNormal, nil},
		{1, true, 0, thinkingNormal, nil},  // 档位查不到按免费号
		{1, false, 0, thinkingNormal, nil}, // 匿名不补（带 40 会回空响应）
		{3, true, 1, thinkingNormal, 40},   // Neon 只有付费号能用，不查档位
		{3, true, 0, 2, 40},                // Neon 思考档不带 49 也挂，照补
		{3, false, 0, thinkingNormal, nil},
		{8, false, 0, thinkingNormal, 40}, // mode 8 照旧全套
		{8, true, 6, thinkingNormal, 40},
		// #146 Workspace 号：Neon / Carbon 带 40 回 1061，改发 0；Hydrogen 不补
		{3, true, ws, thinkingNormal, 0},
		{3, true, ws, 2, 0},
		{8, true, ws, thinkingNormal, 0},
		{1, true, ws, thinkingNormal, nil},
		{6, true, ws, thinkingNormal, nil},
	}
	for _, c := range cases {
		inner := make([]interface{}, innerSlots)
		applyNoHangSlots(inner, c.mode, c.signedIn, c.tier, c.tw)
		if inner[49] != c.want49 {
			t.Errorf("mode=%d signedIn=%v tier=%d tw=%d: inner[49]=%v，期望 %v", c.mode, c.signedIn, c.tier, c.tw, inner[49], c.want49)
		}
		if c.mode == 8 && (inner[91] != 1 || inner[98] != 1) {
			t.Errorf("mode 8 tier=%d: 91/98 应为 1，得到 %v/%v", c.tier, inner[91], inner[98])
		}
	}
}
