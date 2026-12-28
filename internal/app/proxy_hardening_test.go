package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestValidateProxyURLAndMasking(t *testing.T) {
	valid := []string{
		"http://127.0.0.1:8080",
		"https://proxy.example.com:8443",
		"socks5://user:pass@10.0.0.1:1080",
		"socks5h://[::1]:1080",
	}
	for _, u := range valid {
		if err := validateProxyURL(u); err != nil {
			t.Errorf("validateProxyURL(%q) unexpected error: %v", u, err)
		}
	}
	invalid := []string{
		"ftp://1.2.3.4:21",
		"http://bad host:8080",
		"http://1.2.3.4:99999",
		"http://user:pass@1.2.3.4:8080\n",
		"socks5://1.2.3.4:0",
	}
	for _, u := range invalid {
		if err := validateProxyURL(u); err == nil {
			t.Errorf("validateProxyURL(%q) expected error, got nil", u)
		}
	}
	masked := maskProxyURL("http://alice:s3cr3t@1.2.3.4:8080")
	if strings.Contains(masked, "s3cr3t") || !strings.Contains(masked, "alice:***@1.2.3.4:8080") {
		t.Fatalf("unexpected maskProxyURL output: %q", masked)
	}
	if !proxyHasCredentials("http://alice:s3cr3t@1.2.3.4:8080") {
		t.Fatal("proxyHasCredentials should be true")
	}
	redacted := redactProxySecrets("dial tcp proxy http://alice:s3cr3t@1.2.3.4:8080 refused")
	if strings.Contains(redacted, "s3cr3t") || !strings.Contains(redacted, "alice:***@1.2.3.4:8080") {
		t.Fatalf("unexpected redactProxySecrets output: %q", redacted)
	}
	// getStdlibClient must fail closed on invalid proxy URL instead of leaking direct IP.
	c := getStdlibClient("http://bad host:8080")
	req, _ := http.NewRequest("GET", "https://example.com", nil)
	if _, err := c.Do(req); err == nil {
		t.Fatal("expected fail-closed error from getStdlibClient with invalid proxy URL")
	}
}

func TestWeightedProxyIndicesAndSecondaryProxyRespectsFallbackDirect(t *testing.T) {
	pool := []Proxy{
		{ID: 1, Name: "p1", URL: "http://1.1.1.1:8080", Weight: 1},
		{ID: 2, Name: "p2", URL: "http://2.2.2.2:8080", Weight: 3},
	}
	indices := weightedProxyIndices(pool)
	if len(indices) != 4 {
		t.Fatalf("expected 4 weighted slots, got %d (%v)", len(indices), indices)
	}
	// When a pool exists with all proxies disabled and FallbackDirect is false,
	// resolveSecondaryProxy must refuse direct fallback.
	_ = getDB()
	rtMu.Lock()
	origRT := rtVal
	rtVal.FallbackDirect = false
	rtMu.Unlock()
	proxyMu.Lock()
	origCache := proxyCache
	proxyMu.Unlock()

	id, err := proxyCreate("p-disabled-test", "http://10.0.0.1:8080", 1)
	if err != nil {
		t.Fatalf("proxyCreate: %v", err)
	}
	t.Cleanup(func() {
		_ = proxyDelete(id)
		rtMu.Lock()
		rtVal = origRT
		rtMu.Unlock()
		proxyMu.Lock()
		proxyCache = origCache
		proxyMu.Unlock()
	})
	disabled := false
	if err := proxyUpdate(id, "", "", &disabled, nil); err != nil {
		t.Fatalf("proxyUpdate: %v", err)
	}
	if _, _, err := resolveSecondaryProxy(0); err == nil {
		t.Fatal("expected resolveSecondaryProxy to fail closed when pool exists and FallbackDirect=false")
	}
}

func TestAdminProxiesMaskCredentialsAndBulkImport(t *testing.T) {
	_ = getDB()
	var createdIDs []int64
	t.Cleanup(func() {
		for _, id := range createdIDs {
			_ = proxyDelete(id)
		}
		// Clean up any proxies created by bulk import.
		for _, p := range listProxies() {
			if p.Name == "us-1" || strings.HasPrefix(p.URL, "http://10.0.0.2:8080") {
				_ = proxyDelete(p.ID)
			}
		}
	})

	bulkBody := `{"lines":"us-1|http://u1:secretpass@10.0.0.1:8080|2\nhttp://10.0.0.2:8080\n# comment\ninvalid"}`
	req := httptest.NewRequest("POST", "/admin/api/proxies/bulk", strings.NewReader(bulkBody))
	rec := httptest.NewRecorder()
	handleAdminProxiesBulk(rec, req)
	if rec.Code != 200 {
		t.Fatalf("bulk status=%d body=%s", rec.Code, rec.Body.String())
	}
	var bulkResp struct {
		Created int      `json:"created"`
		Errors  []string `json:"errors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &bulkResp); err != nil {
		t.Fatalf("unmarshal bulk: %v", err)
	}
	if bulkResp.Created != 2 || len(bulkResp.Errors) != 1 {
		t.Fatalf("unexpected bulk result: %+v", bulkResp)
	}

	req2 := httptest.NewRequest("GET", "/admin/api/proxies", nil)
	rec2 := httptest.NewRecorder()
	handleAdminProxies(rec2, req2)
	if rec2.Code != 200 {
		t.Fatalf("list status=%d", rec2.Code)
	}
	if strings.Contains(rec2.Body.String(), "secretpass") {
		t.Fatalf("GET /admin/api/proxies leaked raw proxy password: %s", rec2.Body.String())
	}
}
