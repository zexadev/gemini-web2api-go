package app

import (
	"strings"
	"testing"
)

func TestGeminiPageURLForcesEnglish(t *testing.T) {
	if got := geminiPageURL(0); got != "https://gemini.google.com/app?hl=en" {
		t.Fatalf("default page URL = %q", got)
	}
	if got := geminiPageURL(2); got != "https://gemini.google.com/u/2/app?hl=en" {
		t.Fatalf("authuser page URL = %q", got)
	}
	if lang := appPageHeaders()["Accept-Language"]; !strings.HasPrefix(lang, "en") {
		t.Fatalf("page Accept-Language = %q", lang)
	}
}

// Gemini embeds tokens in a JSON blob. The surrounding page can be in any language;
// only the field names matter. Whitespace-tolerant matching also survives pretty-printed
// or proxy-rewritten responses.
func TestPageTokenRegexesAreLocaleAndWhitespaceTolerant(t *testing.T) {
	page := `<!doctype html><html lang="de"><body>Beliebige deutsche Seite
	{"SNlM0e" : "tok:1234567890", "qKIAYe" : "push-id-1234", "Ylro7b" : "pctx-1234", "cfb2h" : "boq_gemini-web-uiserver_20261007.01_p0", "d2zJAe" : "AIzaSyabcdefghijklmnopqrstuvwxyz1234567"}
	</body></html>`
	if got := snlm0eRe.FindStringSubmatch(page); len(got) < 2 || got[1] != "tok:1234567890" {
		t.Fatalf("SNlM0e = %#v", got)
	}
	if got := pushIDRe.FindStringSubmatch(page); len(got) < 2 || got[1] != "push-id-1234" {
		t.Fatalf("qKIAYe = %#v", got)
	}
	if got := pctxRe.FindStringSubmatch(page); len(got) < 2 || got[1] != "pctx-1234" {
		t.Fatalf("Ylro7b = %#v", got)
	}
	if got := cfb2hRe.FindStringSubmatch(page); len(got) < 2 || !strings.Contains(got[1], "boq_gemini") {
		t.Fatalf("cfb2h = %#v", got)
	}
	if got := wcKeyRe.FindStringSubmatch(page); len(got) < 2 || got[1] != "AIzaSyabcdefghijklmnopqrstuvwxyz1234567" {
		t.Fatalf("d2zJAe = %#v", got)
	}
}
