package app

import (
	"os"
	"runtime"
	"strings"
	"testing"
)

func TestChromeBrowserPathsAndKeychainServices(t *testing.T) {
	if s := chromeSafeStorageService("chromium"); s != "Chromium Safe Storage" {
		t.Fatalf("chromium service = %q", s)
	}
	if s := chromeSafeStorageService("edge"); s != "Microsoft Edge Safe Storage" {
		t.Fatalf("edge service = %q", s)
	}
	if s := chromeSafeStorageService("brave"); s != "Brave Safe Storage" {
		t.Fatalf("brave service = %q", s)
	}
	if runtime.GOOS == "darwin" {
		if p := defaultChromeCookieDB("chromium", ""); !strings.Contains(p, "/Chromium/Default/Cookies") {
			t.Fatalf("chromium path = %q", p)
		}
		if p := defaultChromeCookieDB("chrome", ""); !strings.Contains(p, "/Google/Chrome/Default/Cookies") {
			t.Fatalf("chrome path = %q", p)
		}
	}
}

func TestChromeCookieDBNetworkFallbackAndDedupe(t *testing.T) {
	dir := t.TempDir()
	networkDir := dir + "/Network"
	if err := os.MkdirAll(networkDir, 0o700); err != nil {
		t.Fatal(err)
	}
	db := networkDir + "/Cookies"
	if err := os.WriteFile(db, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, ok := chromeCookieDBInProfile(dir); !ok || got != db {
		t.Fatalf("network fallback = %q ok=%v", got, ok)
	}
	dup := []importedCookie{
		{Name: "SID", Value: "a", Domain: ".google.com", Path: "/"},
		{Name: "SID", Value: "b", Domain: "google.com", Path: "/"},
		{Name: "OSID", Value: "o", Domain: "gemini.google.com", Path: "/"},
	}
	if got := dedupeImportedCookies(dup); len(got) != 2 {
		t.Fatalf("dedupe = %+v", got)
	}
}

func TestKeychainEnvOverrideAndSensitiveCookieFilter(t *testing.T) {
	t.Setenv("CHROME_SAFE_STORAGE_PASSWORD", "unit-test-password\n")
	key, err := chromeSafeStorageKey("chrome")
	if err != nil || len(key) != 16 {
		t.Fatalf("env key = %d bytes, err=%v", len(key), err)
	}
	for _, domain := range []string{"1password.com", "my.1password.com", ".bitwarden.com", "lastpass.com"} {
		if !isSensitiveCookieDomain(domain) {
			t.Fatalf("%s should be blocked", domain)
		}
	}
	for _, domain := range []string{"google.com", ".gemini.google.com", "not1password.com"} {
		if isSensitiveCookieDomain(domain) {
			t.Fatalf("%s should not be blocked", domain)
		}
	}
	in := []importedCookie{
		{Name: "SID", Value: "ok", Domain: ".google.com", Path: "/"},
		{Name: "secret", Value: "no", Domain: ".1password.com", Path: "/"},
		{Name: "YSC", Value: "no", Domain: ".youtube.com", Path: "/"},
	}
	if got := filterImportedCookies(in); len(got) != 1 || got[0].Name != "SID" {
		t.Fatalf("filtered = %+v", got)
	}
}
