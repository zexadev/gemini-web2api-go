package app

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func mcpCall(t *testing.T, method string, params any) map[string]interface{} {
	t.Helper()
	raw, _ := json.Marshal(params)
	resp := dispatchMCP(&rpcRequest{JSONRPC: "2.0", ID: json.RawMessage("1"), Method: method, Params: raw})
	if resp == nil || resp.Error != nil {
		t.Fatalf("%s: %+v", method, resp)
	}
	out, _ := json.Marshal(resp.Result)
	var m map[string]interface{}
	_ = json.Unmarshal(out, &m)
	return m
}

func TestMCPListsMediaTools(t *testing.T) {
	m := mcpCall(t, "tools/list", map[string]any{})
	var names []string
	for _, it := range m["tools"].([]interface{}) {
		names = append(names, it.(map[string]interface{})["name"].(string))
	}
	got := strings.Join(names, ",")
	if got != "web_search,generate_image,generate_music,create_video_task,get_video_status" {
		t.Fatalf("tools = %s", got)
	}
}

func TestMCPMediaToolNeedsPrompt(t *testing.T) {
	m := mcpCall(t, "tools/call", map[string]any{"name": "generate_image", "arguments": map[string]any{"prompt": "  "}})
	if m["isError"] != true {
		t.Fatalf("empty prompt should be a tool error: %v", m)
	}
}

// 产物按 mime 映射成 MCP 原生内容类型；没有对应类型的走 embedded resource。
func TestMCPMediaContent(t *testing.T) {
	cases := map[string]string{"image/png": "image", "audio/mpeg": "audio", "video/mp4": "resource"}
	for mime, want := range cases {
		c := mcpMediaContent(MediaArtifact{Mime: mime, Data: []byte("xyz")})
		if c["type"] != want {
			t.Errorf("%s -> %v, want %s", mime, c["type"], want)
		}
		switch want {
		case "resource":
			r := c["resource"].(map[string]interface{})
			if r["blob"] != "eHl6" || r["mimeType"] != mime {
				t.Errorf("resource = %v", r)
			}
		default:
			if c["data"] != "eHl6" || c["mimeType"] != mime {
				t.Errorf("%s content = %v", mime, c)
			}
		}
	}
}

func TestMCPVideoTools(t *testing.T) {
	m := mcpCall(t, "tools/call", map[string]any{"name": "create_video_task", "arguments": map[string]any{"prompt": "a fox", "size": "1:1"}})
	if m["isError"] != true {
		t.Fatalf("unsupported size should be a tool error: %v", m)
	}
	m = mcpCall(t, "tools/call", map[string]any{"name": "get_video_status", "arguments": map[string]any{"id": "video_nope"}})
	if m["isError"] != true {
		t.Fatalf("unknown id should be a tool error: %v", m)
	}

	putVideoJob(&videoJob{ID: "video_mcp1", Object: "video", Model: "gemini-video", Status: "completed",
		CreatedAt: time.Now().Unix(), mp4: []byte("mp4"), mime: "video/mp4"})
	// 不要视频时只回状态文本
	m = mcpCall(t, "tools/call", map[string]any{"name": "get_video_status", "arguments": map[string]any{"id": "video_mcp1"}})
	content := m["content"].([]interface{})
	if len(content) != 1 || !strings.Contains(content[0].(map[string]interface{})["text"].(string), `"status":"completed"`) {
		t.Fatalf("status only: %v", m)
	}
	// include_video=true 时附上 MP4
	m = mcpCall(t, "tools/call", map[string]any{"name": "get_video_status", "arguments": map[string]any{"id": "video_mcp1", "include_video": true}})
	content = m["content"].([]interface{})
	if len(content) != 2 || content[1].(map[string]interface{})["type"] != "resource" {
		t.Fatalf("with video: %v", m)
	}
}

func TestMCPToolAnnotationsAndMediaCompanionSchemas(t *testing.T) {
	m := mcpCall(t, "tools/list", map[string]any{})
	tools := m["tools"].([]interface{})
	wantReadOnly := map[string]bool{
		"web_search":        true,
		"generate_image":    false,
		"generate_music":    false,
		"create_video_task": false,
		"get_video_status":  true,
	}
	for _, raw := range tools {
		tool := raw.(map[string]interface{})
		name := tool["name"].(string)
		ann, ok := tool["annotations"].(map[string]interface{})
		if !ok {
			t.Fatalf("tool %s missing annotations", name)
		}
		if ann["readOnlyHint"] != wantReadOnly[name] || ann["destructiveHint"] != false {
			t.Errorf("tool %s annotations = %v", name, ann)
		}
		props := tool["inputSchema"].(map[string]interface{})["properties"].(map[string]interface{})
		if name == "generate_image" {
			if _, ok := props["aspect_ratio"]; !ok {
				t.Errorf("generate_image missing aspect_ratio property")
			}
			if _, ok := props["resolution"]; !ok {
				t.Errorf("generate_image missing resolution property")
			}
		}
		if name == "generate_music" {
			if _, ok := props["vocal_mode"]; !ok {
				t.Errorf("generate_music missing vocal_mode property")
			}
		}
	}
}

func TestApplyImageAndMusicCompanionWireSlots(t *testing.T) {
	imgMC := Models["gemini-image"]
	applyImageCompanion(&imgMC, imageCompanionOpts{Size: "1792x1024", Quality: "2K"})
	if len(imgMC.ToolOptions) != 2 || imgMC.ToolOptions[0] != 63 || imgMC.ToolOptions[1] != 81 {
		t.Fatalf("Image ToolOptions = %v, want [63 81]", imgMC.ToolOptions)
	}
	if len(imgMC.MediaCompanion) != 2 || imgMC.MediaCompanion[0] != nil {
		t.Fatalf("Image MediaCompanion = %v", imgMC.MediaCompanion)
	}
	imgSlot := imgMC.MediaCompanion[1].([]interface{})
	if len(imgSlot) != 5 || imgSlot[1] != "16:9" || imgSlot[4] != "2K" {
		t.Fatalf("Image MediaCompanion[1] = %v, want [nil 16:9 nil nil 2K]", imgSlot)
	}

	musMC := Models["gemini-music"]
	applyMusicCompanion(&musMC, musicCompanionOpts{VocalMode: "instrumental"})
	if len(musMC.ToolOptions) != 1 || musMC.ToolOptions[0] != 26 {
		t.Fatalf("Music ToolOptions = %v, want [26]", musMC.ToolOptions)
	}
	if len(musMC.MediaCompanion) != 3 || musMC.MediaCompanion[2].([]interface{})[1] != 1 {
		t.Fatalf("Music MediaCompanion = %v, want [nil nil [nil 1]]", musMC.MediaCompanion)
	}
}
