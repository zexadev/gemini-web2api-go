package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAnthropicRequestConversion(t *testing.T) {
	body := json.RawMessage(`{
		"model": "gemini-4-hydrogen",
		"system": [{"type":"text","text":"Be concise."}],
		"messages": [
			{"role":"user","content":[{"type":"text","text":"Look"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"YWJj"}}]},
			{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"read_file","input":{"path":"a.txt"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"text","text":"contents"}]}]}
		],
		"tools":[{"name":"read_file","description":"Read a file","input_schema":{"type":"object","properties":{"path":{"type":"string"}}}}],
		"tool_choice":{"type":"any"}
	}`)
	var req anthropicRequest
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatal(err)
	}
	oa, messages, err := anthropicToOpenAI(&req)
	if err != nil {
		t.Fatal(err)
	}
	if getStr(messages[0], "role") != "system" || getStr(messages[0], "content") != "Be concise." {
		t.Errorf("system message not mapped: %#v", messages[0])
	}
	if getStr(messages[1], "role") != "user" {
		t.Errorf("user message not mapped")
	}
	if getStr(messages[2], "role") != "assistant" {
		t.Errorf("assistant message not mapped")
	}
	calls, _ := messages[2]["tool_calls"].([]interface{})
	if len(calls) != 1 {
		t.Fatalf("tool_calls: %#v", messages[2]["tool_calls"])
	}
	if getStr(messages[3], "role") != "tool" || getStr(messages[3], "tool_call_id") != "toolu_1" {
		t.Errorf("tool result not mapped: %#v", messages[3])
	}
	if oa["tool_choice"] != "required" {
		t.Errorf("tool_choice = %#v", oa["tool_choice"])
	}
	tools, _ := oa["tools"].([]interface{})
	if len(tools) != 1 {
		t.Errorf("tools = %#v", oa["tools"])
	}
}

func TestAnthropicContent(t *testing.T) {
	content := anthropicContent("hello", []ToolCall{{
		ID: "toolu_2", Type: "function",
		Function: ToolCallFunction{Name: "read_file", Arguments: `{"path":"b.txt"}`},
	}}, "")
	if len(content) != 2 {
		t.Fatalf("content = %#v", content)
	}
	tool := content[1].(map[string]interface{})
	if tool["type"] != "tool_use" || tool["id"] != "toolu_2" {
		t.Errorf("tool block = %#v", tool)
	}
	input, _ := tool["input"].(map[string]interface{})
	if input["path"] != "b.txt" {
		t.Errorf("tool input = %#v", tool["input"])
	}
}

func TestAnthropicSSEEvents(t *testing.T) {
	rec := httptest.NewRecorder()
	s := newAnthropicSSE(rec, "msg_test", "gemini-test", 12)
	s.SendThinking("thinking ")
	s.SendText("hello")
	s.SendToolCalls([]ToolCall{{
		ID: "toolu_1", Type: "function",
		Function: ToolCallFunction{Name: "read_file", Arguments: `{"path":"x"}`},
	}})
	s.Finish("tool_use", 4)
	out := rec.Body.String()
	for _, want := range []string{
		"event: message_start", `"input_tokens":12`,
		"event: content_block_start", `"type":"thinking"`,
		`"type":"thinking_delta"`, `"type":"text_delta"`, `"type":"tool_use"`,
		`"type":"input_json_delta"`, `"partial_json":"{\"path\":\"x\"}"`,
		"event: message_delta", `"stop_reason":"tool_use"`, "event: message_stop",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("SSE missing %q\n%s", want, out)
		}
	}
}

func TestAnthropicInvalidJSON(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{`))
	handleAnthropicMessages(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid JSON") {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAnthropicCountTokens(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(`{
		"model":"gemini-3.6-flash",
		"messages":[{"role":"user","content":"Hello there"}]
	}`))
	handleAnthropicCountTokens(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out map[string]int
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["input_tokens"] <= 0 {
		t.Fatalf("input_tokens=%d", out["input_tokens"])
	}
}
