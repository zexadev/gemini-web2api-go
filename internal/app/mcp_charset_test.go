package app

import (
	"mime"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func assertJSONUTF8Header(t *testing.T, name string, h http.Header) {
	t.Helper()
	ct := h.Get("Content-Type")
	mediaType, params, err := mime.ParseMediaType(ct)
	if err != nil {
		t.Fatalf("%s: invalid Content-Type %q: %v", name, ct, err)
	}
	if mediaType != "application/json" {
		t.Errorf("%s: mediaType=%q want application/json", name, mediaType)
	}
	if !strings.EqualFold(params["charset"], "utf-8") {
		t.Errorf("%s: charset=%q want utf-8 (Content-Type=%q)", name, params["charset"], ct)
	}
}

func TestJSONCharsetAndMCPCORS(t *testing.T) {
	t.Run("writeJSON", func(t *testing.T) {
		rec := httptest.NewRecorder()
		writeJSON(rec, http.StatusOK, map[string]string{"msg": "台北天氣"})
		assertJSONUTF8Header(t, "writeJSON", rec.Header())
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
			t.Errorf("writeJSON: Access-Control-Allow-Origin=%q want *", got)
		}
	})

	t.Run("handleMCPHTTP valid request", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		rec := httptest.NewRecorder()
		handleMCPHTTP(rec, req)
		assertJSONUTF8Header(t, "handleMCPHTTP", rec.Header())
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
			t.Errorf("handleMCPHTTP: Access-Control-Allow-Origin=%q want *", got)
		}
	})

	t.Run("handleMCPHTTP parse error CORS and charset", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{invalid`))
		rec := httptest.NewRecorder()
		handleMCPHTTP(rec, req)
		assertJSONUTF8Header(t, "writeMCPHTTPError", rec.Header())
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
			t.Errorf("writeMCPHTTPError: Access-Control-Allow-Origin=%q want *", got)
		}
	})

	t.Run("geminiStream non-SSE JSON", func(t *testing.T) {
		rec := httptest.NewRecorder()
		s := &geminiStream{w: rec, sse: false}
		s.write(map[string]string{"text": "測試"})
		assertJSONUTF8Header(t, "geminiStream", rec.Header())
	})
}
