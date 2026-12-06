package app

import "testing"

func TestApplyNoHangSlots(t *testing.T) {
	cases := []struct {
		mode           int
		signedIn, paid bool
		tw             int
		want49         interface{}
	}{
		{1, true, true, thinkingNormal, 40},   // 付费号 Hydrogen
		{6, true, true, thinkingNormal, 40},   // 付费号 mode 6（Auto）
		{1, true, true, 2, nil},               // 付费号 Hydrogen High 不补，保住 High
		{1, true, false, thinkingNormal, nil}, // 免费号不补
		{6, true, false, thinkingNormal, nil},
		{1, false, false, thinkingNormal, nil}, // 匿名不补（带 40 会回空响应）
		{3, true, false, thinkingNormal, 40},   // Neon 只有付费号能用，不查档位
		{3, true, false, 2, 40},                // Neon 思考档不带 49 也挂，照补
		{3, false, false, thinkingNormal, nil},
		{8, false, false, thinkingNormal, 40}, // mode 8 照旧全套
	}
	for _, c := range cases {
		inner := make([]interface{}, innerSlots)
		applyNoHangSlots(inner, c.mode, c.signedIn, c.paid, c.tw)
		if inner[49] != c.want49 {
			t.Errorf("mode=%d signedIn=%v paid=%v tw=%d: inner[49]=%v，期望 %v", c.mode, c.signedIn, c.paid, c.tw, inner[49], c.want49)
		}
	}
}
