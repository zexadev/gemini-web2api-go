package app

import (
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
)

// OpenAI-compatible audio transcription / translation endpoints.
//
// Gemini web has no dedicated transcription endpoint, but uploaded audio is
// understood by the chat model. This reuses the exact same audio attachment and
// callGemini path as /v1/chat/completions, wrapping it in the OpenAI audio shape.

type audioUploadForm struct {
	upload         pendingUpload
	model          string
	language       string
	prompt         string
	responseFormat string
	durationSec    float64
}

func resolveAudioModel(input string) (string, ModelConfig, error) {
	name := strings.TrimSpace(input)
	if name == "" {
		name = rtCfg().DefaultModel
	}
	if _, _, err := resolveModel(name); err == nil {
		return resolveModel(name)
	}
	// Common OpenAI/Whisper model names: map them to the configured Gemini default.
	lower := strings.ToLower(name)
	alias := strings.HasPrefix(lower, "whisper") ||
		strings.HasPrefix(lower, "gpt-4o-transcribe") ||
		strings.HasPrefix(lower, "gpt-4o-mini-transcribe") ||
		strings.HasPrefix(lower, "gpt-4o-audio") ||
		strings.HasPrefix(lower, "tts-")
	if alias {
		return resolveModel(rtCfg().DefaultModel)
	}
	return resolveModel(name)
}

func audioPrompt(task, language, prompt, responseFormat string) string {
	var b strings.Builder
	b.WriteString("[System instruction]: You are an accurate audio transcription engine. ")
	if task == "translate" {
		b.WriteString("Translate the attached audio into English. ")
	} else {
		b.WriteString("Transcribe the attached audio verbatim. ")
	}
	if strings.TrimSpace(language) != "" {
		fmt.Fprintf(&b, "The audio is in language %q. ", strings.TrimSpace(language))
	}
	if strings.TrimSpace(prompt) != "" {
		fmt.Fprintf(&b, "Additional context supplied by the caller: %s. ", strings.TrimSpace(prompt))
	}
	switch strings.ToLower(strings.TrimSpace(responseFormat)) {
	case "srt":
		b.WriteString("Return only SRT subtitles with approximate timestamps. ")
	case "vtt":
		b.WriteString("Return only WebVTT subtitles with approximate timestamps. ")
	}
	b.WriteString("Return only the requested text, with no commentary and no markdown fences.")
	return b.String()
}

// audioTranscribeCall is replaceable in tests.
var audioTranscribeCall = func(model, task, language, prompt, responseFormat string, upload pendingUpload) (string, *StreamResult, error) {
	if !hasCookie() {
		return "", nil, fmt.Errorf("audio input needs a Google account cookie: add one in the admin panel (Cookie pool)")
	}
	_, mc, err := resolveAudioModel(model)
	if err != nil {
		return "", nil, err
	}
	fullPrompt := audioPrompt(task, language, prompt, responseFormat)
	text, _, res, err := callGemini(fullPrompt, fullPrompt, mc, nil, []pendingUpload{upload}, nil, nil)
	if err != nil {
		return "", res, err
	}
	return strings.TrimSpace(text), res, nil
}

func parseAudioUploadForm(w http.ResponseWriter, r *http.Request) (*audioUploadForm, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		return nil, fmt.Errorf("invalid multipart form: %w", err)
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		return nil, fmt.Errorf("missing file field")
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxFileBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read file: %w", err)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("file is empty")
	}
	if len(data) > maxFileBytes {
		return nil, fmt.Errorf("file exceeds the %d MiB limit", maxFileBytes>>20)
	}
	name := strings.TrimSpace(hdr.Filename)
	declared := strings.TrimSpace(hdr.Header.Get("Content-Type"))
	mt, err := resolveFileMIME(name, declared, data)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(mt, "audio/") {
		return nil, fmt.Errorf("file must be audio/* (got %s)", mt)
	}
	if name == "" {
		name = "audio" + inlineFileName(mt)
	}
	upload := pendingUpload{Data: data, Name: name, Mime: mt, Kind: 4}
	format := strings.ToLower(strings.TrimSpace(r.FormValue("response_format")))
	if format == "" {
		format = "json"
	}
	switch format {
	case "json", "text", "verbose_json", "srt", "vtt":
	default:
		return nil, fmt.Errorf("unsupported response_format %q", format)
	}
	if strings.EqualFold(strings.TrimSpace(r.FormValue("stream")), "true") {
		return nil, fmt.Errorf("stream=true is not supported on this endpoint; use GET /v1/audio/transcriptions/stream (WebSocket)")
	}
	return &audioUploadForm{
		upload:         upload,
		model:          r.FormValue("model"),
		language:       r.FormValue("language"),
		prompt:         r.FormValue("prompt"),
		responseFormat: format,
		durationSec:    audioDurationSeconds(mt, data),
	}, nil
}

func writeAudioError(w http.ResponseWriter, status int, typ, message string) {
	writeJSON(w, status, map[string]interface{}{
		"error": map[string]string{"message": message, "type": typ},
	})
}

func writeAudioCallError(w http.ResponseWriter, err error) {
	switch e := err.(type) {
	case *PromptTooLongError:
		writeAudioError(w, http.StatusBadRequest, "invalid_request_error", e.Error())
	case *RateLimitError:
		writeAudioError(w, http.StatusTooManyRequests, "rate_limit_error", e.Error())
	case *ModelDowngradedError:
		writeAudioError(w, http.StatusTooManyRequests, "rate_limit_error", e.Error())
	default:
		writeAudioError(w, http.StatusBadGateway, "api_error", "upstream error: "+err.Error())
	}
}

func handleAudioTranscriptions(w http.ResponseWriter, r *http.Request) {
	handleAudioTask(w, r, "transcribe")
}

func handleAudioTranslations(w http.ResponseWriter, r *http.Request) {
	handleAudioTask(w, r, "translate")
}

func handleAudioTask(w http.ResponseWriter, r *http.Request, task string) {
	if r.Method == http.MethodOptions {
		handleOptions(w, r)
		return
	}
	if r.Method != http.MethodPost {
		writeAudioError(w, http.StatusMethodNotAllowed, "invalid_request_error", "method not allowed")
		return
	}
	form, err := parseAudioUploadForm(w, r)
	if err != nil {
		writeAudioError(w, http.StatusBadRequest, "invalid_request_error", err.Error())
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	text, res, err := audioTranscribeCall(form.model, task, form.language, form.prompt, form.responseFormat, form.upload)
	if err != nil {
		recordRequest("audio."+task, form.model, audioPrompt(task, form.language, form.prompt, form.responseFormat), "", res, 502, err.Error(), false)
		writeAudioCallError(w, err)
		return
	}
	recordRequest("audio."+task, form.model, audioPrompt(task, form.language, form.prompt, form.responseFormat), text, res, 200, "", false)
	switch form.responseFormat {
	case "text", "srt", "vtt":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(text))
		if !strings.HasSuffix(text, "\n") {
			_, _ = w.Write([]byte("\n"))
		}
	case "verbose_json":
		lang := strings.TrimSpace(form.language)
		if lang == "" {
			lang = "unknown"
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"task": task, "language": lang, "duration": form.durationSec,
			"text": text, "segments": []interface{}{},
		})
	default:
		writeJSON(w, http.StatusOK, map[string]string{"text": text})
	}
}

// audioDurationSeconds reads the duration from a RIFF/WAVE header; returns 0 for
// other containers.
func audioDurationSeconds(mt string, data []byte) float64 {
	if !strings.Contains(strings.ToLower(mt), "wav") || len(data) < 44 {
		return 0
	}
	if string(data[:4]) != "RIFF" || string(data[8:12]) != "WAVE" {
		return 0
	}
	var byteRate uint32
	var dataSize uint32
	for off := 12; off+8 <= len(data); {
		id := string(data[off : off+4])
		size := int(binary.LittleEndian.Uint32(data[off+4 : off+8]))
		body := off + 8
		if id == "fmt " && size >= 12 && body+12 <= len(data) {
			byteRate = binary.LittleEndian.Uint32(data[body+8 : body+12])
		}
		if id == "data" {
			dataSize = uint32(size)
			break
		}
		next := body + size
		if size%2 == 1 {
			next++
		}
		if next <= off {
			break
		}
		off = next
	}
	if byteRate == 0 || dataSize == 0 {
		return 0
	}
	return math.Round(float64(dataSize)/float64(byteRate)*1000) / 1000
}

// pcm16WAV wraps raw mono PCM16 little-endian audio in a WAV container.
func pcm16WAV(pcm []byte, sampleRate int) []byte {
	if sampleRate <= 0 {
		sampleRate = 16000
	}
	out := make([]byte, 44+len(pcm))
	copy(out[0:4], "RIFF")
	binary.LittleEndian.PutUint32(out[4:8], uint32(36+len(pcm)))
	copy(out[8:12], "WAVE")
	copy(out[12:16], "fmt ")
	binary.LittleEndian.PutUint32(out[16:20], 16)
	binary.LittleEndian.PutUint16(out[20:22], 1) // PCM
	binary.LittleEndian.PutUint16(out[22:24], 1) // mono
	binary.LittleEndian.PutUint32(out[24:28], uint32(sampleRate))
	binary.LittleEndian.PutUint32(out[28:32], uint32(sampleRate*2))
	binary.LittleEndian.PutUint16(out[32:34], 2)
	binary.LittleEndian.PutUint16(out[34:36], 16)
	copy(out[36:40], "data")
	binary.LittleEndian.PutUint32(out[40:44], uint32(len(pcm)))
	copy(out[44:], pcm)
	return out
}
