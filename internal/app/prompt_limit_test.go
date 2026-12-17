package app

import (
	"fmt"
	"strings"
	"testing"
)

// 判据：prompt 超过单请求上限时**明确报错**，绝不悄悄改动内容。
//
// 上游超限时从**尾部**静默截断且不报错，而最新消息拼在末尾，所以被吃掉的正好是
// 用户刚问的那句 —— 模型只看到前面的系统前言，回一句通用开场白，既不答题也不
// 调工具。实测两个不同客户端的用户都栽在这上面，都被误认成"模型变笨"。
//
// 我们自己丢历史同样不行：那还是静默丢数据，只是换了个地方丢。客户端以为整段都
// 发出去了，模型却忘了东西。报 context_length_exceeded 是 OpenAI 兼容客户端认得
// 的信号，agentic 客户端收到会自己压缩上下文再试。

func withBudget(t *testing.T, n int) { // n = 字节预算
	t.Helper()
	old := rtCfg()
	next := old
	next.MaxPromptBytes = n
	rtMu.Lock()
	rtVal = next
	rtMu.Unlock()
	t.Cleanup(func() {
		rtMu.Lock()
		rtVal = old
		rtMu.Unlock()
	})
}

func longConversation(turns int) []map[string]interface{} {
	msgs := []map[string]interface{}{
		{"role": "system", "content": "你是一个 helpful assistant。"},
	}
	for i := 0; i < turns; i++ {
		msgs = append(msgs,
			map[string]interface{}{"role": "user", "content": strings.Repeat("历史填充内容。", 20)},
			map[string]interface{}{"role": "assistant", "content": "Noted."})
	}
	return append(msgs, map[string]interface{}{"role": "user", "content": "读取一下 task.md"})
}

// 错误信息要说清为什么被拒、该怎么办，否则用户只会以为是我们坏了。都以 "prompt is too long"
// 开头：Claude Code 之类的客户端按这个开头认超长、自动压缩上下文。
func TestPromptOverLimitErrors(t *testing.T) {
	anon := &PromptTooLongError{Kind: limitFreeContext, Bytes: 600000, Tokens: 120000, Budget: freeContextTokens}
	free := &PromptTooLongError{Kind: limitFreeContext, Bytes: 600000, Tokens: 120000, Budget: freeContextTokens, HasCookie: true, Tier: 1}
	unknown := &PromptTooLongError{Kind: limitFreeContext, Bytes: 600000, Tokens: 120000, Budget: freeContextTokens, HasCookie: true}
	paid := &PromptTooLongError{Kind: limitPaidContext, Bytes: 5000000, Tokens: 1000000, Budget: paidContextTokens, HasCookie: true, Tier: 6}
	inline := &PromptTooLongError{Kind: limitInlineMax, Bytes: 750000, Budget: promptInlineMaxBytes, HasCookie: true}
	rejected := &PromptTooLongError{Kind: limitUpstreamRejected, Bytes: 1000000}
	for _, e := range []*PromptTooLongError{anon, free, unknown, paid, inline, rejected} {
		if !strings.HasPrefix(e.Error(), "prompt is too long") {
			t.Errorf("没以 prompt is too long 开头：%v", e)
		}
	}
	for e, wants := range map[*PromptTooLongError][]string{
		// 匿名不是死路：付费号能读到 90 万 token
		anon: {fmt.Sprintf("120000 tokens > %d", freeContextTokens), "anonymous", "latest message", "Cookie pool", "900000"},
		// 免费号转附件没用，别让人以为是我们没转
		free:    {"free Google account", "attachments share the same budget", "Shorten"},
		unknown: {"could not be checked"},
		paid:    {"1000000 tokens > 900000", "Shorten"},
		inline:  {"750000 bytes", "700000-byte", "greeting"},
	} {
		for _, want := range wants {
			if !strings.Contains(e.Error(), want) {
				t.Errorf("错误信息缺少 %q：%v", want, e)
			}
		}
	}
	// 已经是登录号了，就别再让人去导 cookie
	for _, e := range []*PromptTooLongError{free, unknown, paid} {
		if strings.Contains(e.Error(), "Cookie pool") {
			t.Errorf("登录号还提示去导 cookie：%v", e)
		}
	}
	if strings.Contains(free.Error(), "could not be checked") {
		t.Error("查到了档位的免费号不该说查不到")
	}
}

// 没超限时一个字都不能动——包括不能有任何"省略了部分历史"之类的注入。
func TestPromptUnderLimitUntouched(t *testing.T) {
	withBudget(t, 10000000)
	msgs := longConversation(3)

	got, _ := messagesToPrompt(msgs, nil, nil)
	if want := buildPrompt(msgs, nil, nil); got != want {
		t.Error("没超限却改动了 prompt")
	}
	if !strings.Contains(got, "读取一下 task.md") {
		t.Error("最新提问不在 prompt 里")
	}
}

// 拼 prompt 时从不裁剪，max_prompt_bytes 填 0 也一样：超长在发请求时判（见 routePrompt）。
func TestPromptLimitDisabled(t *testing.T) {
	withBudget(t, 0)
	msgs := longConversation(200)

	got, _ := messagesToPrompt(msgs, nil, nil)
	if len(got) < 20000 {
		t.Error("拼 prompt 时不该有任何裁剪")
	}
}

// 上限判的是**整个 prompt**，工具定义也算进去——agentic 客户端的工具 schema
// 往往比对话本身还大，不算进去等于没设防。
func TestPromptLimitCountsToolDefs(t *testing.T) {
	withBudget(t, 5000)
	tools := []map[string]interface{}{{"type": "function", "function": map[string]interface{}{
		"name": "read_file", "description": strings.Repeat("一个很长的工具描述。", 300),
		"parameters": map[string]interface{}{"type": "object"}}}}
	msgs := []map[string]interface{}{{"role": "user", "content": "你好"}}

	if p, _ := messagesToPrompt(msgs, tools, nil); len(p) <= 5000 {
		t.Errorf("工具定义应该把 prompt 撑到 5000 字节以上，实际 %d", len(p))
	}
}
