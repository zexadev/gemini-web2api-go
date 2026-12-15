package app

import "testing"

// temporaryChatEligible 的不变量：temporary_chat 开着才走临时对话，且 multi_turn 一律压制
// （两者冲突——临时对话不进会话列表，多轮要靠服务端留会话，见 temporaryChatEligible 注释）。
func TestTemporaryChatEligible(t *testing.T) {
	old := rtCfg()
	defer func() { rtMu.Lock(); rtVal = old; rtMu.Unlock() }()

	cases := []struct {
		temp, multi, want bool
	}{
		{false, false, false}, // 都关
		{true, false, true},   // 只开临时 → 生效
		{true, true, false},   // 临时+多轮 → 多轮压制
		{false, true, false},  // 只开多轮
	}
	for _, c := range cases {
		rtMu.Lock()
		rtVal.TemporaryChat = c.temp
		rtVal.MultiTurn = c.multi
		rtMu.Unlock()
		if got := temporaryChatEligible(); got != c.want {
			t.Errorf("temp=%v multi=%v => %v, 期望 %v", c.temp, c.multi, got, c.want)
		}
	}
}

// 视频、音乐、动图的产物只能从 hNvQHb 会话历史取，临时对话的会话 hNvQHb 是空壳（#102），
// 所以这三种一律不走临时对话；生图和文本照旧。
func TestTemporaryChatForSkipsHistoryTools(t *testing.T) {
	old := rtCfg()
	defer func() { rtMu.Lock(); rtVal = old; rtMu.Unlock() }()
	rtMu.Lock()
	rtVal.TemporaryChat = true
	rtVal.MultiTurn = false
	rtMu.Unlock()
	for tool, want := range map[int]bool{0: true, toolImage: true, toolVideo: false, toolMusic: false} {
		if got := temporaryChatFor(ModelConfig{Tool: tool}); got != want {
			t.Errorf("tool=%d => %v, 期望 %v", tool, got, want)
		}
	}
	// 动图走视频那条链路，成品也只在 hNvQHb 里；普通生图不受影响。
	if temporaryChatFor(Models["gemini-gif"]) {
		t.Error("gemini-gif 不该走临时对话")
	}
	if !temporaryChatFor(Models["gemini-image"]) {
		t.Error("gemini-image 应照旧走临时对话")
	}
	rtMu.Lock()
	rtVal.TemporaryChat = false
	rtMu.Unlock()
	if temporaryChatFor(ModelConfig{}) {
		t.Error("temporary_chat 关着时不该走临时对话")
	}
}
