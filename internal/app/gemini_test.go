package app

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"
)

// 确认每个模型名解析出的 hex id 和 header 值正确。
func TestModelHeader(t *testing.T) {
	withPoolCookie(t) // 让要登录的模型可选，见 TestProHiddenWithoutCookie

	cases := []struct{ name, wantHex string }{
		{"gemini-3.6-flash", hexFlash36},
		{"gemini-3.5-flash-lite", hexFlashLite},
		{"gemini-3.8-flash", hexFlash38},
	}
	for _, c := range cases {
		name, mc, err := resolveModel(c.name)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if mc.HexID != c.wantHex {
			t.Errorf("%s: hex=%s want %s", c.name, mc.HexID, c.wantHex)
		}
		h := buildGeminiHeaders("", "", mc.HexID)
		got := h["x-goog-ext-525001261-jspb"]
		want := `[1,null,null,null,"` + c.wantHex + `"]`
		if got != want {
			t.Errorf("%s: header=%s want %s", c.name, got, want)
		}
		t.Logf("%-32s -> mode=%d header=%s", name, mc.Mode, got)
	}

	// @think=N 是历史遗留的假参数，剥掉后忽略，不报错也不改变路由
	name, mc, err := resolveModel("gemini-3.6-flash@think=2")
	if err != nil || name != "gemini-3.6-flash" || mc.HexID != hexFlash36 {
		t.Errorf("@think 后缀应被忽略, got name=%s hex=%s err=%v", name, mc.HexID, err)
	}
	// 未知模型仍然报错，不静默回落
	if _, _, err := resolveModel("no-such-model"); err == nil {
		t.Error("unknown model should error")
	}
	// 已移除的旧别名必须明确报错，不能悄悄回落到 3.6 Flash
	for _, gone := range []string{"gemini-3.5-flash", "gemini-3.5-flash-thinking",
		"gemini-3.5-flash-thinking-lite", "gemini-auto", "gemini-flash-lite"} {
		if _, _, err := resolveModel(gone); err == nil {
			t.Errorf("已移除的别名 %s 应该报错", gone)
		}
	}
	// 守的是「不许冒出假模型」：thinking 版复用同样的 hex，所以看**去重后的 hex 数**，
	// 不是条目数。3.6/3.5-lite/3.1-pro/3.8-flash + 4 Argon（#35）+ 4 Neon（#84）= 6 个；
	// 4 Hydrogen（#74）复用原 3.8 Flash 的 hex，不增加独立 hex。
	hexes := map[string]bool{}
	for _, m := range Models {
		hexes[m.HexID] = true
	}
	if len(hexes) != 6 {
		t.Errorf("只应存在 6 个真模型 hex, got %d", len(hexes))
	}
	// 反过来：每个真 hex 都应该有一个 thinking 版
	for _, base := range []string{hexFlash36, hexFlashLite, hexPro31, hexFlash38, hexArgon4, hexNeon4} {
		found := false
		for _, m := range Models {
			if m.HexID == base && m.Thinking {
				found = true
			}
		}
		if !found {
			t.Errorf("hex %s 缺 thinking 版", base)
		}
	}
}

// 抓包里真实的"被拒绝"响应：只有结束帧，没有内容帧（216 字节）。
// 注意结束帧里带 BardErrorInfo[1096]，但正常响应的结束帧同样带这个码，
// 所以判据只能是"有没有内容帧"。
const rejectedRaw = ")]}'\n\n122\n" +
	`[["wrb.fr",null,null,null,null,[13,null,[["type.googleapis.com/assistant.boq.bard.application.BardErrorInfo",[1096]]]]]]` +
	"\n56\n" + `[["di",192],["af.httprm",191,"8196459853603899163",2]]` +
	"\n25\n" + `[["e",4,null,null,216]]` + "\n"

// 正常响应：有内容帧，[39] 是模型 hex id、[42] 是显示名，结束帧同样带 1096。
const okRaw = ")]}'\n\n900\n" +
	`[["wrb.fr",null,"[null,[\"c_x\",\"r_y\"],null,null,[[\"rc_z\",[\"banana\"],null,null,null,null,null,null,[2],\"en\"]],null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,\"fbb127bbb056c959\",null,null,\"3.6 Flash\",true]"]]` +
	"\n122\n" +
	`[["wrb.fr",null,null,null,null,[13,null,[["type.googleapis.com/assistant.boq.bard.application.BardErrorInfo",[1096]]]]]]` + "\n"

func TestEmptyFrameDetection(t *testing.T) {
	if got := extractResponseText(rejectedRaw); got != "" {
		t.Errorf("被拒响应应解析出空文本, got %q", got)
	}
	if got := extractResponseText(okRaw); got != "banana" {
		t.Errorf("正常响应应解析出 banana, got %q", got)
	}
}

// usage 必须跟 requests 表口径一致（都走 tiktoken），不能退回 chars/4。
func TestUsageUsesTokenizer(t *testing.T) {
	initTokenizer()
	// 取一段 tiktoken 与 chars/4 结果明显不同的样本，否则断言区分不出新旧实现。
	prompt := "请详细解释注意力机制的计算过程，并说明多头注意力为什么有效。"
	text := "自注意力通过查询、键、值三组投影计算token之间的相关性权重。"

	if tokenizerOK && countTokens(prompt) == len(prompt)/4 {
		t.Skipf("样本无区分度（tiktoken 与 chars/4 同为 %d），换样本再测", countTokens(prompt))
	}

	u := buildUsage(prompt, text, false)
	if u["prompt_tokens"] != countTokens(prompt) || u["completion_tokens"] != countTokens(text) {
		t.Errorf("chat usage 没走 countTokens: %v", u)
	}
	if u["total_tokens"] != u["prompt_tokens"]+u["completion_tokens"] {
		t.Errorf("total 不等于两者之和: %v", u)
	}
	if tokenizerOK && u["prompt_tokens"] == len(prompt)/4 {
		t.Errorf("prompt_tokens 落在 chars/4 上，仍是旧实现: %v", u)
	}

	r := buildUsage(prompt, text, true)
	if r["input_tokens"] != countTokens(prompt) || r["output_tokens"] != countTokens(text) {
		t.Errorf("responses usage 没走 countTokens: %v", r)
	}
	if _, ok := r["prompt_tokens"]; ok {
		t.Error("responses API 不应出现 prompt_tokens 字段")
	}
}

func TestToolChoice(t *testing.T) {
	for _, c := range []struct {
		in         interface{}
		mode, name string
	}{
		{nil, "auto", ""},
		{"auto", "auto", ""},
		{"none", "none", ""},
		{"required", "required", ""},
		{map[string]interface{}{"type": "function",
			"function": map[string]interface{}{"name": "get_weather"}}, "required", "get_weather"},
		{"garbage", "auto", ""},
	} {
		m, n := parseToolChoice(c.in)
		if m != c.mode || n != c.name {
			t.Errorf("%v -> (%s,%s) want (%s,%s)", c.in, m, n, c.mode, c.name)
		}
	}

	tools := []map[string]interface{}{
		{"type": "function", "function": map[string]interface{}{"name": "get_weather"}},
		{"type": "function", "function": map[string]interface{}{"name": "send_email"}},
	}
	msgs := []map[string]interface{}{{"role": "user", "content": "hi"}}

	// none：工具定义完全不进 prompt
	if p := mustPrompt(t, msgs, tools, "none"); strings.Contains(p, "get_weather") {
		t.Errorf("tool_choice=none 不该注入工具定义: %s", p)
	}
	// required：必须出现强制措辞
	p := mustPrompt(t, msgs, tools, "required")
	if !strings.Contains(p, "MUST call one of the tools") {
		t.Errorf("tool_choice=required 缺强制指令: %s", p)
	}
	// 指定函数：只留该函数，且点名它
	p = mustPrompt(t, msgs, tools, map[string]interface{}{"type": "function",
		"function": map[string]interface{}{"name": "get_weather"}})
	if !strings.Contains(p, `MUST call the tool "get_weather"`) {
		t.Errorf("指定函数缺强制指令: %s", p)
	}
	if strings.Contains(p, "send_email") {
		t.Errorf("指定函数时不该带上其它工具: %s", p)
	}
	// auto：保持原来的宽松措辞
	if p := mustPrompt(t, msgs, tools, "auto"); !strings.Contains(p, "when needed") {
		t.Errorf("auto 应保持宽松措辞: %s", p)
	}
}

// 流式的核心不变量：所有增量拼起来必须精确等于最终文本，既不能丢也不能重复。
func TestDeltaTrackerAccumulates(t *testing.T) {
	// 上游每帧是累积全文，逐帧变长
	frames := []string{
		"Transformer",
		"Transformer 的核心",
		"Transformer 的核心是自注意力",
		"Transformer 的核心是自注意力机制。",
	}
	d := &deltaTracker{}
	var got string
	for _, f := range frames {
		got += d.Push(f)
	}
	want := cleanGeminiText(frames[len(frames)-1])
	if got != want {
		t.Errorf("增量拼接=%q want %q", got, want)
	}
	if d.emitted != want {
		t.Errorf("emitted=%q want %q", d.emitted, want)
	}

	// 重复帧不得再次发出
	if extra := d.Push(frames[len(frames)-1]); extra != "" {
		t.Errorf("重复帧不该产生增量, got %q", extra)
	}
	// 变短的帧（乱序到达）也不发
	if extra := d.Push("Transformer"); extra != "" {
		t.Errorf("更短的帧不该产生增量, got %q", extra)
	}

	// remainingText 负责补齐 tracker 跳过的尾巴
	full := want + "补充的尾巴"
	if r := remainingText(full, &StreamResult{Emitted: d.emitted}); r != "补充的尾巴" {
		t.Errorf("remainingText=%q want %q", r, "补充的尾巴")
	}
	// 非真流式（Emitted 为空）时应返回全文
	if r := remainingText(full, &StreamResult{}); r != full {
		t.Errorf("Emitted 为空时应返回全文")
	}
	// 最终正文比已发的还短、又对不上：没有可续发的
	if r := remainingText("另一段内容", &StreamResult{Emitted: d.emitted}); r != "" {
		t.Errorf("没有可续发的尾巴, got %q", r)
	}
}

// #137：上游把已发出的末尾 2 字节改写了（`x. ` → `x.`），之后的正文必须照常转发。
// #135：改写了已发的 61 字节、后面还有 1200 多字节。旧逻辑两例都整段丢掉后文。
func TestDeltaTrackerResyncAfterRewrite(t *testing.T) {
	tail := strings.Repeat("后面还有很长的正文，客户端必须全部收到。", 40)
	cases := []struct{ name, before, after string }{
		{"#137 末尾两字节", "第一步运行 `x. `", "第一步运行 `x.` 然后看输出。\n" + tail},
		{"#135 改写一段", "## 结论\n\n- **A** 方案可行，原因是 a、b、c。\n- **B** 方案不行", "## 结论\n\n- **A 方案**可行，原因有三：a、b、c。\n- **B 方案**不行，因为 d。\n" + tail},
		{"中文改写", "模型回答：这是第一版说法，", "模型回答：这是改过的说法，接着写下去。" + tail},
	}
	for _, c := range cases {
		d := &deltaTracker{}
		got := d.Push(c.before)
		got += d.Push(c.after)
		got += remainingOf(c.after+"收尾。", d.emitted)
		if !d.diverged {
			t.Errorf("%s: 应记为失配", c.name)
		}
		if !strings.HasSuffix(got, tail+"收尾。") {
			t.Errorf("%s: 后文丢了，客户端收到 %d 字节：%q", c.name, len(got), got[:min(len(got), 200)])
		}
		if strings.Count(got, "后面还有很长的正文") != 40 {
			t.Errorf("%s: 后文重复或缺失", c.name)
		}
	}

	// 收尾才发现失配（中途没有帧暴露改写）：同样从对齐点补发
	sent := "已发出的半句话 `y. `"
	final := "已发出的半句话 `y.` 完整的结尾。"
	if r := remainingOf(final, sent); r != " 完整的结尾。" {
		t.Errorf("收尾续发 = %q", r)
	}

	// 改写段很长时走尾部锚点：闸门实际发出的文本里含旧版本，后面又续了新文本
	old := strings.Repeat("旧", 600)
	shared := strings.Repeat("共同的后文", 10)
	sent = "开头" + old + shared
	final = "开头" + strings.Repeat("新", 600) + shared + "再往后。"
	if r := remainingOf(final, sent); r != "再往后。" {
		t.Errorf("锚点续发 = %q", r)
	}

	// 多字节字符中间失配，续发点必须落在字符边界上
	if r := remainingOf("测试中文", "测试日文"); !utf8.ValidString(r) {
		t.Errorf("续发切坏了 UTF-8: %q", r)
	}
}

// 服务端会静默降级（匿名请求 3.1 Pro 实际给 3.5 Flash-Lite），只看请求名发现
// 不了，所以要从响应帧里把它自报的模型名取出来单独记录。
func TestExtractUpstreamModel(t *testing.T) {
	if got := extractUpstreamModel(okRaw); got != "3.6 Flash" {
		t.Errorf("正常响应应取到 '3.6 Flash', got %q", got)
	}
	// 带"扩展"后缀的模型名也要能取全，不能在空格处截断
	downgraded := `[["wrb.fr",null,"[null,[\"c_x\",\"r_y\"],null,null,[[\"rc_z\",[\"hi\"]]],null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,null,\"fbb127bbb056c959\",null,null,\"3.6 Flash 扩展\",true]"]]`
	if got := extractUpstreamModel(downgraded); got != "3.6 Flash 扩展" {
		t.Errorf("应取到 '3.6 Flash 扩展', got %q", got)
	}
	// 被拒的响应没有模型名，不能瞎猜
	if got := extractUpstreamModel(rejectedRaw); got != "" {
		t.Errorf("被拒响应应返回空, got %q", got)
	}
}

// 没配 cookie 时 3.1 Pro 必然被静默降级成 Flash-Lite，不如干脆不暴露：
// 让客户端在选型时就拿到明确错误，而不是拿到一个"成功但其实不是 Pro"的回复。
// （配了有效 cookie 时它是真能用的，见 availableModels 注释。）
func TestProHiddenWithoutCookie(t *testing.T) {
	// cookie 池此时是空的（TestMain 给的是全新临时库）
	if _, ok := availableModels()["gemini-3.8-flash"]; ok {
		t.Error("无 cookie 时不该暴露 3.8 Flash")
	}
	// inner[80]（扩展思考）只在登录态生效，匿名带上服务端静默忽略，
	// 所以 thinking 版跟 3.1 Pro 一样不能暴露
	for name, m := range availableModels() {
		if m.Thinking {
			t.Errorf("无 cookie 时不该暴露 thinking 版: %s", name)
		}
	}
	if len(availableModels()) != 2 {
		t.Errorf("无 cookie 时应只剩 2 个模型, got %d", len(availableModels()))
	}
	_, _, err := resolveModel("gemini-3.8-flash")
	if err == nil {
		t.Fatal("无 cookie 时选 3.8 Flash 应该报错")
	}
	// 错误信息要说清为什么、以及怎么办，不能只是 unknown model
	if !strings.Contains(err.Error(), "cookie") ||
		!strings.Contains(err.Error(), "downgraded") ||
		!strings.Contains(err.Error(), "admin panel") {
		t.Errorf("错误信息没解释原因和解法: %v", err)
	}

	withPoolCookie(t)
	if _, ok := availableModels()["gemini-3.8-flash"]; !ok {
		t.Error("配了 cookie 时应暴露 3.8 Flash")
	}
	if _, _, err := resolveModel("gemini-3.8-flash"); err != nil {
		t.Errorf("配了 cookie 时不该报错: %v", err)
	}
	for _, n := range []string{"gemini-3.6-flash-thinking", "gemini-3.5-flash-lite-thinking",
		"gemini-4-hydrogen-thinking", "gemini-helium", "gemini-helium-thinking",
		"gemini-helium-thinking-medium"} {
		if _, ok := availableModels()[n]; !ok {
			t.Errorf("配了 cookie 时应暴露 %s", n)
		}
	}
	// 真正不存在的模型仍然是 unknown model，不能被 cookie 提示盖掉
	if _, _, err := resolveModel("no-such-model"); err == nil ||
		!strings.Contains(err.Error(), "unknown model") {
		t.Errorf("未知模型应报 unknown model, got %v", err)
	}
}

// withRetiredModel 往模型表里临时塞一个已下线的模型，用完删掉。
// 现在没有真的下线模型（3.1 Pro 的位置被 4 Neon 接替了），但机制要留着给下一次。
func withRetiredModel(t *testing.T, name string) {
	t.Helper()
	Models[name] = ModelConfig{HexID: hexPro31, Mode: 3, Retired: "gone upstream; use gemini-4-hydrogen instead"}
	t.Cleanup(func() { delete(Models, name) })
}

// 上游下线的模型：有没有 cookie 都不进列表，请求直接报下线原因，
// 不能被「要 cookie」或「unknown model」的提示盖掉。
func TestRetiredModels(t *testing.T) {
	const n = "gemini-test-retired"
	withRetiredModel(t, n)
	check := func(when string) {
		if _, ok := availableModels()[n]; ok {
			t.Errorf("%s: 下线模型 %s 不该出现在列表里", when, n)
		}
		_, _, err := resolveModel(n)
		if err == nil || !strings.Contains(err.Error(), "retired") ||
			!strings.Contains(err.Error(), "gemini-4-hydrogen") {
			t.Errorf("%s: %s 应报下线并给出替代, got %v", when, n, err)
		}
	}
	check("无 cookie")
	withPoolCookie(t)
	check("有 cookie")
}

// 3.1 Pro 的位置现在是 4 Neon：老名字有 cookie 时照常可用，不再报下线。
func TestPro31IsNeonAlias(t *testing.T) {
	withPoolCookie(t)
	for _, n := range []string{"gemini-3.1-pro", "gemini-3.1-pro-thinking", "gemini-4-neon", "gemini-4-neon-thinking"} {
		if _, ok := availableModels()[n]; !ok {
			t.Errorf("%s 应出现在列表里", n)
		}
		_, mc, err := resolveModel(n)
		if err != nil || mc.Mode != 3 {
			t.Errorf("%s: mode=%d err=%v", n, mc.Mode, err)
		}
	}
}

// 默认模型存的是下线模型时换成 fallbackDefaultModel，其余字段不动。
func TestReplaceRetiredDefault(t *testing.T) {
	withRetiredModel(t, "gemini-test-retired")
	c := RuntimeConfig{DefaultModel: "gemini-test-retired", RetryAttempts: 7}
	replaceRetiredDefault(&c)
	if c.DefaultModel != fallbackDefaultModel || c.RetryAttempts != 7 {
		t.Errorf("got %+v", c)
	}
	c = RuntimeConfig{DefaultModel: "gemini-4-carbon"}
	replaceRetiredDefault(&c)
	if c.DefaultModel != "gemini-4-carbon" {
		t.Errorf("没下线的默认模型被改了: %s", c.DefaultModel)
	}
}

// modelNeedsLogin 是「没 cookie 时排除哪些模型」和「#20 匿名优先要不要占号」
// 共用的单一判据，逐个模型钉死：纯文本非思考的 3.6/3.5-lite 匿名可用，其余全需登录。
func TestModelNeedsLogin(t *testing.T) {
	anon := map[string]bool{"gemini-3.6-flash": true, "gemini-3.5-flash-lite": true}
	for name, mc := range Models {
		want := !anon[name]
		if got := modelNeedsLogin(mc); got != want {
			t.Errorf("%s: modelNeedsLogin=%v want %v", name, got, want)
		}
	}
	// 跟 availableModels 的排除口径必须一致：无 cookie 时暴露的正好是匿名可用那批
	for name := range availableModels() {
		if modelNeedsLogin(Models[name]) {
			t.Errorf("%s 被 availableModels 暴露却判为需登录，两处判据不一致", name)
		}
	}
}

// cookieAcctView 的 health 派生（#18 面板标红）：fail_count>0 一律红（含被自动停用的死号），
// 手动停用且无失败=灰，没成功过=待检测，其余=正常。
func TestCookieHealthView(t *testing.T) {
	cases := []struct {
		a    CookieAccount
		want string
	}{
		{CookieAccount{Status: "enabled", FailCount: 0, LastOkAt: 100}, "ok"},
		{CookieAccount{Status: "enabled", FailCount: 3, LastOkAt: 100}, "dead"},
		{CookieAccount{Status: "disabled", FailCount: 5, LastOkAt: 100}, "dead"},
		{CookieAccount{Status: "disabled", FailCount: 0}, "disabled"},
		{CookieAccount{Status: "enabled", FailCount: 0, LastOkAt: 0}, "unknown"},
	}
	for _, c := range cases {
		if got := cookieAcctView(c.a)["health"]; got != c.want {
			t.Errorf("status=%s fail=%d ok=%d: health=%v want %s",
				c.a.Status, c.a.FailCount, c.a.LastOkAt, got, c.want)
		}
	}
}

// pickCookieAccount 的 SELECT+UPDATE 必须原子：N 个号被 N 个并发请求挑，
// 每个都该拿到不同的号。没加锁时两个请求会 SELECT 到同一个"最久未用"的号、
// 双双用它（跑 -race 更容易暴露）。
func TestPickCookieConcurrentDistinct(t *testing.T) {
	const n = 8
	for i := 0; i < n; i++ {
		id, err := accountAdd("conc", fmt.Sprintf("SAPISID=d%d; SID=x", i), "")
		if err != nil {
			t.Fatalf("插号失败: %v", err)
		}
		t.Cleanup(func() { _ = accountDelete(id) })
	}

	got := make([]int64, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			if a, ok := pickCookieAccount(); ok {
				got[idx] = a.ID
			}
		}(i)
	}
	close(start) // 让所有 goroutine 尽量同时冲挑号
	wg.Wait()

	seen := map[int64]int{}
	for _, id := range got {
		seen[id]++
	}
	for id, c := range seen {
		if c > 1 {
			t.Errorf("账号 #%d 被并发挑中 %d 次，挑号未串行化", id, c)
		}
	}
}

// 匿名优先（#20）的挑号判据：开关关时恒 false（保持旧行为）；开时只有纯文本、
// 非思考、无工具、不带附件的请求才走匿名，其余一律挑号。
func TestAnonFirstEligible(t *testing.T) {
	set := func(on bool) { rtMu.Lock(); rtVal.AnonFirst = on; rtMu.Unlock() }
	defer set(false)

	plain := Models["gemini-3.6-flash"]
	pro := Models["gemini-3.1-pro"]
	img := Models["gemini-image"]
	think := Models["gemini-3.6-flash-thinking"]

	set(false)
	if anonFirstEligible(plain, false) {
		t.Error("开关关时应恒 false（池里有号就用号）")
	}

	set(true)
	if !anonFirstEligible(plain, false) {
		t.Error("开 + 纯文本无附件应走匿名")
	}
	if anonFirstEligible(plain, true) {
		t.Error("带附件必须挑号（匿名引用被上游 1100 拒）")
	}
	if anonFirstEligible(pro, false) {
		t.Error("3.1 Pro 需登录，不能走匿名")
	}
	if anonFirstEligible(img, false) {
		t.Error("生图需登录，不能走匿名")
	}
	if anonFirstEligible(think, false) {
		t.Error("扩展思考需登录，不能走匿名")
	}
}

// 错误分类要按"看到之后该做什么"分，尤其得把"上游瞬时拒绝"和"出口被封"
// 分开——前者重试即可，后者必须换 IP，混在一起排查时判断不了。
func TestClassifyError(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"", ""},
		{"upstream returned no content frame (raw 381 bytes)", "upstream_rejected"},
		{"upstream reply had only an unparseable tool_call block (tool_call body 21 bytes: invalid character 'x' at offset 13; raw 5000 bytes)", "bad_tool_output"},
		{"direct IP slot full: rpm limit reached (configure proxies to scale)", "rate_limited_local"},
		{"all proxy slots full: rph limit reached", "rate_limited_local"},
		{"upstream HTTP 302: <HTML><HEAD><meta ...", "blocked_sorry"},
		{"upstream HTTP 429: too many requests", "upstream_429"},
		{"upstream HTTP 500: internal", "upstream_http_error"},
		{"unknown model: gemini-9", "bad_request"},
		{"image input not supported: ...", "bad_request"},
		{"dial tcp 1.2.3.4:10000: connectex: connection refused", "network"},
		{"remote error: tls: handshake failure", "network"},
	} {
		if got := classifyError(c.in); got != c.want {
			t.Errorf("classifyError(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// mustPrompt 是测试里的便捷包装：messagesToPrompt 现在会在 prompt 超长时返回错误。
func mustPrompt(t *testing.T, msgs []map[string]interface{}, tools []map[string]interface{},
	toolChoice interface{}) string {
	t.Helper()
	p, _ := messagesToPrompt(msgs, tools, toolChoice)
	return p
}

// #68：inner[31] 为真 = 上游出错话术。帧形状按实测抓的最小骨架拼。
func TestFailureReplyInLine(t *testing.T) {
	mk := func(v31 interface{}) string {
		inner := make([]interface{}, 32)
		inner[4] = []interface{}{[]interface{}{"rc_x", []interface{}{"I seem to be encountering an error. Can I try something else for you?"}}}
		inner[31] = v31
		ib, _ := json.Marshal(inner)
		line, _ := json.Marshal([]interface{}{[]interface{}{"wrb.fr", nil, string(ib)}})
		return string(line)
	}
	cases := []struct {
		v    interface{}
		want bool
	}{{true, true}, {1, true}, {nil, false}, {false, false}, {0, false}}
	for _, c := range cases {
		if got := failureReplyInLine(mk(c.v)); got != c.want {
			t.Errorf("inner[31]=%v: got %v want %v", c.v, got, c.want)
		}
	}
	// 短 inner（不到 32 槽）不能越界
	if failureReplyInLine(`[["wrb.fr",null,"[null,null,null,null,[[\"rc_x\",[\"hello world hello world hello world hello world hello world\"]]]]"]]` + strings.Repeat(" ", 200)) {
		t.Error("short inner misdetected")
	}
}

// 匿名和登录态下同一个 mode 拿到的模型不同（2026-11-30 实测）：匿名 mode 1 固定 3.5 Flash-Lite，
// mode 6 是网页 Auto。默认模型匿名走 Auto，flash-lite 匿名走 mode 1；带登录号时照旧。
func TestAnonWireMode(t *testing.T) {
	for name, want := range map[string][2]int{
		"gemini-3.6-flash":      {6, 1},
		"gemini-3.5-flash-lite": {1, 6},
		"gemini-4-hydrogen":     {1, 1},
		"gemini-4-neon":         {3, 3},
	} {
		mc := Models[name]
		if got := [2]int{mc.wireMode(false), mc.wireMode(true)}; got != want {
			t.Errorf("%s: wire mode anon/signed-in = %v, want %v", name, got, want)
		}
	}
}

// #111：上游吐 URL 途中先把半截包成 `[http://10.9](http://10.9)`，下一帧改成完整链接再继续。
// 半截链接不能先发出去，否则之后每帧都对不上前缀、后面的正文全丢。
func TestDeltaTrackerAutoLinkRewriteNoTruncation(t *testing.T) {
	frames := []string{
		"## 发现\n实测从 Carol 执行 `GET ",
		"## 发现\n实测从 Carol 执行 `GET [http://10.9](http://10.9)",
		"## 发现\n实测从 Carol 执行 `GET [http://10.95.43.43:8083/admin](http://10.95.43.43:8083/admin)` 可拿到明文 key。\n\n### 2. 第二条发现",
		"## 发现\n实测从 Carol 执行 `GET [http://10.95.43.43:8083/admin](http://10.95.43.43:8083/admin)` 可拿到明文 key。\n\n### 2. 第二条发现\n完整正文结尾。",
	}
	for _, chunk := range [][]string{frames, {frames[0], frames[1], frames[3]}} {
		d := &deltaTracker{}
		var got string
		for _, f := range chunk {
			got += d.Push(f)
		}
		finalText := cleanGeminiText(frames[len(frames)-1])
		got += remainingOf(finalText, d.emitted)
		if got != finalText {
			t.Fatalf("流式拼接不一致:\ngot:  %q\nwant: %q", got, finalText)
		}
		if d.diverged {
			t.Fatal("不该出现前缀失配")
		}
	}

	// 裸 URL 写到一半同样扣住；回复真以 URL 结尾时由 remainingOf 补回
	for _, s := range []string{"访问地址：https://example.com/path", "见 [https://a.b/c](https://a.b/c)"} {
		d := &deltaTracker{}
		out := d.Push(s)
		if out == s {
			t.Errorf("%q: 帧尾 URL 应先扣住", s)
		}
		if out += remainingOf(s, d.emitted); out != s {
			t.Errorf("末尾 URL 补发后 = %q，期望 %q", out, s)
		}
	}

	// URL 后面已经有别的字符：照常发出
	d := &deltaTracker{}
	if s := "打开 https://example.com 看看"; d.Push(s) != s {
		t.Errorf("稳定的 URL 不该被扣住: emitted=%q", d.emitted)
	}

	// 真的改写了已发内容：从对齐点续发，后文不丢
	d = &deltaTracker{}
	d.Push("第一段正文。")
	if got := d.Push("第一版改写过的正文，后面还有。"); !strings.HasSuffix(got, "后面还有。") || !d.diverged {
		t.Errorf("前缀失配应续发后文并记录: got=%q diverged=%v", got, d.diverged)
	}
}

func TestStripCiteMarkers(t *testing.T) {
	in := "[cite_start]The left one is a red circle[cite: 1].\n| **Vision**[cite: 1] | `x`[cite: 2, 3] |[cite_end]\n```go\ns := \"[cite: 9]\"\n```"
	want := "The left one is a red circle.\n| **Vision** | `x` |\n```go\ns := \"[cite: 9]\"\n```"
	if got := cleanGeminiText(in); got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestDeltaTrackerHoldsPartialCite(t *testing.T) {
	d := &deltaTracker{}
	var out string
	for _, f := range []string{"A red circle", "A red circle[", "A red circle[cite", "A red circle[cite: 1", "A red circle[cite: 1].", "A red circle[cite: 1]. Done"} {
		out += d.Push(f)
	}
	if out != "A red circle. Done" || d.diverged {
		t.Fatalf("got %q diverged=%v", out, d.diverged)
	}
}

// #146：Workspace 号带 inner[49]=40 时上游 0.2 秒回 269 字节、只有 1061 错误帧。
// 按码认出来不重试；正常响应结束帧里的 1096 不能被当成 1061。
func TestHasBardError(t *testing.T) {
	raw1061 := ")]}'\n\n180\n" +
		`[["wrb.fr",null,null,null,null,[7,null,[["type.googleapis.com/assistant.boq.bard.application.BardErrorInfo",[1061,null,"Gemini isn't available for your account. (1061)"]]]]]]` + "\n"
	if !hasBardError(raw1061, 1061) || hasContentFrame(raw1061) {
		t.Error("1061 错误帧没认出来")
	}
	for _, raw := range []string{okRaw, rejectedRaw} {
		if hasBardError(raw, 1061) || !hasBardError(raw, 1096) {
			t.Error("1096 结束帧被误认")
		}
	}
}

// #91：带工具时提示词要明说没有工具调用预算；不带工具时不加。
func TestToolPromptSaysNoBudget(t *testing.T) {
	msgs := []map[string]interface{}{{"role": "user", "content": "list files"}}
	tools := []map[string]interface{}{{"type": "function", "function": map[string]interface{}{"name": "run_command"}}}
	if p := mustPrompt(t, msgs, tools, nil); !strings.Contains(p, "There is NO limit on tool calls") {
		t.Fatal("带工具的提示词缺少「没有次数限制」")
	}
	if p := mustPrompt(t, msgs, nil, nil); strings.Contains(p, "NO limit") {
		t.Fatal("不带工具时不该加")
	}
}
