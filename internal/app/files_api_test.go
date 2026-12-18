package app

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func uploadTestFile(t *testing.T, name, purpose, contentType string, data []byte) storedFile {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("purpose", purpose)
	h := make(map[string][]string)
	h["Content-Disposition"] = []string{`form-data; name="file"; filename="` + name + `"`}
	h["Content-Type"] = []string{contentType}
	part, err := mw.CreatePart(h)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write(data)
	_ = mw.Close()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/files", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	handleFilesAPI(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("upload status=%d body=%s", rec.Code, rec.Body.String())
	}
	var meta storedFile
	if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil {
		t.Fatal(err)
	}
	return meta
}

func TestFilesAPIStoreAndReference(t *testing.T) {
	t.Cleanup(func() {
		if files, _ := fileStoreList(); len(files) > 0 {
			for _, f := range files {
				_ = fileStoreDelete(f.ID)
			}
		}
	})
	payload := []byte("hello file bytes")
	meta := uploadTestFile(t, "note.txt", "assistants", "text/plain", payload)
	if !strings.HasPrefix(meta.ID, "file-") || meta.Bytes != int64(len(payload)) || meta.Purpose != "assistants" {
		t.Fatalf("meta=%+v", meta)
	}
	// GET metadata / content.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/files/"+meta.ID, nil)
	handleFileItem(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), meta.ID) {
		t.Fatalf("get meta status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/v1/files/"+meta.ID+"/content", nil)
	handleFileItem(rec, req)
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), payload) {
		t.Fatalf("get content status=%d body=%q", rec.Code, rec.Body.String())
	}
	// file_id resolves in attachment conversion.
	up, err := materializeDocument(map[string]interface{}{"type": "input_file", "file_id": meta.ID}, 1)
	if err != nil || string(up.Data) != string(payload) || up.Name != "note.txt" {
		t.Fatalf("materialize file_id: %+v err=%v", up, err)
	}
	// image file_id path.
	img := uploadTestFile(t, "pic.png", "vision", "image/png", []byte("\x89PNG\r\n\x1a\nfake"))
	up, err = loadInputAttachment(inputAttachment{msg: 0, part: map[string]interface{}{"type": "input_image", "file_id": img.ID}, typ: "input_image"}, "", 1)
	if err != nil || up.Kind != 1 || up.Mime != "image/png" {
		t.Fatalf("image file_id: %+v err=%v", up, err)
	}
	// list and delete.
	rec = httptest.NewRecorder()
	handleFilesAPI(rec, httptest.NewRequest(http.MethodGet, "/v1/files", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), meta.ID) {
		t.Fatalf("list status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/v1/files/"+meta.ID, nil)
	handleFileItem(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"deleted":true`) {
		t.Fatalf("delete status=%d body=%s", rec.Code, rec.Body.String())
	}
	if _, err := fileStoreGetMeta(meta.ID); err == nil {
		t.Fatal("deleted file still exists")
	}
}

func TestFilesRejectsMissingField(t *testing.T) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("purpose", "x")
	_ = mw.Close()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/files", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	handleFilesAPI(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	_ = io.Discard
}

func TestFilesTTLExpiry(t *testing.T) {
	t.Setenv("FILES_TTL_HOURS", "1")
	meta := uploadTestFile(t, "old.txt", "user_data", "text/plain", []byte("expire me"))
	// Rewrite metadata with an old timestamp.
	dir := fileStoreDir()
	p := filepath.Join(dir, meta.ID+".json")
	old, _ := os.ReadFile(p)
	var m storedFile
	_ = json.Unmarshal(old, &m)
	m.CreatedAt = time.Now().Add(-2 * time.Hour).Unix()
	b, _ := json.Marshal(m)
	_ = os.WriteFile(p, b, 0o600)
	if _, err := fileStoreGetMeta(meta.ID); err == nil {
		t.Fatal("expired file should not resolve")
	}
	if _, err := os.Stat(filepath.Join(dir, meta.ID+".bin")); err == nil {
		t.Fatal("expired file bytes still exist")
	}
}
