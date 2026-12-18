package app

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"regexp"
	"strings"
	"time"
)

// OpenAI Images API (`/v1/images/generations`, `/v1/images/edits`).
// Uses the existing gemini-image media model and Gemini audio/image upload path.
// Multiple images per request are not supported upstream (n > 1 is rejected).

var imageGenerateCall = func(modelName, prompt string, images []pendingUpload) (string, *StreamResult, error) {
	_, mc, err := resolveImageModel(modelName)
	if err != nil {
		return "", nil, err
	}
	if !hasCookie() {
		return "", nil, fmt.Errorf("image generation needs a Google account cookie: add one in the admin panel (Cookie pool)")
	}
	text, _, res, err := callGemini(prompt, prompt, mc, nil, images, nil, nil)
	return text, res, err
}

func resolveImageModel(input string) (string, ModelConfig, error) {
	name := strings.TrimSpace(input)
	lower := strings.ToLower(name)
	if name == "" || lower == "gemini-image" ||
		strings.HasPrefix(lower, "dall-e") || strings.HasPrefix(lower, "gpt-image") ||
		lower == "image-1" || lower == "gpt-4o-image" {
		return resolveModel("gemini-image")
	}
	return resolveModel(name)
}

var imageDataURLRe = regexp.MustCompile(`data:image/[a-zA-Z0-9.+-]+;base64,[A-Za-z0-9+/=]+`)

func imageArtifacts(text string, res *StreamResult) []MediaArtifact {
	if res != nil && len(res.Artifacts) > 0 {
		return res.Artifacts
	}
	var out []MediaArtifact
	for _, m := range imageDataURLRe.FindAllString(text, -1) {
		comma := strings.IndexByte(m, ',')
		if comma < 0 {
			continue
		}
		meta := m[5:comma]
		if i := strings.IndexByte(meta, ';'); i > 0 {
			meta = meta[:i]
		}
		raw, err := base64.StdEncoding.DecodeString(m[comma+1:])
		if err != nil || len(raw) == 0 {
			continue
		}
		out = append(out, MediaArtifact{Mime: meta, Data: raw})
	}
	return out
}

func imageResponseData(arts []MediaArtifact, format, prompt string) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(arts))
	for _, a := range arts {
		b64 := base64.StdEncoding.EncodeToString(a.Data)
		if strings.EqualFold(format, "b64_json") {
			out = append(out, map[string]interface{}{"b64_json": b64, "revised_prompt": prompt})
		} else {
			out = append(out, map[string]interface{}{
				"url": "data:" + a.Mime + ";base64," + b64, "revised_prompt": prompt,
			})
		}
	}
	return out
}

func writeOpenAIImageError(w http.ResponseWriter, status int, typ, msg string) {
	writeJSON(w, status, map[string]interface{}{"error": map[string]string{"message": msg, "type": typ}})
}

func writeOpenAIImageCallError(w http.ResponseWriter, err error) {
	switch e := err.(type) {
	case *PromptTooLongError:
		writeOpenAIImageError(w, http.StatusBadRequest, "invalid_request_error", e.Error())
	case *RateLimitError:
		writeOpenAIImageError(w, http.StatusTooManyRequests, "rate_limit_error", e.Error())
	case *ModelDowngradedError:
		writeOpenAIImageError(w, http.StatusTooManyRequests, "rate_limit_error", e.Error())
	default:
		writeOpenAIImageError(w, http.StatusBadGateway, "api_error", "upstream error: "+err.Error())
	}
}

func handleImageGenerations(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		handleOptions(w, r)
		return
	}
	if r.Method != http.MethodPost {
		writeOpenAIImageError(w, http.StatusMethodNotAllowed, "invalid_request_error", "method not allowed")
		return
	}
	body, status, err := readAPIBody(w, r)
	if err != nil {
		writeOpenAIImageError(w, status, "invalid_request_error", err.Error())
		return
	}
	var req map[string]interface{}
	if err := json.Unmarshal(body, &req); err != nil {
		writeOpenAIImageError(w, http.StatusBadRequest, "invalid_request_error", "invalid JSON")
		return
	}
	prompt := strings.TrimSpace(getStr(req, "prompt"))
	if prompt == "" {
		writeOpenAIImageError(w, http.StatusBadRequest, "invalid_request_error", "prompt is required")
		return
	}
	if n, ok := req["n"].(float64); ok && n > 1 {
		writeOpenAIImageError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("n=%d not supported: upstream returns one image", int(n)))
		return
	}
	modelName := getStr(req, "model")
	format := getStr(req, "response_format")
	if format == "" {
		format = "url"
	}
	text, res, err := imageGenerateCall(modelName, "Generate an image: "+prompt, nil)
	if err != nil {
		writeOpenAIImageCallError(w, err)
		return
	}
	arts := imageArtifacts(text, res)
	if len(arts) == 0 {
		if text != "" {
			writeOpenAIImageError(w, http.StatusBadGateway, "api_error", "no image generated; upstream replied: "+text)
		} else {
			writeOpenAIImageError(w, http.StatusBadGateway, "api_error", "no image generated")
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"created": time.Now().Unix(), "data": imageResponseData(arts, format, prompt),
	})
}

func handleImageEdits(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		handleOptions(w, r)
		return
	}
	if r.Method != http.MethodPost {
		writeOpenAIImageError(w, http.StatusMethodNotAllowed, "invalid_request_error", "method not allowed")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		writeOpenAIImageError(w, http.StatusBadRequest, "invalid_request_error", "invalid multipart form: "+err.Error())
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	prompt := strings.TrimSpace(r.FormValue("prompt"))
	if prompt == "" {
		writeOpenAIImageError(w, http.StatusBadRequest, "invalid_request_error", "prompt is required")
		return
	}
	files := append(append([]*multipart.FileHeader{}, r.MultipartForm.File["image"]...), r.MultipartForm.File["image[]"]...)
	if len(files) == 0 {
		writeOpenAIImageError(w, http.StatusBadRequest, "invalid_request_error", "image is required")
		return
	}
	if len(files) > maxAttachmentFiles {
		writeOpenAIImageError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("at most %d image references are supported", maxAttachmentFiles))
		return
	}
	var images []pendingUpload
	for i, hdr := range files {
		f, err := hdr.Open()
		if err != nil {
			writeOpenAIImageError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("image %d: %v", i+1, err))
			return
		}
		data, err := io.ReadAll(io.LimitReader(f, maxImageBytes+1))
		f.Close()
		if err != nil {
			writeOpenAIImageError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("image %d: %v", i+1, err))
			return
		}
		if len(data) == 0 || len(data) > maxImageBytes {
			writeOpenAIImageError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("image %d: expected 1..%d bytes", i+1, maxImageBytes))
			return
		}
		mt, err := resolveFileMIME(hdr.Filename, strings.TrimSpace(hdr.Header.Get("Content-Type")), data)
		if err != nil || !strings.HasPrefix(mt, "image/") {
			writeOpenAIImageError(w, http.StatusBadRequest, "invalid_request_error", fmt.Sprintf("image %d is not an image", i+1))
			return
		}
		name := strings.TrimSpace(hdr.Filename)
		if name == "" {
			name = fmt.Sprintf("reference%d%s", i+1, inlineFileName(mt))
		}
		images = append(images, pendingUpload{Data: data, Name: name, Mime: mt, Kind: 1})
	}
	modelName := r.FormValue("model")
	format := strings.ToLower(strings.TrimSpace(r.FormValue("response_format")))
	if format == "" {
		format = "url"
	}
	text, res, err := imageGenerateCall(modelName, "Edit or restyle the provided image(s): "+prompt, images)
	if err != nil {
		writeOpenAIImageCallError(w, err)
		return
	}
	arts := imageArtifacts(text, res)
	if len(arts) == 0 {
		writeOpenAIImageError(w, http.StatusBadGateway, "api_error", "no image generated")
		return
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"created": time.Now().Unix(), "data": imageResponseData(arts, format, prompt),
	})
}
