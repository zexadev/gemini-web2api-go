package app

import (
	"encoding/json"
	"strings"
	"testing"
)

// feed 按给定的切法把整段文本喂进闸门，返回实际发给客户端的内容。
// 切法要能任意变化：上游帧边界落在哪儿完全不由我们决定，闸门的结果不能因此不同。
func feed(t *testing.T, chunks []string) string {
	t.Helper()
	var got strings.Builder
	g := newToolFenceGate(func(s string) { got.WriteString(s) })
	for _, c := range chunks {
		g.Push(c)
	}
	if got.String() != g.Sent() {
		t.Fatalf("Sent() 和实际发出的对不上: %q vs %q", g.Sent(), got.String())
	}
	return got.String()
}

// 逐字节喂是最狠的切法：每个字符都是一个新帧，半截围栏必然出现在帧边界上。
func chars(s string) []string {
	var out []string
	for _, r := range s {
		out = append(out, string(r))
	}
	return out
}

func TestToolFenceGate(t *testing.T) {
	cases := []struct {
		name string
		full string
		want string
	}{
		{"没有围栏就原样发", "你好，今天天气不错。", "你好，今天天气不错。"},
		{
			"围栏前后的正文都要发，围栏本身扣住",
			"让我查一下。\n```tool_call\n{\"name\": \"get_weather\", \"arguments\": {}}\n```\n查完了。",
			"让我查一下。\n\n查完了。",
		},
		{
			"整段都是围栏则一个字都不发",
			"```tool_call\n{\"name\": \"f\", \"arguments\": {}}\n```",
			"",
		},
		{
			"连着两个围栏",
			"a\n```tool_call\n{\"name\":\"f\"}\n```\nb\n```tool_call\n{\"name\":\"g\"}\n```\nc",
			"a\n\nb\n\nc",
		},
		{
			// 普通代码块不是 tool_call，不能扣住
			"普通代码块照常发",
			"看这段：\n```python\nprint(1)\n```\n就这样。",
			"看这段：\n```python\nprint(1)\n```\n就这样。",
		},
		{
			// 参数的字符串里带 ```：闭合围栏是 JSON 结束之后那个，不是第一个
			"参数里带代码块",
			"写文件。\n```tool_call\n" + fencedArgsCall + "\n```\n写好了。",
			"写文件。\n\n写好了。",
		},
		{
			// JSON 写坏了：流式判定不了闭合位置，围栏之后全部扣住，收尾由 remainingOf 补
			// （见 TestToolFenceGateBrokenFenceTail）
			"围栏里 JSON 写坏了",
			"a\n```tool_call\n{\"name\": f}\n```\nb",
			"a\n",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// 三种切法结果必须一致
			if got := feed(t, []string{c.full}); got != c.want {
				t.Errorf("整段喂: 得到 %q，期望 %q", got, c.want)
			}
			if got := feed(t, chars(c.full)); got != c.want {
				t.Errorf("逐字符喂: 得到 %q，期望 %q", got, c.want)
			}
			mid := len(c.full) / 2
			for mid < len(c.full) && !isRuneStart(c.full[mid]) {
				mid++
			}
			if got := feed(t, []string{c.full[:mid], c.full[mid:]}); got != c.want {
				t.Errorf("对半喂: 得到 %q，期望 %q", got, c.want)
			}
		})
	}
}

func isRuneStart(b byte) bool { return b&0xC0 != 0x80 }

// 闸门发出去的内容 + parseToolCalls 的最终文本，必须能拼回同一份正文 ——
// 这是流式和非流式结果一致的判据。
func TestToolFenceGateMatchesParse(t *testing.T) {
	full := "让我查一下。\n```tool_call\n{\"name\": \"get_weather\", \"arguments\": {\"city\": \"London\"}}\n```\n查完了。"

	streamed := feed(t, chars(full))
	final, calls := parseToolCalls(full)

	if len(calls) != 1 || calls[0].Function.Name != "get_weather" {
		t.Fatalf("工具调用没解析出来: %+v", calls)
	}
	// 流式发出的可能比最终文本多首尾空白（parseToolCalls 收尾会 TrimSpace）。
	if strings.TrimSpace(streamed) != final {
		t.Errorf("流式发出 %q，最终文本 %q", strings.TrimSpace(streamed), final)
	}
}

// fencedArgsCall 是一次写文件调用，content 里有两个 markdown 代码块（实测模型就这么吐：
// ``` 原样出现在 JSON 字符串里，换行和引号正常转义）。
const fencedArgsCall = `{"name": "write_file", "arguments": {"path": "README.md", "content": "# Foo\n\n` +
	"```" + `bash\npip install foo\n` + "```" + `\n\n` + "```" + `python\nprint(\"hi\")\n` + "```" + `\n"}}`

// 参数里的 ``` 不能把调用截断：要解析出完整参数，正文里不能漏出半截 JSON，
// 流式发出的和最终文本要一致。
func TestToolCallWithFencedArgs(t *testing.T) {
	full := "写文件。\n```tool_call\n" + fencedArgsCall + "\n```\n写好了。"
	final, calls := parseToolCalls(full)
	if len(calls) != 1 || calls[0].Function.Name != "write_file" {
		t.Fatalf("工具调用没解析出来: %+v，正文 %q", calls, final)
	}
	var args map[string]string
	if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &args); err != nil {
		t.Fatalf("参数不是合法 JSON: %v", err)
	}
	if want := "# Foo\n\n```bash\npip install foo\n```\n\n```python\nprint(\"hi\")\n```\n"; args["content"] != want {
		t.Errorf("content 得到 %q，期望 %q", args["content"], want)
	}
	if final != "写文件。\n\n写好了。" {
		t.Errorf("最终正文 %q", final)
	}
	if streamed := feed(t, chars(full)); strings.TrimSpace(streamed) != final {
		t.Errorf("流式发出 %q，最终文本 %q", streamed, final)
	}
}

// 未闭合的围栏：闸门扣住不发，最终文本里也去掉，丢弃原因写明没闭合。
// 只剩这个围栏时正文为空，callGemini 按坏围栏报错，不把半截 JSON 当正文返回。
func TestToolFenceGateUnclosed(t *testing.T) {
	full := "开始了。\n```tool_call\n{\"name\": \"f\""
	streamed := feed(t, chars(full))
	if streamed != "开始了。\n" {
		t.Fatalf("扣住的部分不对: %q", streamed)
	}
	final, calls, why := parseToolCallsDiag(full)
	if len(calls) != 0 || final != "开始了。" {
		t.Fatalf("未闭合围栏: 正文 %q，调用 %+v", final, calls)
	}
	if !strings.Contains(why, "not closed") {
		t.Errorf("丢弃原因 %q", why)
	}
	if rest := remainingOf(final, streamed); strings.Contains(rest, "tool_call") || strings.Contains(rest, "name") {
		t.Errorf("收尾补发漏出了围栏: %q", rest)
	}
	if text, calls, why := parseToolCallsDiag("```tool_call\n{\"name\": \"f\", \"arguments\": {\"x\": "); text != "" || len(calls) != 0 || why == "" {
		t.Errorf("只有未闭合围栏: text=%q calls=%d why=%q", text, len(calls), why)
	}
}

// 写坏的围栏只有一个 ```：它就是闭合，后面的正文照常保留，流式收尾补发的能接上。
func TestToolFenceGateBrokenFenceTail(t *testing.T) {
	full := "a\n```tool_call\n{\"name\": f}\n```\nb"
	streamed := feed(t, chars(full))
	final, calls := parseToolCalls(full)
	if len(calls) != 0 || final != "a\n\nb" {
		t.Fatalf("正文 %q，调用 %+v", final, calls)
	}
	if got := streamed + remainingOf(final, streamed); got != final {
		t.Errorf("流式发出 + 收尾补发 = %q，最终文本 %q", got, final)
	}
}

// #97：参数字符串里带裸换行（严格解析不过、要靠修复），同时嵌了 ```mermaid 代码块。
// 旧判据在第一个 ``` 处截断，后半截 "mermaid\ngraph TD…" 当正文漏出去、调用丢了。
func TestToolCallFencedArgsNeedsRepair(t *testing.T) {
	call := "{\"name\": \"write_file\", \"arguments\": {\"path\": \"a.md\", \"content\": \"# 图\n```mermaid\ngraph TD\n  A-->B\n```\n结束\"}}"
	full := "写文件。\n```tool_call\n" + call + "\n```\n写好了。"
	final, calls := parseToolCalls(full)
	if len(calls) != 1 || calls[0].Function.Name != "write_file" {
		t.Fatalf("工具调用没解析出来: %+v，正文 %q", calls, final)
	}
	var args map[string]string
	if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &args); err != nil {
		t.Fatalf("参数不是合法 JSON: %v", err)
	}
	if want := "# 图\n```mermaid\ngraph TD\n  A-->B\n```\n结束"; args["content"] != want {
		t.Errorf("content 得到 %q，期望 %q", args["content"], want)
	}
	if final != "写文件。\n\n写好了。" {
		t.Errorf("最终正文 %q", final)
	}
	for _, chunks := range [][]string{{full}, chars(full)} {
		streamed := feed(t, chunks)
		if strings.Contains(streamed, "mermaid") {
			t.Errorf("流式漏出了参数: %q", streamed)
		}
		if got := strings.TrimSpace(streamed + remainingOf(final, streamed)); got != final {
			t.Errorf("流式 + 收尾 = %q，最终文本 %q", got, final)
		}
	}
}

// 参数里带代码块、而且怎么修都解析不了：取最后一个 ``` 当闭合，不漏半截参数。
func TestToolCallFencedArgsUnparseable(t *testing.T) {
	full := "前文\n```tool_call\n{\"name\": \"w\", \"content\": \"```mermaid\ngraph\n```\" oops}\n```\n后文"
	final, calls, why := parseToolCallsDiag(full)
	if len(calls) != 0 || final != "前文\n\n后文" || why == "" {
		t.Errorf("正文 %q，调用 %d，原因 %q", final, len(calls), why)
	}
}

func TestPartialPrefixLen(t *testing.T) {
	m := toolFenceOpen // "```tool_call"
	for _, c := range []struct {
		s    string
		want int
	}{
		{"abc", 0},
		{"abc`", 1},
		{"abc``", 2},
		{"abc```", 3},
		{"abc```tool_c", 9},
		{"", 0},
		{"中文`", 1}, // 切点必须落在 ASCII 上，不能劈开多字节字符
		{"中文", 0},
	} {
		if got := partialPrefixLen(c.s, m); got != c.want {
			t.Errorf("partialPrefixLen(%q) = %d，期望 %d", c.s, got, c.want)
		}
	}
}

// 围栏里 arguments 缺失、为 null、换了键名、平铺、二次编码时，参数都要整理成 JSON 对象，
// 绝不能是 "null"（OpenAI 客户端会拒收）；没有工具名的围栏丢弃，不发半个调用（#69）。
func TestParseToolCallsArgsShapes(t *testing.T) {
	cases := []struct {
		fence    string
		wantName string // 空 = 期望丢弃
		wantArgs string
	}{
		{`{"name":"pwsh","arguments":{"command":"Get-Date"}}`, "pwsh", `{"command":"Get-Date"}`},
		{`{"name":"pwsh"}`, "pwsh", `{}`},
		{`{"name":"pwsh","arguments":null}`, "pwsh", `{}`},
		{`{"name":"pwsh","parameters":{"command":"ls"}}`, "pwsh", `{"command":"ls"}`},
		{`{"name":"pwsh","command":"pwd"}`, "pwsh", `{"command":"pwd"}`},
		{`{"name":"pwsh","arguments":"{\"command\":\"echo hi\"}"}`, "pwsh", `{"command":"echo hi"}`},
		{`{"tool":"read_file","input":{"path":"/a"}}`, "read_file", `{"path":"/a"}`},
		{`{"type":"function","function":{"name":"f","arguments":"{\"a\":1}"}}`, "f", `{"a":1}`},
		{`{"name":"pwsh","arguments":{"command":"ls"},"input":{"x":1}}`, "pwsh", `{"command":"ls"}`},
		{`{"arguments":{"command":"x"}}`, "", ""},
		{`null`, "", ""},
	}
	for _, c := range cases {
		text, calls := parseToolCalls("前文\n```tool_call\n" + c.fence + "\n```")
		if text != "前文" {
			t.Errorf("%s: 正文 = %q", c.fence, text)
		}
		if c.wantName == "" {
			if len(calls) != 0 {
				t.Errorf("%s: 应丢弃，得到 %+v", c.fence, calls)
			}
			continue
		}
		if len(calls) != 1 {
			t.Fatalf("%s: 得到 %d 个调用", c.fence, len(calls))
		}
		f := calls[0].Function
		if f.Name != c.wantName || f.Arguments != c.wantArgs {
			t.Errorf("%s: 得到 name=%q args=%s，期望 name=%q args=%s", c.fence, f.Name, f.Arguments, c.wantName, c.wantArgs)
		}
		var m map[string]interface{}
		if err := json.Unmarshal([]byte(f.Arguments), &m); err != nil || m == nil {
			t.Errorf("%s: args 不是 JSON 对象：%s", c.fence, f.Arguments)
		}
	}
}

// 回复只有一个解析不了的围栏时，parseToolCalls 返回空正文、无调用。
// callGemini / callGeminiConv 都要把这种结果当失败，不能回 200 + content:null。
func TestParseToolCallsOnlyBadFenceIsEmpty(t *testing.T) {
	for _, body := range []string{`{"arguments":{"command":"x"}}`, `{"name":`} {
		text, calls := parseToolCalls("```tool_call\n" + body + "\n```")
		if text != "" || len(calls) != 0 {
			t.Errorf("body %q: got text=%q calls=%d, want empty", body, text, len(calls))
		}
	}
}
