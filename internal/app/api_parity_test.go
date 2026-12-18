package app

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestImageGenerations(t *testing.T) {
	old := imageGenerateCall
	var gotModel, gotPrompt string
	imageGenerateCall = func(modelName, prompt string, images []pendingUpload) (string, *StreamResult, error) {
		gotModel, gotPrompt = modelName, prompt
		return "", &StreamResult{Artifacts: []MediaArtifact{{Mime: "image/png", Data: []byte("pngdata")}}}, nil
	}
	t.Cleanup(func() { imageGenerateCall = old })

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"model":"gpt-image-1","prompt":"a cat","response_format":"b64_json"}`))
	handleImageGenerations(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out struct {
		Data []map[string]string `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Data) != 1 || out.Data[0]["b64_json"] == "" {
		t.Fatalf("response=%s err=%v", rec.Body.String(), err)
	}
	if gotModel != "gpt-image-1" || !strings.Contains(gotPrompt, "a cat") {
		t.Errorf("captured model=%q prompt=%q", gotModel, gotPrompt)
	}
}

func TestImageGenerationsRejectsN(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/images/generations", strings.NewReader(`{"prompt":"x","n":2}`))
	handleImageGenerations(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "n=2") {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestImageEditsMultipart(t *testing.T) {
	old := imageGenerateCall
	var gotImages []pendingUpload
	imageGenerateCall = func(modelName, prompt string, images []pendingUpload) (string, *StreamResult, error) {
		gotImages = images
		return "", &StreamResult{Artifacts: []MediaArtifact{{Mime: "image/png", Data: []byte("edited")}}}, nil
	}
	t.Cleanup(func() { imageGenerateCall = old })

	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("prompt", "make it blue")
	part, err := mw.CreateFormFile("image", "ref.png")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(part, "\x89PNG\r\n\x1a\nfake")
	_ = mw.Close()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/images/edits", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	handleImageEdits(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "data:image/png;base64") {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(gotImages) != 1 || gotImages[0].Kind != 1 || gotImages[0].Mime != "image/png" {
		t.Fatalf("images=%+v", gotImages)
	}
}

func TestAnthropicModelsAndSingleModel(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("anthropic-version", "2023-06-01")
	handleAnthropicModels(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"type":"model"`) || !strings.Contains(rec.Body.String(), `"has_more":false`) {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/v1/models/gemini-3.6-flash", nil)
	handleModelByID(rec, req, "gemini-3.6-flash")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"object":"model"`) {
		t.Fatalf("openai model get status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	req.Header.Set("x-api-key", "x")
	handleModelByID(rec, req, "gemini-3.6-flash")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"type":"model"`) {
		t.Fatalf("anthropic model get status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestDeveloperRoleAndResponseFormat(t *testing.T) {
	prompt := buildPrompt([]map[string]interface{}{
		{"role": "developer", "content": "Use British English."},
		{"role": "user", "content": "Hello"},
	}, nil, nil)
	if !strings.Contains(prompt, "[System instruction]: Use British English.") {
		t.Fatalf("developer role not mapped: %s", prompt)
	}
	msgs := []map[string]interface{}{{"role": "user", "content": "hi"}}
	out, err := applyResponseFormat(map[string]interface{}{
		"response_format": map[string]interface{}{"type": "json_object"},
	}, msgs)
	if err != nil || len(out) != 2 || !strings.Contains(getStr(out[0], "content"), "valid JSON") {
		t.Fatalf("json_object: out=%v err=%v", out, err)
	}
	schema := map[string]interface{}{"type": "json_schema", "json_schema": map[string]interface{}{
		"name": "answer", "schema": map[string]interface{}{"type": "object", "properties": map[string]interface{}{"ok": map[string]interface{}{"type": "boolean"}}},
	}}
	out, err = applyResponseFormat(map[string]interface{}{"response_format": schema}, []map[string]interface{}{{"role": "user", "content": "hi"}})
	if err != nil || !strings.Contains(getStr(out[0], "content"), `"ok"`) {
		t.Fatalf("json_schema: out=%v err=%v", out, err)
	}
}
