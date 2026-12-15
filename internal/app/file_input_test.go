package app

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func documentPart(name, text string) map[string]interface{} {
	return map[string]interface{}{"type": "file", "file": map[string]interface{}{"filename": name, "file_data": base64.StdEncoding.EncodeToString([]byte(text))}}
}

func TestNativeDocumentPair(t *testing.T) {
	parts := []interface{}{map[string]interface{}{"type": "text", "text": "Read both files."}, documentPart("老师原文.txt", "Teacher source\r\n中文\n"), documentPart("template.md", "# Template\n**英文**\n")}
	messages := []map[string]interface{}{{"role": "user", "content": parts}}
	files, err := collectImages(messages, "")
	if err != nil || len(files) != 2 {
		t.Fatalf("files=%d err=%v", len(files), err)
	}
	for i, want := range []struct{ name, mime, text string }{{"老师原文.txt", "text/plain", "Teacher source\r\n中文\n"}, {"template.md", "text/markdown", "# Template\n**英文**\n"}} {
		got := files[i]
		if got.Name != want.name || got.Mime != want.mime || got.Kind != 3 || string(got.Data) != want.text {
			t.Fatalf("file %d changed: %#v", i, got)
		}
	}
	if got := contentToString(messages[0]["content"]); got != "Read both files." {
		t.Fatalf("file contents leaked into text prompt: %q", got)
	}
}

func TestResponsesPreservesNativeDocumentsAndMedia(t *testing.T) {
	part := map[string]interface{}{"type": "input_file", "filename": "source.txt", "file_data": "data:text/plain;base64," + base64.StdEncoding.EncodeToString([]byte("source bytes"))}
	req := map[string]interface{}{"input": []interface{}{map[string]interface{}{"role": "user", "content": []interface{}{map[string]interface{}{"type": "input_text", "text": "Read."}, part, map[string]interface{}{"type": "input_image", "image_url": "data:image/png;base64," + base64.StdEncoding.EncodeToString(tinyPNG)}}}}}
	messages := responsesToMessages(req)
	files, err := collectImages(messages, "")
	if err != nil || len(files) != 2 {
		t.Fatalf("files=%d err=%v", len(files), err)
	}
	if files[0].Name != "source.txt" || files[0].Kind != 3 || string(files[0].Data) != "source bytes" || files[1].Kind != 1 {
		t.Fatalf("attachments changed: %#v", files)
	}
	if got := contentToString(messages[0]["content"]); got != "Read." {
		t.Fatalf("prompt changed: %q", got)
	}
}

func TestNativeDocumentValidation(t *testing.T) {
	cases := []struct {
		name string
		part map[string]interface{}
	}{
		{"missing object", map[string]interface{}{"type": "file"}},
		{"missing data", map[string]interface{}{"type": "input_file", "filename": "x.txt"}},
		{"bad base64", map[string]interface{}{"type": "input_file", "filename": "x.txt", "file_data": "%%%"}},
		{"remote file", map[string]interface{}{"type": "input_file", "filename": "x.txt", "file_url": "https://example.org/x.txt"}},
		{"file id", map[string]interface{}{"type": "input_file", "filename": "x.txt", "file_id": "file-1"}},
		{"path", documentPart("../x.txt", "text")},
		{"control", documentPart("x\n.txt", "text")},
		{"empty", documentPart("x.txt", "")},
		{"invalid MIME", map[string]interface{}{"type": "input_file", "filename": "x.bin", "file_data": "data:not-a-mime;base64,YWJj"}},
		{"conflicting MIME", map[string]interface{}{"type": "input_file", "filename": "x.bin", "mime_type": "application/pdf", "file_data": "data:text/plain;base64,YWJj"}},
		{"unencoded data URL", map[string]interface{}{"type": "input_file", "filename": "x.txt", "file_data": "data:text/plain,hello"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := materializeDocument(tc.part, 1); err == nil {
				t.Fatal("invalid file silently accepted")
			}
		})
	}
}

func TestNativeBinaryAndTextFormatsPreserveBytes(t *testing.T) {
	data := []byte{'P', 'K', 3, 4, 0, 255, 254, 0, 10, 13}
	cases := []struct {
		name, mime string
		kind       int
	}{
		{"report.docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document", 3},
		{"recording.wav", "audio/wav", 4},
		{"photo.png", "image/png", 1},
		{"movie.mp4", "video/mp4", 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			encoded := base64.StdEncoding.EncodeToString(data)
			for _, input := range []string{encoded, "data:" + tc.mime + ";base64," + encoded, "data:application/octet-stream;base64," + encoded} {
				file, err := materializeDocument(map[string]interface{}{"type": "input_file", "filename": tc.name, "file_data": input}, 1)
				if err != nil {
					t.Fatal(err)
				}
				if file.Name != tc.name || file.Mime != tc.mime || file.Kind != tc.kind || !bytes.Equal(file.Data, data) {
					t.Fatalf("metadata or bytes changed: %#v", file)
				}
			}
		})
	}
	// Unknown extensions and non-UTF-8 text are forwarded without extraction.
	file, err := materializeDocument(documentPart("opaque.custom", string(data)), 1)
	if err != nil || !bytes.Equal(file.Data, data) {
		t.Fatalf("opaque file changed: %v", err)
	}
}

func TestMixedAttachmentLimits(t *testing.T) {
	var parts []interface{}
	for i := 0; i < maxAttachmentFiles; i++ {
		if i%2 == 0 {
			parts = append(parts, documentPart("report.pdf", "binary document"))
		} else {
			parts = append(parts, map[string]interface{}{"type": "image_url", "image_url": map[string]interface{}{"url": "data:image/png;base64," + base64.StdEncoding.EncodeToString(tinyPNG)}})
		}
	}
	if files, err := collectImages([]map[string]interface{}{{"content": parts}}, ""); err != nil || len(files) != 10 {
		t.Fatalf("mixed limit rejected valid count: files=%d err=%v", len(files), err)
	}
	// 最新一条消息自己超过 10 个：照旧报错。
	over := append(append([]interface{}{}, parts...), documentPart("extra.txt", "eleven"))
	if _, err := collectImages([]map[string]interface{}{{"content": over}}, ""); err == nil || !strings.Contains(err.Error(), "at most") {
		t.Fatalf("latest message bypassed count limit: %v", err)
	}
	// Stay within the existing per-video limit while exceeding the combined limit.
	large := base64.StdEncoding.EncodeToString(make([]byte, maxVideoBytes))
	video := map[string]interface{}{"type": "video_url", "video_url": map[string]interface{}{"url": "data:video/mp4;base64," + large}}
	if _, err := collectImages([]map[string]interface{}{{"content": []interface{}{video, video, documentPart("extra.txt", "one byte over")}}}, ""); err == nil || !strings.Contains(err.Error(), "total inline limit") {
		t.Fatalf("combined byte limit not enforced: %v", err)
	}
}

// #129：历史消息里的附件凑起来超上限时，从新往旧挑，丢最早的，不报错；
// 最新一条消息里的全收，返回顺序仍是出现顺序。
func TestHistoryAttachmentsKeepNewest(t *testing.T) {
	doc := func(name string) interface{} { return documentPart(name, "x") }
	t.Run("count", func(t *testing.T) {
		var messages []map[string]interface{}
		for i := 1; i <= 12; i++ { // 12 轮历史，每轮一个附件（像 agent 每次用工具看一张图）
			messages = append(messages, map[string]interface{}{"role": "tool", "content": []interface{}{doc(fmt.Sprintf("h%02d.txt", i))}})
		}
		messages = append(messages, map[string]interface{}{"role": "user", "content": []interface{}{doc("now1.txt"), doc("now2.txt")}})
		files, err := collectImages(messages, "")
		if err != nil || len(files) != maxAttachmentFiles {
			t.Fatalf("history over the cap should keep the newest %d: files=%d err=%v", maxAttachmentFiles, len(files), err)
		}
		var names []string
		for _, f := range files {
			names = append(names, f.Name)
		}
		want := "h05.txt h06.txt h07.txt h08.txt h09.txt h10.txt h11.txt h12.txt now1.txt now2.txt"
		if got := strings.Join(names, " "); got != want {
			t.Fatalf("kept %q, want %q", got, want)
		}
	})
	t.Run("bytes", func(t *testing.T) {
		// 历史里的大视频装不下就丢，最新消息里的照收（两个 30 MiB 合计超 50 MiB）。
		large := base64.StdEncoding.EncodeToString(make([]byte, 30<<20))
		video := map[string]interface{}{"type": "video_url", "video_url": map[string]interface{}{"url": "data:video/mp4;base64," + large}}
		files, err := collectImages([]map[string]interface{}{
			{"role": "user", "content": []interface{}{video}},
			{"role": "user", "content": []interface{}{doc("q.txt"), video}},
		}, "")
		if err != nil || len(files) != 2 || files[0].Name != "q.txt" || files[1].Kind != 2 {
			t.Fatalf("history bytes over the cap should drop the old video: files=%d err=%v", len(files), err)
		}
	})
}

func TestChatInputAudio(t *testing.T) {
	withPoolCookie(t)
	data := []byte{'R', 'I', 'F', 'F', 0, 255, 0}
	part := map[string]interface{}{"type": "input_audio", "input_audio": map[string]interface{}{"format": "wav", "data": base64.StdEncoding.EncodeToString(data)}}
	if err := rejectUnsupported(nil, []map[string]interface{}{{"content": []interface{}{part}}}); err != nil {
		t.Fatal(err)
	}
	files, err := collectImages([]map[string]interface{}{{"content": []interface{}{part}}}, "")
	if err != nil || len(files) != 1 || files[0].Mime != "audio/wav" || files[0].Kind != 4 || !bytes.Equal(files[0].Data, data) {
		t.Fatalf("audio changed or lost: %v", err)
	}
	for _, bad := range []interface{}{nil, map[string]interface{}{"format": "unknown", "data": "YWJj"}, map[string]interface{}{"format": "wav", "data": "%%"}} {
		if _, err := collectImages([]map[string]interface{}{{"content": []interface{}{map[string]interface{}{"type": "input_audio", "input_audio": bad}}}}, ""); err == nil {
			t.Fatal("malformed audio silently accepted")
		}
	}
}

func TestGeminiGenerateContentBinaryFile(t *testing.T) {
	withPoolCookie(t)
	data := []byte{0, 255, 10}
	for _, tc := range []struct {
		mime, displayName, wantName string
		kind                        int
	}{
		{"application/pdf", "source.pdf", "source.pdf", 3},
		{"audio/wav", "", "1_attachment.wav", 4},
	} {
		t.Run(tc.mime, func(t *testing.T) {
			seen := stubGeminiCall(t, "read the native file", nil, &StreamResult{}, nil)
			body, _ := json.Marshal(map[string]interface{}{"contents": []interface{}{map[string]interface{}{"role": "user", "parts": []interface{}{map[string]interface{}{"text": "Read."}, map[string]interface{}{"inlineData": map[string]interface{}{"mimeType": tc.mime, "displayName": tc.displayName, "data": base64.StdEncoding.EncodeToString(data)}}}}}})
			w := httptest.NewRecorder()
			handleGeminiModelItem(w, httptest.NewRequest("POST", "/v1beta/models/gemini-3.6-flash:generateContent", bytes.NewReader(body)))
			if w.Code != 200 || len(seen.images) != 1 {
				t.Fatalf("HTTP %d, files=%d", w.Code, len(seen.images))
			}
			file := seen.images[0]
			if file.Name != tc.wantName || file.Mime != tc.mime || file.Kind != tc.kind || !bytes.Equal(file.Data, data) || seen.prompt != "Read." {
				t.Fatalf("Gemini input lost metadata/bytes or changed the text prompt: %#v", file)
			}
		})
	}
}

func TestReadAPIBodyLimit(t *testing.T) {
	big := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(strings.Repeat("a", maxRequestBodyBytes+1)))
	if _, status, err := readAPIBody(httptest.NewRecorder(), big); err == nil || status != http.StatusRequestEntityTooLarge {
		t.Fatalf("超限应返回 413，实际 %d %v", status, err)
	}
	ok := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"a":1}`))
	if body, _, err := readAPIBody(httptest.NewRecorder(), ok); err != nil || string(body) != `{"a":1}` {
		t.Fatalf("正常请求体读错: %q %v", body, err)
	}
}

// #129：input_image 只给 file_id（OpenAI 文件接口里的文件）时我们取不到字节，
// 要报错，不能静默跳过；同时给了 image_url 的照常按 image_url 收。
func TestInputImageFileIDRejected(t *testing.T) {
	only := []map[string]interface{}{{"role": "user", "content": []interface{}{
		map[string]interface{}{"type": "input_text", "text": "what is this"},
		map[string]interface{}{"type": "input_image", "file_id": "file-abc"},
	}}}
	if files, err := collectImages(only, ""); err == nil || !strings.Contains(err.Error(), "file_id") {
		t.Fatalf("file_id image silently accepted: files=%d err=%v", len(files), err)
	}
	both := []map[string]interface{}{{"role": "user", "content": []interface{}{
		map[string]interface{}{"type": "input_image", "file_id": "file-abc", "image_url": "data:image/png;base64," + base64.StdEncoding.EncodeToString(tinyPNG)},
	}}}
	if files, err := collectImages(both, ""); err != nil || len(files) != 1 {
		t.Fatalf("image_url beside file_id rejected: files=%d err=%v", len(files), err)
	}
}
