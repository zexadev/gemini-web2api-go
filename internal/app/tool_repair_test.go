package app

import (
	"encoding/json"
	"strings"
	"testing"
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
	} {
		if got := repairToolJSON(s); got != s {
			t.Errorf("repairToolJSON(%q) = %q", s, got)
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

func TestParseToolCallsXMLAndDeferExecuteUnwrap(t *testing.T) {
	clean, calls, why := parseToolCallsDiag("Let me check.\n<tool_call>\n{\"name\":\"DeferExecuteTool\",\"arguments\":{\"tool_name\":\"read_file\",\"arguments\":{\"path\":\"README.md\"}}}\n</tool_call>")
	if why != "" || len(calls) != 1 {
		t.Fatalf("why=%q calls=%v", why, calls)
	}
	if clean != "Let me check." || calls[0].Function.Name != "read_file" || calls[0].Function.Arguments != `{"path":"README.md"}` {
		t.Fatalf("clean=%q call=%+v", clean, calls[0].Function)
	}

	// Literal <tool_call> inside an existing ```tool_call string argument must not be rewritten.
	fenced := "```tool_call\n{\"name\":\"write_file\",\"arguments\":{\"content\":\"<tool_call>literal</tool_call>\"}}\n```"
	_, calls2, why2 := parseToolCallsDiag(fenced)
	if why2 != "" || len(calls2) != 1 {
		t.Fatalf("fenced literal XML mangled: why=%q calls=%+v", why2, calls2)
	}
	var parsedArgs map[string]string
	if err := json.Unmarshal([]byte(calls2[0].Function.Arguments), &parsedArgs); err != nil || parsedArgs["content"] != "<tool_call>literal</tool_call>" {
		t.Fatalf("fenced literal XML mangled: err=%v args=%q", err, calls2[0].Function.Arguments)
	}
}

func TestCompactToolDefsAndResearchToolStripping(t *testing.T) {
	tools := []map[string]interface{}{
		{"type": "function", "function": map[string]interface{}{"name": "google_search", "description": "upstream pseudo tool"}},
		{"type": "function", "function": map[string]interface{}{"name": "web_search_preview", "description": "openai pseudo tool"}},
		{"type": "function", "function": map[string]interface{}{"name": "mcp__brave__web_search", "description": "real MCP search", "parameters": map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"query": map[string]interface{}{"type": "string", "description": strings.Repeat("search query details ", 25)},
			},
			"required": []interface{}{"query"},
		}}},
	}
	for i := 0; i < 15; i++ {
		tools = append(tools, map[string]interface{}{
			"type": "function",
			"function": map[string]interface{}{
				"name":        "tool_" + string(rune('a'+i)),
				"description": strings.Repeat("verbose tool description boilerplate ", 10),
				"parameters": map[string]interface{}{
					"type":                 "object",
					"additionalProperties": false,
					"properties": map[string]interface{}{
						"mode":   map[string]interface{}{"type": "string", "enum": []interface{}{"fast", "deep"}, "description": strings.Repeat("mode docs ", 15)},
						"target": map[string]interface{}{"anyOf": []interface{}{map[string]interface{}{"type": "string"}, map[string]interface{}{"type": "integer"}, map[string]interface{}{"type": "null"}}},
						"opts": map[string]interface{}{
							"type": "object",
							"properties": map[string]interface{}{
								"recursive": map[string]interface{}{"type": "boolean"},
							},
							"required": []interface{}{"recursive"},
						},
					},
					"required": []interface{}{"mode"},
				},
			},
		})
	}
	prompt, _ := messagesToPrompt([]map[string]interface{}{{"role": "user", "content": "hi"}}, tools, "auto")
	if strings.Contains(prompt, `"google_search"`) || strings.Contains(prompt, `"web_search_preview"`) {
		t.Fatalf("expected upstream pseudo-tools to be stripped from prompt")
	}
	if !strings.Contains(prompt, `"mcp__brave__web_search"`) {
		t.Fatalf("expected namespaced MCP web_search tool to survive")
	}
	if !strings.Contains(prompt, "string[fast|deep]*") || !strings.Contains(prompt, "string|integer") || !strings.Contains(prompt, "{recursive*:boolean}") {
		t.Fatalf("compact schema missing expected type/enum/union/object markers:\n%s", prompt)
	}
	if len(prompt) > 12000 {
		t.Fatalf("expected compacted tool prompt under 12KB, got %d bytes", len(prompt))
	}
}
