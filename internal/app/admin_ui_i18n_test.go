package app

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"
)

func findHeadlessBrowser() string {
	if p := os.Getenv("CHROME_BIN"); p != "" {
		return p
	}
	candidates := []string{
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		"/Applications/Chromium.app/Contents/MacOS/Chromium",
	}
	for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
		if p, err := exec.LookPath(name); err == nil {
			candidates = append(candidates, p)
		}
	}
	for _, p := range candidates {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

// Headless UI smoke test: the admin page must pick English for en-US systems
// and Simplified Chinese for zh-CN systems when no language preference is saved.
func TestAdminUISystemLanguage(t *testing.T) {
	browser := findHeadlessBrowser()
	if browser == "" {
		t.Skip("no Chrome/Chromium found for headless admin UI smoke test")
	}
	srv := httptest.NewServer(http.HandlerFunc(handleAdminUI))
	defer srv.Close()

	stripScript := regexp.MustCompile(`(?s)<script\b[^>]*>.*?</script>`)
	stripStyle := regexp.MustCompile(`(?s)<style\b[^>]*>.*?</style>`)
	tokenInput := regexp.MustCompile(`(?s)<input\b[^>]*id="tokenInput"[^>]*>`)
	placeholder := regexp.MustCompile(`placeholder="([^"]*)"`)
	autoOpt := regexp.MustCompile(`<option value="auto">([^<]*)`)

	cases := []struct {
		lang        string
		wantHTML    string
		wantTitle   string
		wantPlace   string
		wantButton  string
		wantAutoOpt string
	}{
		{"en-US", "en", "gemini-web2api Admin Panel", "Admin Token", "Log in", "System default (English)"},
		{"zh-CN", "zh-CN", "gemini-web2api 管理面板", "管理员 Token", "登录", "跟随系统（简体中文）"},
	}
	for _, tc := range cases {
		t.Run(tc.lang, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, browser,
				"--headless=new", "--disable-gpu", "--no-sandbox",
				"--user-data-dir="+t.TempDir(),
				"--lang="+tc.lang, "--accept-lang="+tc.lang,
				"--virtual-time-budget=3000", "--dump-dom",
				srv.URL+"/admin/",
			)
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			if err := cmd.Run(); err != nil {
				t.Fatalf("headless browser failed: %v\n%s", err, stderr.String())
			}
			dom := stripScript.ReplaceAllString(stdout.String(), "")
			dom = stripStyle.ReplaceAllString(dom, "")

			if !strings.Contains(dom, `<html lang="`+tc.wantHTML+`"`) {
				t.Errorf("expected <html lang=%q>", tc.wantHTML)
			}
			if !strings.Contains(dom, "<title>"+tc.wantTitle+"</title>") {
				t.Errorf("expected title %q", tc.wantTitle)
			}
			if !strings.Contains(dom, `data-lang-select`) {
				t.Errorf("expected language selector")
			}
			if m := tokenInput.FindString(dom); m == "" {
				t.Errorf("tokenInput not found in rendered DOM")
			} else if p := placeholder.FindStringSubmatch(m); len(p) < 2 || p[1] != tc.wantPlace {
				t.Errorf("expected placeholder %q, got %v", tc.wantPlace, p)
			}
			if !regexp.MustCompile(`<button\b[^>]*onclick="doLogin\(\)"[^>]*>\s*` + regexp.QuoteMeta(tc.wantButton) + `\s*</button>`).MatchString(dom) {
				t.Errorf("expected login button %q", tc.wantButton)
			}
			if m := autoOpt.FindStringSubmatch(dom); len(m) < 2 || m[1] != tc.wantAutoOpt {
				t.Errorf("expected auto option %q, got %v", tc.wantAutoOpt, m)
			}
			if !strings.Contains(dom, `value="en"`) || !strings.Contains(dom, `value="zh"`) {
				t.Errorf("expected en/zh options in language selector")
			}
		})
	}
}

func TestAdminUISecurityHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/", nil)
	handleAdminUI(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	for header, want := range map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "DENY",
		"Referrer-Policy":        "no-referrer",
		"Cache-Control":          "no-store",
	} {
		if got := rec.Header().Get(header); got != want {
			t.Errorf("%s = %q, want %q", header, got, want)
		}
	}
}
