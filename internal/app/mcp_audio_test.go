package app

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestMCPTranscribeAudio(t *testing.T) {
	old := audioTranscribeCall
	audioTranscribeCall = func(model, task, language, prompt, responseFormat string, upload pendingUpload) (string, *StreamResult, error) {
		if upload.Kind != 4 || upload.Mime != "audio/wav" || len(upload.Data) == 0 {
			t.Errorf("bad upload: %+v", upload)
		}
		if language != "en" || task != "transcribe" {
			t.Errorf("task=%q language=%q", task, language)
		}
		return "spoken words", nil, nil
	}
	t.Cleanup(func() { audioTranscribeCall = old })

	audioB64 := base64.StdEncoding.EncodeToString(pcm16WAV(pcmSamples(100, 1000), 16000))
	m := mcpCall(t, "tools/call", map[string]any{
		"name": "transcribe_audio",
		"arguments": map[string]any{
			"audio_base64": audioB64, "mime_type": "audio/wav", "language": "en",
		},
	})
	content, _ := m["content"].([]interface{})
	if len(content) == 0 || !strings.Contains(content[0].(map[string]interface{})["text"].(string), "spoken words") {
		t.Fatalf("result = %v", m)
	}
	bad := mcpCall(t, "tools/call", map[string]any{"name": "transcribe_audio", "arguments": map[string]any{}})
	if bad["isError"] != true {
		t.Fatalf("missing audio should be a tool error: %v", bad)
	}
}
