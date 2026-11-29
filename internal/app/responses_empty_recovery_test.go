package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
)

const emptyRecoveryRequest = `{
	"model":"gemini-3.5-flash-lite","stream":%t,
	"input":[
		{"role":"user","content":"Read the requested value."},
		{"type":"function_call","call_id":"observe","name":"desktop_observe","arguments":"{}"},
		{"type":"function_call_output","call_id":"observe","output":[{"type":"input_text","text":"Error: desktop observation unavailable."}]},
		{"type":"function_call","call_id":"screenshot","name":"desktop_screenshot","arguments":"{}"},
		{"type":"function_call_output","call_id":"screenshot","output":"Screenshot captured."},
		{"role":"user","content":"<system-reminder>\nCurrent runtime context.\n</system-reminder>"}
	],
	"tools":[{"type":"function","name":"desktop_observe"},{"type":"function","name":"desktop_screenshot"}]
}`

func TestResponsesEmptyToolReplyRecovery(t *testing.T) {
	for _, tc := range []struct {
		name       string
		stream     bool
		candidate  string
		wantCode   int
		wantEvent  string
		wantOutput string
	}{
		{name: "final text", stream: true, candidate: "The value is 42.", wantCode: 200, wantEvent: "response.completed", wantOutput: "The value is 42."},
		{name: "new call", stream: true, candidate: "```tool_call\n{\"name\":\"desktop_screenshot\",\"arguments\":{\"region\":\"other\"}}\n```",
			wantCode: 200, wantEvent: "response.completed", wantOutput: "event: response.function_call_arguments.done"},
		{name: "empty stream", stream: true, wantCode: 200, wantEvent: "response.failed", wantOutput: `"code":"upstream_empty_response"`},
		{name: "empty JSON", wantCode: 502, wantOutput: `"code":"upstream_empty_response"`},
		{name: "completed call repeat", stream: true, candidate: "```tool_call\n{\"name\":\"desktop_screenshot\",\"arguments\":{}}\n```",
			wantCode: 200, wantEvent: "response.failed", wantOutput: `"code":"tool_protocol_error"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetConversationTestState(t)
			rtMu.Lock()
			rtVal.MultiTurn = true
			rtMu.Unlock()
			empty := reasoningOnlyResponse(t)
			attempts := 0
			stubConversationTestTurn(t, func(prompt string, _ ModelConfig, state *convState) (*StreamResult, error) {
				attempts++
				switch attempts {
				case 1:
					if !strings.Contains(prompt, "[Tool result for desktop_observe]: Error: desktop observation unavailable.") || !strings.Contains(prompt, "Screenshot captured.") {
						t.Fatal("initial prompt must preserve both tool results")
					}
					state.cid, state.rid, state.turn = "prior-conversation", "rejected-reply", 1
					return &StreamResult{Raw: empty}, nil // No confirmed new head in the result.
				case 2:
					if state.turn != 0 || state.cid != "" || !strings.Contains(prompt, emptyToolReplyCorrection) ||
						!strings.Contains(prompt, "Error: desktop observation unavailable.") || !strings.Contains(prompt, "Screenshot captured.") {
						t.Fatal("recovery must rebuild the whole transcript and preserve tool results")
					}
					if tc.candidate == "" {
						return &StreamResult{Raw: empty}, nil
					}
					return &StreamResult{Raw: conversationTestRaw(t, tc.candidate)}, nil
				default:
					t.Fatal("only one regeneration is allowed")
					return nil, nil
				}
			})
			r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(fmt.Sprintf(emptyRecoveryRequest, tc.stream)))
			w := httptest.NewRecorder()
			handleResponses(w, r)
			body := w.Body.String()
			if attempts != 2 || w.Code != tc.wantCode || !strings.Contains(body, tc.wantOutput) || strings.Contains(body, "reasoning without a final reply") {
				t.Fatalf("attempts=%d status=%d body=%s", attempts, w.Code, body)
			}
			if tc.stream && (strings.Count(body, "event: "+tc.wantEvent+"\n") != 1 ||
				strings.Count(body, "event: response.completed\n")+strings.Count(body, "event: response.failed\n") != 1) {
				t.Fatalf("expected one terminal event %s, got %s", tc.wantEvent, body)
			}
			if tc.wantEvent == "response.failed" && strings.Contains(body, "event: response.output_item.added") {
				t.Fatalf("rejected candidate published an output item: %s", body)
			}
			if tc.name == "new call" {
				assertRecoveredFunctionCall(t, body)
			}
		})
	}
}

func assertRecoveredFunctionCall(t *testing.T, body string) {
	t.Helper()
	var itemID, callID string
	var argumentsDone, itemDone bool
	for _, line := range strings.Split(body, "\n") {
		payload, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		var event struct {
			Type   string            `json:"type"`
			Item   map[string]string `json:"item"`
			ItemID string            `json:"item_id"`
			CallID string            `json:"call_id"`
		}
		if err := json.Unmarshal([]byte(payload), &event); err != nil {
			t.Fatal(err)
		}
		switch event.Type {
		case "response.output_item.added":
			itemID, callID = event.Item["id"], event.Item["call_id"]
		case "response.function_call_arguments.done":
			argumentsDone = itemID != "" && callID != "" && event.ItemID == itemID && event.CallID == callID
		case "response.output_item.done":
			itemDone = argumentsDone && event.Item["id"] == itemID && event.Item["call_id"] == callID
		}
	}
	if !itemDone {
		t.Fatalf("recovered function call must preserve its IDs across ordered events: %s", body)
	}
}

func TestConversationEmptyRecoveryUsesOnlyConfirmedHead(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		cid, rid, rcid        string
		proxyID               int64
		continueFromCandidate bool
	}{
		{name: "confirmed", cid: "same-conversation", rid: "new-reply", rcid: "new-candidate", proxyID: 9, continueFromCandidate: true},
		{name: "stale reply ID", cid: "same-conversation", rid: "prior-reply", rcid: "new-candidate", proxyID: 9},
		{name: "changed conversation", cid: "other-conversation", rid: "new-reply", rcid: "new-candidate", proxyID: 9},
		{name: "missing logged-in candidate ID", cid: "same-conversation", rid: "new-reply", proxyID: 9},
		{name: "changed egress", cid: "same-conversation", rid: "new-reply", rcid: "new-candidate", proxyID: 22},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetConversationTestState(t)
			mc := Models["gemini-3.5-flash-lite"]
			tools := conversationTestTools()
			opt := conversationOptions{requestScope: "empty-test", recoverToolReply: context.Background(), responseID: "resp_test"}
			messages := []map[string]interface{}{
				{"role": "user", "content": "original request"},
				{"role": "assistant", "tool_calls": []interface{}{conversationTestCall("call_1", "read_file", `{}`)}},
				{"role": "tool", "tool_call_id": "call_1", "content": "result from the current step"},
			}
			keys := convPrefixKeys(messages, convScopeKey(mc, tools, "auto", opt.requestScope))
			convPut(keys[1], &convState{cid: "same-conversation", rid: "prior-reply", rcid: "prior-candidate", turn: 4, isLogin: true, accountID: 7, proxyID: 9})
			attempts := 0
			stubConversationTestTurn(t, func(prompt string, _ ModelConfig, state *convState) (*StreamResult, error) {
				attempts++
				if attempts == 1 {
					if state.turn != 4 || strings.Contains(prompt, "original request") || !strings.Contains(prompt, "result from the current step") {
						t.Fatal("first generation must use the incremental continuation")
					}
					state.cid, state.rid, state.rcid, state.turn = tc.cid, tc.rid, tc.rcid, 5
					return &StreamResult{Raw: reasoningOnlyResponse(t), ConvCID: tc.cid, ConvRID: tc.rid, ConvRCID: tc.rcid, AccountID: 7, ProxyID: tc.proxyID}, nil
				}
				if !strings.Contains(prompt, emptyToolReplyCorrection) || state.accountID != 7 || state.proxyID != 9 {
					t.Fatal("correction must preserve account and egress ownership")
				}
				if tc.continueFromCandidate {
					if !state.requireSameEgress || state.turn != 5 || state.rid != "new-reply" || strings.Contains(prompt, "result from the current step") {
						t.Fatal("confirmed candidate must get a short correction on its original egress")
					}
				} else if state.turn != 0 || state.cid != "" || state.rid != "" || !strings.Contains(prompt, "result from the current step") {
					t.Fatal("unconfirmed candidate must be replaced using the full history")
				}
				return &StreamResult{Raw: conversationTestRaw(t, "Recovered.")}, nil
			})
			text, _, _, err := callGeminiConv(messages, mc, tools, "auto", nil, nil, opt)
			if err != nil || attempts != 2 || text != "Recovered." {
				t.Fatalf("attempts=%d text=%q err=%v", attempts, text, err)
			}
		})
	}
}

func TestResponsesEmptyRecoveryHonorsCancellationAndRestrictions(t *testing.T) {
	withEarlierDenial := append(recoveryResultHistory("Error: user denied authorization"),
		map[string]interface{}{"role": "assistant", "tool_calls": []interface{}{conversationTestCall("call_other", "web_search", `{}`)}},
		map[string]interface{}{"role": "tool", "tool_call_id": "call_other", "content": "Success"})
	for _, tc := range []struct {
		name     string
		messages []map[string]interface{}
		cancel   bool
	}{
		{name: "canceled after first candidate", cancel: true},
		{name: "latest result failed", messages: recoveryResultHistory("Error: result unavailable")},
		{name: "earlier permission denial", messages: withEarlierDenial},
		{name: "explicit restriction", messages: []map[string]interface{}{{"role": "system", "content": "Do not use tools."}}},
		{name: "pending call", messages: recoveryResultHistory("result")[:2]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			attempts := 0
			_, _, _, err := generateToolReply(ctx, "prompt", tc.messages, recoveryTestTools(), "auto", nil, toolReplyOptions{responseID: "resp_test"},
				func(_ string, _ func(string), _ bool) (*StreamResult, error) {
					attempts++
					if tc.cancel {
						cancel()
					}
					return &StreamResult{Raw: reasoningOnlyResponse(t)}, nil
				})
			_, empty := err.(*upstreamEmptyResponseError)
			if attempts != 1 || empty == tc.cancel || (tc.cancel && err != context.Canceled) {
				t.Fatalf("attempts=%d err=%v", attempts, err)
			}
		})
	}
}

func TestResponsesToolReplyPreservesArtifactWithoutText(t *testing.T) {
	attempts := 0
	text, calls, _, err := generateToolReply(context.Background(), "draw a cat", nil, recoveryTestTools(), "auto", nil,
		toolReplyOptions{responseID: "resp_test"}, func(_ string, _ func(string), _ bool) (*StreamResult, error) {
			attempts++
			return &StreamResult{Raw: rejectedRaw, Artifacts: []MediaArtifact{{Mime: "image/png", Data: []byte("png")}}}, nil
		})
	if attempts != 1 || len(calls) != 0 || err != nil || !strings.Contains(text, "![image](data:image/png;base64,cG5n)") {
		t.Fatalf("attempts=%d text=%q calls=%v err=%v", attempts, text, calls, err)
	}
}
