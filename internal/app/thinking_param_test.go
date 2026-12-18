package app

import (
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEffortThinking(t *testing.T) {
	for in, want := range map[string]thinkingChoice{
		"": thinkingAsModel, "medium": thinkingMid, "MEDIUM": thinkingMid, "auto": thinkingAsModel,
		"none": thinkingOff, "minimal": thinkingOff, "low": thinkingOff, " Low ": thinkingOff,
		"high": thinkingHigh, "xhigh": thinkingHigh, "HIGH": thinkingHigh,
	} {
		if got := effortThinking(in); got != want {
			t.Errorf("effortThinking(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestGeminiThinking(t *testing.T) {
	n := func(v int) *int { return &v }
	for _, tc := range []struct {
		level  string
		budget *int
		want   thinkingChoice
	}{
		{"", nil, thinkingAsModel},
		{"", n(-1), thinkingAsModel},
		{"", n(0), thinkingOff},
		{"", n(1024), thinkingHigh},
		{"HIGH", nil, thinkingHigh},
		{"low", n(4096), thinkingOff}, // thinkingLevel 优先
		{"MEDIUM", n(0), thinkingMid}, // medium 也是「有值」，不回落到 budget
	} {
		if got := geminiThinking(tc.level, tc.budget); got != tc.want {
			t.Errorf("geminiThinking(%q, %v) = %v, want %v", tc.level, tc.budget, got, tc.want)
		}
	}
}

// 池里没号：-thinking 要登录，换不过去就保持原样，不让请求失败。
func TestWithThinkingAnonymousKeepsModel(t *testing.T) {
	if hasCookie() {
		t.Skip("pool not empty")
	}
	mc := Models["gemini-3.6-flash"]
	if got := withThinking("gemini-3.6-flash", mc, thinkingHigh); got.Thinking {
		t.Fatal("anonymous request must stay on the plain model")
	}
}

func TestWithThinking(t *testing.T) {
	withPoolCookie(t)
	for _, tc := range []struct {
		name   string
		choice thinkingChoice
		want   string
	}{
		{"gemini-4-hydrogen", thinkingHigh, "gemini-4-hydrogen-thinking"},
		{"gemini-4-hydrogen", thinkingOff, "gemini-4-hydrogen"},
		{"gemini-4-hydrogen", thinkingAsModel, "gemini-4-hydrogen"},
		{"gemini-4-hydrogen-thinking", thinkingOff, "gemini-4-hydrogen"},
		{"gemini-4-hydrogen-thinking", thinkingHigh, "gemini-4-hydrogen-thinking"},
		{"gemini-4-hydrogen-thinking", thinkingAsModel, "gemini-4-hydrogen-thinking"},
		{"gemini-helium", thinkingHigh, "gemini-helium-thinking"},
		{"gemini-helium", thinkingMid, "gemini-helium-thinking-medium"},
		{"gemini-helium", thinkingOff, "gemini-helium"},
		{"gemini-helium-thinking-medium", thinkingHigh, "gemini-helium-thinking"},
		{"gemini-helium-thinking", thinkingOff, "gemini-helium"},
		{"gemini-4-argon-thinking-medium", thinkingHigh, "gemini-4-argon-thinking"},
		{"gemini-4-argon-thinking-medium", thinkingOff, "gemini-4-argon"},
		{"gemini-4-carbon", thinkingHigh, "gemini-4-carbon"}, // 没有 -thinking 版
		{"gemini-image", thinkingHigh, "gemini-image"},
	} {
		got := withThinking(tc.name, Models[tc.name], tc.choice)
		want := Models[tc.want]
		if got.HexID != want.HexID || got.Mode != want.Mode || got.Thinking != want.Thinking ||
			got.ThinkWire != want.ThinkWire || got.Tool != want.Tool || got.Upstream != want.Upstream {
			t.Errorf("%s %v: got %+v, want %s", tc.name, tc.choice, got, tc.want)
		}
	}
}

// 三个接口各自读对参数、读的位置对：发上游的那份 ModelConfig 带对思考档。
func TestThinkingParamReachesUpstream(t *testing.T) {
	withPoolCookie(t)
	var seen ModelConfig
	old := generateWithFiles
	t.Cleanup(func() { generateWithFiles = old })
	generateWithFiles = func(prompt, latest string, mc ModelConfig, pending []pendingUpload,
		onDelta, onReasoning func(string)) (*StreamResult, error) {
		seen = mc
		return &StreamResult{}, errors.New("stop")
	}
	for _, tc := range []struct {
		path, body string
		thinking   bool
		thinkWire  int
	}{
		{"/v1/chat/completions", `{"model":"gemini-4-hydrogen","reasoning_effort":"high","messages":[{"role":"user","content":"hi"}]}`, true, thinkingExtended},
		{"/v1/chat/completions", `{"model":"gemini-4-hydrogen","reasoning_effort":"medium","messages":[{"role":"user","content":"hi"}]}`, false, thinkingMedium},
		{"/v1/chat/completions", `{"model":"gemini-4-hydrogen-thinking","reasoning_effort":"low","messages":[{"role":"user","content":"hi"}]}`, false, thinkingNormal},
		{"/v1/chat/completions", `{"model":"gemini-helium","reasoning_effort":"high","messages":[{"role":"user","content":"hi"}]}`, true, thinkingExtended},
		{"/v1/chat/completions", `{"model":"gemini-helium","reasoning_effort":"medium","messages":[{"role":"user","content":"hi"}]}`, false, thinkingMedium},
		{"/v1/chat/completions", `{"model":"gemini-4-hydrogen","reasoning":{"effort":"high"},"messages":[{"role":"user","content":"hi"}]}`, false, thinkingNormal},
		{"/v1/responses", `{"model":"gemini-4-hydrogen","reasoning":{"effort":"high","summary":"auto"},"input":"hi"}`, true, thinkingExtended},
		{"/v1/responses", `{"model":"gemini-4-hydrogen-thinking","reasoning":{"effort":"low"},"input":"hi"}`, false, thinkingNormal},
		{"/v1/responses", `{"model":"gemini-4-hydrogen-thinking","reasoning":{"summary":"auto"},"input":"hi"}`, true, thinkingExtended},
		{"/v1/responses", `{"model":"gemini-helium","reasoning":{"effort":"high","summary":"auto"},"input":"hi"}`, true, thinkingExtended},
		{"/v1/responses", `{"model":"gemini-4-hydrogen","reasoning_effort":"high","input":"hi"}`, false, thinkingNormal},
	} {
		seen = ModelConfig{}
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", tc.path, strings.NewReader(tc.body))
		if tc.path == "/v1/responses" {
			handleResponses(w, r)
		} else {
			handleChatCompletions(w, r)
		}
		if seen.HexID != hexHydrogen4 {
			t.Fatalf("%s %s: request never reached upstream (status %d: %s)", tc.path, tc.body, w.Code, w.Body)
		}
		if seen.Thinking != tc.thinking {
			t.Errorf("%s %s: thinking=%v, want %v", tc.path, tc.body, seen.Thinking, tc.thinking)
		}
		if seen.thinkWire() != tc.thinkWire {
			t.Errorf("%s %s: thinkWire=%d, want %d", tc.path, tc.body, seen.thinkWire(), tc.thinkWire)
		}
	}

	for _, tc := range []struct {
		model, cfg string
		thinking   bool
	}{
		{"gemini-4-hydrogen", `{"thinkingLevel":"HIGH"}`, true},
		{"gemini-4-hydrogen", `{"thinkingBudget":2048}`, true},
		{"gemini-4-hydrogen-thinking", `{"thinkingBudget":0}`, false},
		{"gemini-4-hydrogen-thinking", `{"includeThoughts":true}`, true},
	} {
		got := stubGeminiCall(t, "ok", nil, &StreamResult{}, nil)
		body := `{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"thinkingConfig":` + tc.cfg + `}}`
		w := httptest.NewRecorder()
		handleGeminiModelItem(w, httptest.NewRequest("POST", "/v1beta/models/"+tc.model+":generateContent", strings.NewReader(body)))
		if w.Code != 200 {
			t.Fatalf("%s %s: status %d: %s", tc.model, tc.cfg, w.Code, w.Body)
		}
		if got.modelCfg.Thinking != tc.thinking {
			t.Errorf("gemini %s %s: thinking=%v, want %v", tc.model, tc.cfg, got.modelCfg.Thinking, tc.thinking)
		}
	}
}
