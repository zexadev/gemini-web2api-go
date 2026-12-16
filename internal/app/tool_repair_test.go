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
