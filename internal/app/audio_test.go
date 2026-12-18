package app

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	ws "golang.org/x/net/websocket"
)

func pcmSamples(n int, amplitude int16) []byte {
	out := make([]byte, n*2)
	for i := 0; i < n; i++ {
		binary.LittleEndian.PutUint16(out[i*2:], uint16(amplitude))
	}
	return out
}

func multipartAudio(t *testing.T, fields map[string]string, filename, contentType string, data []byte) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	part, err := mw.CreateFormFile("file", filename)
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "" {
		// CreateFormFile sets application/octet-stream; overwrite the header by building manually.
		buf.Reset()
		mw = multipart.NewWriter(&buf)
		for k, v := range fields {
			_ = mw.WriteField(k, v)
		}
		h := make(map[string][]string)
		h["Content-Disposition"] = []string{`form-data; name="file"; filename="` + filename + `"`}
		if contentType != "" {
			h["Content-Type"] = []string{contentType}
		}
		part, err = mw.CreatePart(h)
		if err != nil {
			t.Fatal(err)
		}
	}
	_, _ = part.Write(data)
	_ = mw.Close()
	return &buf, mw.FormDataContentType()
}

func TestAudioTranscriptionHandler(t *testing.T) {
	old := audioTranscribeCall
	var gotModel, gotTask, gotLanguage, gotFormat string
	var gotUpload pendingUpload
	audioTranscribeCall = func(model, task, language, prompt, responseFormat string, upload pendingUpload) (string, *StreamResult, error) {
		gotModel, gotTask, gotLanguage, gotFormat, gotUpload = model, task, language, responseFormat, upload
		return "hello world", nil, nil
	}
	t.Cleanup(func() { audioTranscribeCall = old })

	wav := pcm16WAV(pcmSamples(16000, 1000), 16000)
	body, ctype := multipartAudio(t, map[string]string{
		"model": "whisper-1", "language": "en", "response_format": "json",
	}, "clip.wav", "audio/wav", wav)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/audio/transcriptions", body)
	req.Header.Set("Content-Type", ctype)
	handleAudioTranscriptions(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var out map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out["text"] != "hello world" {
		t.Fatalf("response=%s err=%v", rec.Body.String(), err)
	}
	if gotTask != "transcribe" || gotModel != "whisper-1" || gotLanguage != "en" || gotFormat != "json" {
		t.Errorf("captured model=%q task=%q lang=%q fmt=%q", gotModel, gotTask, gotLanguage, gotFormat)
	}
	if gotUpload.Kind != 4 || gotUpload.Mime != "audio/wav" || len(gotUpload.Data) != len(wav) {
		t.Errorf("upload=%+v", gotUpload)
	}
}

func TestAudioTranslationTextAndVerbose(t *testing.T) {
	old := audioTranscribeCall
	taskSeen := ""
	audioTranscribeCall = func(model, task, language, prompt, responseFormat string, upload pendingUpload) (string, *StreamResult, error) {
		taskSeen = task
		return "translated text", nil, nil
	}
	t.Cleanup(func() { audioTranscribeCall = old })

	wav := pcm16WAV(pcmSamples(16000, 1000), 16000)
	body, ctype := multipartAudio(t, map[string]string{"response_format": "text"}, "clip.wav", "audio/wav", wav)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/audio/translations", body)
	req.Header.Set("Content-Type", ctype)
	handleAudioTranslations(rec, req)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "translated text" {
		t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
	}
	if taskSeen != "translate" {
		t.Errorf("task=%q", taskSeen)
	}

	body, ctype = multipartAudio(t, map[string]string{"response_format": "verbose_json", "language": "fr"}, "clip.wav", "audio/wav", wav)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/v1/audio/transcriptions", body)
	req.Header.Set("Content-Type", ctype)
	handleAudioTranscriptions(rec, req)
	var v struct {
		Task, Language string
		Duration       float64
		Text           string
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil || v.Task != "transcribe" || v.Language != "fr" || v.Text != "translated text" || v.Duration != 1 {
		t.Fatalf("verbose response=%s err=%v", rec.Body.String(), err)
	}
}

func TestAudioRejectsNonAudio(t *testing.T) {
	body, ctype := multipartAudio(t, nil, "note.txt", "text/plain", []byte("hello"))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/audio/transcriptions", body)
	req.Header.Set("Content-Type", ctype)
	handleAudioTranscriptions(rec, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "audio") {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestPCMSegmenterVADAndFlush(t *testing.T) {
	seg := newPCMSegmenter(audioStreamConfig{SampleRate: 16000, SilenceMs: 50, MaxSegmentMs: 5000, VADThreshold: 300})
	pcm := append(pcmSamples(1000, 5000), pcmSamples(1000, 0)...)
	out := seg.Push(pcm)
	if len(out) != 1 {
		t.Fatalf("segments=%d want 1", len(out))
	}
	if out[0].StartMs != 0 || out[0].EndMs != 62 || len(out[0].PCM) != 2*(1000+800) {
		t.Fatalf("segment = start=%d end=%d bytes=%d", out[0].StartMs, out[0].EndMs, len(out[0].PCM))
	}
	if seg.Flush() != nil {
		t.Fatal("flush after silence should be empty")
	}
	seg.Push(pcmSamples(500, 5000))
	cur := seg.Flush()
	if cur == nil || cur.StartMs != 125 || len(cur.PCM) != 1000 {
		t.Fatalf("flushed segment = %+v", cur)
	}
}

func TestAudioStreamWebSocket(t *testing.T) {
	old := audioTranscribeCall
	audioTranscribeCall = func(model, task, language, prompt, responseFormat string, upload pendingUpload) (string, *StreamResult, error) {
		if upload.Mime != "audio/wav" || len(upload.Data) < 44 {
			t.Errorf("bad segment upload: %+v", upload)
		}
		return "hello", nil, nil
	}
	t.Cleanup(func() { audioTranscribeCall = old })
	srv := httptest.NewServer(http.HandlerFunc(handleAudioTranscriptionStream))
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/"
	conn, err := ws.Dial(url, "", "http://localhost/")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))

	var ev map[string]interface{}
	if err := ws.JSON.Receive(conn, &ev); err != nil || ev["type"] != "session.created" {
		t.Fatalf("session.created = %v err=%v", ev, err)
	}
	if err := ws.JSON.Send(conn, map[string]interface{}{"type": "session.update", "silence_ms": 100}); err != nil {
		t.Fatal(err)
	}
	if err := ws.JSON.Receive(conn, &ev); err != nil || ev["type"] != "session.updated" {
		t.Fatalf("session.updated = %v err=%v", ev, err)
	}
	pcm := append(pcmSamples(1000, 5000), pcmSamples(2000, 0)...)
	if err := ws.JSON.Send(conn, map[string]interface{}{
		"type": "audio.chunk", "format": "pcm16", "data": base64.StdEncoding.EncodeToString(pcm),
	}); err != nil {
		t.Fatal(err)
	}
	if err := ws.JSON.Receive(conn, &ev); err != nil || ev["type"] != "transcript.segment" || ev["text"] != "hello" {
		t.Fatalf("transcript = %v err=%v", ev, err)
	}
	if err := ws.JSON.Send(conn, map[string]interface{}{"type": "audio.end"}); err != nil {
		t.Fatal(err)
	}
	if err := ws.JSON.Receive(conn, &ev); err != nil || ev["type"] != "session.done" || ev["text"] != "hello" {
		t.Fatalf("done = %v err=%v", ev, err)
	}
}
