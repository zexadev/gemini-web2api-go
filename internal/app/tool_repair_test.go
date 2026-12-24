package app

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// #121：围栏体 JSON 写坏的几种常见形状，修一遍后要能解析出调用，参数逐字对上。
func TestParseToolCallsRepairsCommonJSONSlips(t *testing.T) {
	cases := []struct {
		name  string
		fence string
		want  string // 期望的 arguments（JSON 字符串）
	}{
		{"cite 标记包住 JSON", "[cite_start]{\"name\":\"bash\",\"arguments\":{\"script\":\"ls\"}}[cite_end]", `{"script":"ls"}`},
		{"JSON 后跟 cite 编号", "{\"name\":\"bash\",\"arguments\":{\"script\":\"ls\"}}[cite: 1, 2]", `{"script":"ls"}`},
		{"字符串里裸换行", "{\"name\":\"bash\",\"arguments\":{\"script\":\"cd /tmp\nls -la\"}}", `{"script":"cd /tmp\nls -la"}`},
		{"字符串里裸制表符", "{\"name\":\"bash\",\"arguments\":{\"script\":\"a\tb\"}}", `{"script":"a\tb"}`},
		{`\' 转义`, `{"name":"bash","arguments":{"script":"echo it\'s done"}}`, `{"script":"echo it's done"}`},
		{`\$ 转义保留反斜杠`, `{"name":"bash","arguments":{"script":"echo \$HOME"}}`, `{"script":"echo \\$HOME"}`},
		{`不完整的 \u`, `{"name":"bash","arguments":{"script":"a\uZZ"}}`, `{"script":"a\\uZZ"}`},
		{"合法转义原样保留", "[cite_start]{\"name\":\"bash\",\"arguments\":{\"script\":\"a\\\"b\\\\c\\u00e9\"}}", `{"script":"a\"b\\cé"}`},
	}
	for _, c := range cases {
		text, calls := parseToolCalls("前文\n```tool_call\n" + c.fence + "\n```")
		if text != "前文" {
			t.Errorf("%s: 正文 = %q", c.name, text)
		}
		if len(calls) != 1 {
			t.Errorf("%s: 得到 %d 个调用", c.name, len(calls))
			continue
		}
		if calls[0].Function.Name != "bash" {
			t.Errorf("%s: name = %q", c.name, calls[0].Function.Name)
		}
		var got, want interface{}
		if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &got); err != nil {
			t.Errorf("%s: args 不是 JSON：%s", c.name, calls[0].Function.Arguments)
			continue
		}
		_ = json.Unmarshal([]byte(c.want), &want)
		gb, _ := json.Marshal(got)
		wb, _ := json.Marshal(want)
		if string(gb) != string(wb) {
			t.Errorf("%s: args = %s，期望 %s", c.name, gb, wb)
		}
	}
}

// 严格解析能过的围栏不走修复：字符串里的 cite 标记是参数内容，原样保留。
func TestParseToolCallsKeepsCiteInsideString(t *testing.T) {
	_, calls := parseToolCalls("```tool_call\n{\"name\":\"bash\",\"arguments\":{\"script\":\"grep '[cite: 1]' a.txt\"}}\n```")
	if len(calls) != 1 || !strings.Contains(calls[0].Function.Arguments, "[cite: 1]") {
		t.Fatalf("calls = %+v", calls)
	}
}

// 修完还是坏的照旧丢弃：没写完的 JSON、没有工具名的对象。
func TestParseToolCallsRepairStillRejectsBroken(t *testing.T) {
	for _, body := range []string{`{"name":`, `[cite_start]{"arguments":{"x":1}}[cite_end]`, `{"name":"a" "b"}`} {
		text, calls := parseToolCalls("```tool_call\n" + body + "\n```")
		if text != "" || len(calls) != 0 {
			t.Errorf("body %q: got text=%q calls=%d", body, text, len(calls))
		}
	}
}

func TestRepairToolJSONLeavesValidJSONUnchanged(t *testing.T) {
	for _, s := range []string{
		`{"name":"a","arguments":{"s":"x\ny\t\"q\" \\ \/ ` + `\` + `u00e9 [cite: 1]"}}`, // \u 转义要原样保留
		`{"a":[1,2,{"b":null}],"c":true}`,
		`{"name":"write","arguments":{"empty":"","colon":"a:b:c","arr":["x","y",{"z":1,"ok":true,"nil":null}]}}`,
		`{"name":"bash","arguments":"{\"cmd\":\"echo \\\"hi\\\"\"}"}`,
	} {
		if got := repairToolJSON(s); got != s {
			t.Errorf("repairToolJSON(%q) = %q", s, got)
		}
		if raw, err := decodeToolCallBody(s); err != nil || raw == nil {
			t.Errorf("decodeToolCallBody(%q) failed: %v", s, err)
		}
	}
}

// 丢弃原因只带长度和错误位置，不带围栏正文。
func TestParseToolCallsDiagReportsDropReason(t *testing.T) {
	_, _, why := parseToolCallsDiag("```tool_call\n{\"name\":\"a\" \"secret\"}\n```")
	if !strings.Contains(why, "tool_call body 21 bytes") || !strings.Contains(why, "at offset") || strings.Contains(why, "secret") {
		t.Errorf("语法错：%q", why)
	}
	_, _, why = parseToolCallsDiag("```tool_call\n{\"arguments\":{}}\n```")
	if why != "tool_call body 16 bytes: no tool name" {
		t.Errorf("无工具名：%q", why)
	}
	_, _, why = parseToolCallsDiag("```tool_call\nnull\n```")
	if why != "tool_call body 4 bytes: not a JSON object" {
		t.Errorf("null：%q", why)
	}
	_, calls, why := parseToolCallsDiag("```tool_call\n{\"name\":\"a\"}\n```")
	if why != "" || len(calls) != 1 {
		t.Errorf("正常围栏：why=%q calls=%d", why, len(calls))
	}
}

func TestParseToolCallsDiagIncludesRepairErrorWhenDifferent(t *testing.T) {
	_, _, why := parseToolCallsDiag("```tool_call\n{\"name\":\"a\",\"args\":\"\\`x\" \"secret\"}\n```")
	if !strings.Contains(why, "after repair:") || !strings.Contains(why, "at offset") || strings.Contains(why, "secret") {
		t.Errorf("修复后错误缺失或泄露正文：%q", why)
	}
	_, _, sameWhy := parseToolCallsDiag("```tool_call\n{\"name\":\"a\" \"secret\"}\n```")
	if strings.Contains(sameWhy, "after repair:") {
		t.Errorf("相同错误不应重复 after repair：%q", sameWhy)
	}
}

func TestParseToolCallsRepairsUnescapedDoubleQuotes(t *testing.T) {
	cases := []struct {
		name     string
		fence    string
		wantName string
		wantArgs map[string]interface{}
	}{
		{
			name:     "词内裸双引号 BN",
			fence:    `{"name":"write","arguments":{"text":"Badge "BN" ready"}}`,
			wantName: "write",
			wantArgs: map[string]interface{}{"text": `Badge "BN" ready`},
		},
		{
			name:     "HTML 属性 tone=forest",
			fence:    `{"name":"write","arguments":{"html":"<Badge tone="forest" size="sm">OK</Badge>"}}`,
			wantName: "write",
			wantArgs: map[string]interface{}{"html": `<Badge tone="forest" size="sm">OK</Badge>`},
		},
		{
			name:     "自然语言连续引号与结尾紧贴双引号",
			fence:    `{"name":"write","arguments":{"note":"She said "hi" "there""}}`,
			wantName: "write",
			wantArgs: map[string]interface{}{"note": `She said "hi" "there"`},
		},
		{
			name:     "首尾紧贴的裸双引号",
			fence:    `{"name":"write","arguments":{"note":""quoted""}}`,
			wantName: "write",
			wantArgs: map[string]interface{}{"note": `"quoted"`},
		},
		{
			name:     "逗号和括号前的裸双引号",
			fence:    `{"name":"write","arguments":{"msg":"Keep "A", "B" and ("C")","ok":true}}`,
			wantName: "write",
			wantArgs: map[string]interface{}{"msg": `Keep "A", "B" and ("C")`, "ok": true},
		},
		{
			name:     "花括号和方括号前的裸双引号",
			fence:    `{"name":"write","arguments":{"code":"const o = {k: "v"} + arr["x"]"}}`,
			wantName: "write",
			wantArgs: map[string]interface{}{"code": `const o = {k: "v"} + arr["x"]`},
		},
		{
			name:     "数组元素里花括号前的裸双引号",
			fence:    `{"name":"write","arguments":{"items":["a "b"} c","d"]}}`,
			wantName: "write",
			wantArgs: map[string]interface{}{"items": []interface{}{`a "b"} c`, "d"}},
		},
		{
			name:     "组合损坏：裸换行 + \\' + 裸双引号 + 外部 cite",
			fence:    "[cite_start]{\"name\":\"write\",[cite: 1]\"arguments\":{\"path\":\"a.md\",\"content\":\"Line 1: it\\'s \"ok\"\nLine 2: tone=\"forest\"\"}}[cite_end]",
			wantName: "write",
			wantArgs: map[string]interface{}{"path": "a.md", "content": "Line 1: it's \"ok\"\nLine 2: tone=\"forest\""},
		},
		{
			name:     "嵌套对象、数组、空串、冒号和已转义引号混用",
			fence:    `{"name":"edit","arguments":{"empty":"","url":"https://example.com:8080/a","nested":{"count":2,"flag":false,"nil":null,"tags":["v1","tag "beta""]},"mix":"keep \"old\" and "new""}}`,
			wantName: "edit",
			wantArgs: map[string]interface{}{
				"empty": "",
				"url":   "https://example.com:8080/a",
				"nested": map[string]interface{}{
					"count": float64(2),
					"flag":  false,
					"nil":   nil,
					"tags":  []interface{}{"v1", `tag "beta"`},
				},
				"mix": `keep "old" and "new"`,
			},
		},
		{
			name:     "二次编码的 arguments 字符串含裸双引号",
			fence:    `{"name":"write","arguments":"{\"path\":\"a.go\",\"text\":\"say "hi"\"}"}`,
			wantName: "write",
			wantArgs: map[string]interface{}{"path": "a.go", "text": `say "hi"`},
		},
		{
			name:     "JSX 双花括号内联样式含裸双引号",
			fence:    `{"name":"write","arguments":{"html":"<Card style={{color: "red"}} />"}}`,
			wantName: "write",
			wantArgs: map[string]interface{}{"html": `<Card style={{color: "red"}} />`},
		},
		{
			name:     "字符串里的对象数组字面量",
			fence:    `{"name":"write","arguments":{"code":"arr = [{k: "v"}]"}}`,
			wantName: "write",
			wantArgs: map[string]interface{}{"code": `arr = [{k: "v"}]`},
		},
		{
			name:     "字符串里的逗号后接非 JSON 键代码",
			fence:    `{"name":"write","arguments":{"code":"const a = {k: "v"}, b = 1;"}}`,
			wantName: "write",
			wantArgs: map[string]interface{}{"code": `const a = {k: "v"}, b = 1;`},
		},
		{
			name:     "字符串数组元素内的自然语言逗号与引号",
			fence:    `{"name":"write","arguments":{"items":["Keep "A", "B" and ("C")"]}}`,
			wantName: "write",
			wantArgs: map[string]interface{}{"items": []interface{}{`Keep "A", "B" and ("C")`}},
		},
		{
			name:     "数组元素奇数内部引号后接另一个脏字符串",
			fence:    `{"name":"write","arguments":{"items":["5" pipe","Badge "BN" ready"]}}`,
			wantName: "write",
			wantArgs: map[string]interface{}{"items": []interface{}{`5" pipe`, `Badge "BN" ready`}},
		},
		{
			name:     "嵌套数组不破坏外层奇偶性",
			fence:    `{"name":"write","arguments":{"items":["5" pipe","Badge "BN" ready",["7" pipe"]]}}`,
			wantName: "write",
			wantArgs: map[string]interface{}{"items": []interface{}{`5" pipe`, `Badge "BN" ready`, []interface{}{`7" pipe`}}},
		},
		{
			name:     "嵌套数组闭合后紧跟兄弟字段",
			fence:    `{"name":"write","arguments":{"items":["5" pipe","Badge "BN" ready",["7" pipe"]],"next":"ok"}}`,
			wantName: "write",
			wantArgs: map[string]interface{}{"items": []interface{}{`5" pipe`, `Badge "BN" ready`, []interface{}{`7" pipe`}}, "next": "ok"},
		},
		{
			name:     "多元素数组第二项含自然语言逗号与引号",
			fence:    `{"name":"write","arguments":{"items":["first","Keep "A", "B" and ("C")"]}}`,
			wantName: "write",
			wantArgs: map[string]interface{}{"items": []interface{}{`first`, `Keep "A", "B" and ("C")`}},
		},
		{
			name:     "数组元素逗号后接易误判词法前缀",
			fence:    `{"name":"write","arguments":{"items":["a "x", nullable","b "x", truest","c "x", falsehood","d "x", --verbose","e "x", - note"]}}`,
			wantName: "write",
			wantArgs: map[string]interface{}{"items": []interface{}{`a "x", nullable`, `b "x", truest`, `c "x", falsehood`, `d "x", --verbose`, `e "x", - note`}},
		},
		{
			name:     "转义反斜杠紧贴引号",
			fence:    `{"name":"write","arguments":{"path":"C:\\","text":"tail \\" and "hi""}}`,
			wantName: "write",
			wantArgs: map[string]interface{}{"path": `C:\`, "text": `tail \" and "hi"`},
		},
		{
			name:     "UTF-8 多字节文本夹带裸双引号",
			fence:    `{"name":"write","arguments":{"msg":"Tiếng Việt "Xin chào", 日本語 "こんにちは" 🚀"}}`,
			wantName: "write",
			wantArgs: map[string]interface{}{"msg": `Tiếng Việt "Xin chào", 日本語 "こんにちは" 🚀`},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			text, calls, why := parseToolCallsDiag("前文\n```tool_call\n" + c.fence + "\n```")
			if text != "前文" || why != "" {
				t.Fatalf("text=%q why=%q", text, why)
			}
			if len(calls) != 1 {
				t.Fatalf("got %d calls, want 1", len(calls))
			}
			if calls[0].Function.Name != c.wantName {
				t.Fatalf("name=%q, want %q", calls[0].Function.Name, c.wantName)
			}
			var got interface{}
			if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &got); err != nil {
				t.Fatalf("invalid args JSON: %v (%s)", err, calls[0].Function.Arguments)
			}
			gb, _ := json.Marshal(got)
			wb, _ := json.Marshal(c.wantArgs)
			if string(gb) != string(wb) {
				t.Errorf("args = %s, want %s", gb, wb)
			}
		})
	}
}

func TestParseToolCallsMultiKBFencedMarkdownWithUnescapedQuotes(t *testing.T) {
	var doc strings.Builder
	doc.WriteString("# UI Spec\n\n```tsx\n")
	for i := 0; i < 60; i++ {
		doc.WriteString(`<Card tone="forest" label="BN" data-note="Keep "A", "B" and ("C")" />` + "\n")
	}
	doc.WriteString("```\n\nDone.")

	// 故意不转义内层双引号与裸换行，模拟模型大段写入文件时的典型损坏。
	payload := "```tool_call\n{\"name\":\"write\",\"arguments\":{\"path\":\"spec.md\",\"content\":\"" + doc.String() + "\"}}\n```"
	if len(payload) < 3000 {
		t.Fatalf("expected multi-KB payload, got %d bytes", len(payload))
	}
	text, calls, why := parseToolCallsDiag("开始写入\n" + payload)
	if text != "开始写入" || why != "" {
		t.Fatalf("text=%q why=%q", text, why)
	}
	if len(calls) != 1 || calls[0].Function.Name != "write" {
		t.Fatalf("calls=%+v", calls)
	}
	var args struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &args); err != nil {
		t.Fatalf("unmarshal args: %v", err)
	}
	if args.Path != "spec.md" || args.Content != doc.String() {
		t.Errorf("path=%q content len=%d (want %d)", args.Path, len(args.Content), len(doc.String()))
	}
}

func TestArgsObjectRepairAndReject(t *testing.T) {
	// 外层 JSON 完全合法（严格解析直接过），但二次编码的 arguments 解出后含裸双引号和裸换行，
	// 必然走 argsObject 自己的 repairToolJSON 兜底分支。
	outer := `{"name":"write","arguments":"{\"path\":\"a.md\",\"text\":\"Badge \"BN\"\nline2\"}"}`
	var raw map[string]interface{}
	if err := json.Unmarshal([]byte(outer), &raw); err != nil {
		t.Fatalf("outer should be valid JSON: %v", err)
	}
	argStr, _ := raw["arguments"].(string)
	var strictInner map[string]interface{}
	if err := json.Unmarshal([]byte(argStr), &strictInner); err == nil {
		t.Fatalf("expected inner arguments string to fail strict JSON unmarshal: %q", argStr)
	}
	got, ok := argsObject(argStr)
	if !ok {
		t.Fatalf("argsObject failed on repairable double-encoded string")
	}
	var parsed map[string]string
	if err := json.Unmarshal([]byte(got), &parsed); err != nil {
		t.Fatalf("argsObject returned invalid JSON: %v (%s)", err, got)
	}
	if parsed["path"] != "a.md" || parsed["text"] != "Badge \"BN\"\nline2" {
		t.Errorf("parsed = %+v", parsed)
	}

	// 端到端 parseToolCalls 同样能解析出修复后的参数
	_, calls, why := parseToolCallsDiag(toolFenceOpen + "\n" + outer + "\n" + toolFenceClose)
	if why != "" || len(calls) != 1 {
		t.Fatalf("calls=%+v why=%q", calls, why)
	}
	var parsed2 map[string]string
	if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &parsed2); err != nil {
		t.Fatalf("invalid call arguments: %v", err)
	}
	if parsed2["path"] != "a.md" || parsed2["text"] != "Badge \"BN\"\nline2" {
		t.Errorf("parsed2 = %+v", parsed2)
	}

	// 非对象字符串必须继续返回 false
	for _, bad := range []interface{}{"null", "[1,2]", "plain text", "", nil, 123, []interface{}{1}} {
		if out, ok := argsObject(bad); ok {
			t.Errorf("argsObject(%#v) = (%q, true), want false", bad, out)
		}
	}
}

func TestParseToolCallsInnerJSONFenceWithUnescapedQuotesAndStreaming(t *testing.T) {
	inner := "# Example\n" + toolFenceClose + "json\n{\"outer\": {\"a\": \"1\"}}\n" + toolFenceClose + "\nMore text."
	// 故意不转义内层双引号与裸换行，且内层 json 代码块的闭合花括号深度与外层一致。
	call := `{"name":"write","arguments":{"content":"` + inner + `"}}`
	full := "前文\n" + toolFenceOpen + "\n" + call + "\n" + toolFenceClose + "\n后文"

	final, calls, why := parseToolCallsDiag(full)
	if why != "" || len(calls) != 1 || calls[0].Function.Name != "write" {
		t.Fatalf("final=%q why=%q calls=%+v", final, why, calls)
	}
	if final != "前文\n\n后文" {
		t.Errorf("final text = %q, want %q", final, "前文\n\n后文")
	}
	var args struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &args); err != nil {
		t.Fatalf("invalid args JSON: %v (%s)", err, calls[0].Function.Arguments)
	}
	if args.Content != inner {
		t.Errorf("content = %q, want %q", args.Content, inner)
	}

	// 流式 toolFenceGate（整段喂与逐字符喂）必须与 final 一致，绝不把 More text. 漏成正文。
	for _, chunks := range [][]string{{full}, chars(full)} {
		streamed := feed(t, chunks)
		if strings.Contains(streamed, "More text") || strings.Contains(streamed, "outer") {
			t.Errorf("streaming leaked tool body: %q", streamed)
		}
		if got := strings.TrimSpace(streamed + remainingOf(final, streamed)); got != final {
			t.Errorf("streamed + remaining = %q, want %q", got, final)
		}
	}
}

func TestParseToolCallsStrictDecoderInnerFenceAndOddSingleFence(t *testing.T) {
	// 严格解析前缀合法（\n 已转义，json.NewDecoder 直接解出到内层 "}} 处），
	// 但该前缀里含奇数个 ```，紧跟的 ``` 闭合的是内层代码块而非外层 tool_call 围栏。
	rawBody := `{"name":"write","arguments":{"content":"` + toolFenceClose + "text\\nx \"}" + "}" + toolFenceClose + "\nMore text.\"}" + "}"
	// 确认严格解码器确实能直接解出截断前缀（走 strict-decoder 路径）
	var prefix json.RawMessage
	if err := json.NewDecoder(strings.NewReader(rawBody)).Decode(&prefix); err != nil {
		t.Fatalf("expected strict decoder to accept truncated prefix, got err: %v", err)
	}
	full := toolFenceOpen + "\n" + rawBody + "\n" + toolFenceClose + "\nAFTER"
	wantContent := toolFenceClose + "text\nx \"}" + "}" + toolFenceClose + "\nMore text."

	final, calls, why := parseToolCallsDiag(full)
	if why != "" || len(calls) != 1 || calls[0].Function.Name != "write" {
		t.Fatalf("final=%q why=%q calls=%+v", final, why, calls)
	}
	if final != "AFTER" {
		t.Errorf("final text = %q, want %q", final, "AFTER")
	}
	var args struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &args); err != nil {
		t.Fatalf("invalid args JSON: %v (%s)", err, calls[0].Function.Arguments)
	}
	if args.Content != wantContent {
		t.Errorf("content = %q, want %q", args.Content, wantContent)
	}
	for _, chunks := range [][]string{{full}, chars(full)} {
		streamed := feed(t, chunks)
		if strings.Contains(streamed, "More text") {
			t.Errorf("streaming leaked tool body: %q", streamed)
		}
		if got := strings.TrimSpace(streamed + remainingOf(final, streamed)); got != final {
			t.Errorf("streamed + remaining = %q, want %q", got, final)
		}
	}

	// 合法 JSON 本身确实只含一个未闭合 ``` 时，final=true 仍须回退到该合法严格匹配，且流式保持前缀一致。
	singleFence := "前文\n" + toolFenceOpen + "\n" + `{"name":"write","arguments":{"content":"literal ` + toolFenceClose + ` here"}}` + "\n" + toolFenceClose + "\nAFTER"
	final2, calls2, why2 := parseToolCallsDiag(singleFence)
	if why2 != "" || len(calls2) != 1 || final2 != "前文\n\nAFTER" {
		t.Fatalf("single fence: final=%q why=%q calls=%+v", final2, why2, calls2)
	}
	if err := json.Unmarshal([]byte(calls2[0].Function.Arguments), &args); err != nil || args.Content != "literal "+toolFenceClose+" here" {
		t.Errorf("single fence content = %q err=%v", args.Content, err)
	}
	for _, chunks := range [][]string{{singleFence}, chars(singleFence)} {
		streamed := feed(t, chunks)
		if got := strings.TrimSpace(streamed + remainingOf(final2, streamed)); got != final2 {
			t.Errorf("single fence streamed + remaining = %q, want %q", got, final2)
		}
	}
}

func buildFenceDensePayload(pairs int) (full, content string) {
	var sb strings.Builder
	for i := 0; i < pairs; i++ {
		sb.WriteString(toolFenceClose + "tsx\n<Card tone=\"forest\" label=\"BN\" />\n" + toolFenceClose + "\n")
		sb.WriteString("Line of markdown documentation with `code` and enough text to exceed 20KB payload size!\n")
	}
	content = sb.String()
	full = toolFenceOpen + "\n" + `{"name":"write","arguments":{"path":"dense.md","content":"` + content + `"}}` + "\n" + toolFenceClose + "\nDONE"
	return full, content
}

func splitFixedChunks(s string, size int) []string {
	chunks := make([]string, 0, (len(s)+size-1)/size)
	for i := 0; i < len(s); i += size {
		end := i + size
		if end > len(s) {
			end = len(s)
		}
		chunks = append(chunks, s[i:end])
	}
	return chunks
}

func TestParseToolCallsFenceDenseLargePayloadFast(t *testing.T) {
	full, content := buildFenceDensePayload(200)
	if len(full) < 20000 {
		t.Fatalf("expected >=20KB payload, got %d bytes", len(full))
	}
	final, calls, why := parseToolCallsDiag(full)
	if why != "" || len(calls) != 1 || final != "DONE" {
		t.Fatalf("final=%q why=%q calls=%+v", final, why, calls)
	}
	var args struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &args); err != nil {
		t.Fatalf("invalid args JSON: %v", err)
	}
	if args.Path != "dense.md" || args.Content != content {
		t.Errorf("path=%q content len=%d want %d", args.Path, len(args.Content), len(content))
	}

	// 小分片（64 字节）流式推入 200+ 内层 ``` 围栏，验证正确性与线性时间。
	chunks := splitFixedChunks(full, 64)
	start := time.Now()
	streamed := feed(t, chunks)
	elapsed := time.Since(start)
	if streamed != "\nDONE" {
		t.Errorf("streamed = %q, want %q", streamed, "\nDONE")
	}
	if elapsed > time.Second {
		t.Errorf("streamed fence-dense payload took too long: %v", elapsed)
	}

	// 确定性线性分配断言：N vs 4N 内层围栏按 64 字节分片流式推入，
	// 总堆分配应接近 O(N)（约 4x），而不是 O(N^2) 缓冲拷贝（约 16x）。
	measureStreamAllocs := func(pairs int) int64 {
		p, _ := buildFenceDensePayload(pairs)
		cs := splitFixedChunks(p, 64)
		res := testing.Benchmark(func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				g := newToolFenceGate(func(string) {})
				for _, ch := range cs {
					g.Push(ch)
				}
				if g.Sent() != "\nDONE" {
					b.Fatalf("unexpected streamed output: %q", g.Sent())
				}
			}
		})
		return res.AllocedBytesPerOp()
	}
	allocN := measureStreamAllocs(100)
	alloc4N := measureStreamAllocs(400)
	ratio := float64(alloc4N) / float64(allocN)
	t.Logf("fence-dense stream allocs: N=100 pairs => %d B/op, 4N=400 pairs => %d B/op, ratio=%.2fx", allocN, alloc4N, ratio)
	if allocN <= 0 || alloc4N > allocN*8 {
		t.Errorf("non-linear streaming allocation: N=100 pairs allocated %d B/op, 4N=400 pairs allocated %d B/op (ratio %.2fx > 8x)", allocN, alloc4N, ratio)
	}
}

func TestParseToolCallsLiteralInnerToolCallFence(t *testing.T) {
	inner := "Example\n" + toolFenceOpen + "\n{}\n" + toolFenceClose + "\nDone."
	call := `{"name":"write","arguments":{"content":"` + inner + `"}}`
	full := "前文\n" + toolFenceOpen + "\n" + call + "\n" + toolFenceClose + "\n后文"

	final, calls, why := parseToolCallsDiag(full)
	if why != "" || len(calls) != 1 || calls[0].Function.Name != "write" {
		t.Fatalf("final=%q why=%q calls=%+v", final, why, calls)
	}
	if final != "前文\n\n后文" {
		t.Errorf("final text = %q, want %q", final, "前文\n\n后文")
	}
	var args struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &args); err != nil {
		t.Fatalf("invalid args JSON: %v (%s)", err, calls[0].Function.Arguments)
	}
	if args.Content != inner {
		t.Errorf("content = %q, want %q", args.Content, inner)
	}
	for _, chunks := range [][]string{{full}, chars(full)} {
		streamed := feed(t, chunks)
		if strings.Contains(streamed, "Example") || strings.Contains(streamed, "Done.") {
			t.Errorf("streaming leaked tool body: %q", streamed)
		}
		if got := strings.TrimSpace(streamed + remainingOf(final, streamed)); got != final {
			t.Errorf("streamed + remaining = %q, want %q", got, final)
		}
	}
}
