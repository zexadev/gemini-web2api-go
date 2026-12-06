package app

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestResumableUploadPreservesMIMEAndBytes(t *testing.T) {
	const cookie = "SAPISID=mime-upload-test"
	const fileMIME = "application/pdf"
	data := []byte{'%', 'P', 'D', 'F', 0, 255}
	invalidateXSRF(cookie)
	t.Cleanup(func() { invalidateXSRF(cookie) })
	xsrfMu.Lock()
	xsrfCache[xsrfKey(cookie, 2)] = xsrfEntry{signedIn: true, token: "legacy-token:1234567890", pushID: "test-push", pctx: "test-pctx", fetched: time.Now()}
	xsrfMu.Unlock()
	calls := 0
	proxy := withUploadTransport(t, func(r *http.Request) (*http.Response, error) {
		calls++
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		headers := make(http.Header)
		body := "/contrib_service/ttl_1d/test-ref"
		switch calls {
		case 1:
			if r.Header.Get("X-Goog-Upload-Header-Content-Type") != fileMIME || r.Header.Get("X-Goog-Upload-Header-Content-Length") != "6" || string(raw) != "File name: opaque.data" {
				t.Error("start lost MIME, byte length or filename")
			}
			if r.Header.Get("Push-ID") != "test-push" || r.Header.Get("X-Client-Pctx") != "test-pctx" {
				t.Error("upload parameters missing")
			}
			headers.Set("X-Goog-Upload-Url", "https://push.clients6.google.com/upload/test-session")
		case 2:
			if r.URL.Path != "/upload/test-session" || r.Header.Get("Content-Type") != fileMIME || r.Header.Get("X-Goog-Upload-Command") != "upload, finalize" || !bytes.Equal(raw, data) {
				t.Error("finalize lost session, MIME or original bytes")
			}
		default:
			t.Fatal("unexpected extra upload request")
		}
		return &http.Response{StatusCode: 200, Header: headers, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
	})
	ref, err := uploadBytes(cookie, 2, proxy, data, "opaque.data", fileMIME)
	if err != nil || ref != "/contrib_service/ttl_1d/test-ref" || calls != 2 {
		t.Fatalf("upload failed: calls=%d err=%v", calls, err)
	}
}
