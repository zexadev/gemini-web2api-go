package app

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func TestVersionNewer(t *testing.T) {
	cases := []struct {
		latest, current string
		want            bool
	}{
		{"4.37.0", "4.37.0", false},
		{"v4.38.0", "4.37.0", true},
		{"4.37.1", "4.37.0", true},
		{"4.37.0", "4.37.1", false},
		{"4.10.0", "4.9.9", true},
		{"5.0.0-rc1", "4.99.99", true},
		{"dev", "4.37.0", false},
	}
	for _, tc := range cases {
		if got := versionNewer(tc.latest, tc.current); got != tc.want {
			t.Errorf("versionNewer(%q, %q) = %v, want %v", tc.latest, tc.current, got, tc.want)
		}
	}
}

func TestVerifyChecksum(t *testing.T) {
	sum := strings.Repeat("a", 64)
	text := "# comment\n" + sum + "  gemini-web2api-go_v4.38.0_darwin_arm64\nbbb  *other\n"
	if err := verifyChecksum(text, "gemini-web2api-go_v4.38.0_darwin_arm64", sum); err != nil {
		t.Fatalf("valid checksum rejected: %v", err)
	}
	if err := verifyChecksum(text, "gemini-web2api-go_v4.38.0_darwin_arm64", strings.Repeat("c", 64)); err == nil {
		t.Fatal("checksum mismatch was accepted")
	}
	if err := verifyChecksum(text, "missing", sum); err == nil {
		t.Fatal("missing checksum was accepted")
	}
}

func TestUpdateAssetName(t *testing.T) {
	if got := updateAssetName("v4.38.0", "linux", "arm64"); got != "gemini-web2api-go_v4.38.0_linux_arm64" {
		t.Errorf("unexpected asset name %q", got)
	}
	if got := updateAssetName("v4.38.0", "windows", "amd64"); got != "gemini-web2api-go_v4.38.0_windows_amd64.exe" {
		t.Errorf("unexpected windows asset name %q", got)
	}
}

func TestPBKDF2SHA1Vector(t *testing.T) {
	got := hex.EncodeToString(pbkdf2SHA1([]byte("password"), []byte("salt"), 1, 20))
	want := "0c60c80f961f0e71f3a9b524af6012062fe037a6"
	if got != want {
		t.Fatalf("pbkdf2 = %s, want %s", got, want)
	}
}

func TestDecryptChromeCookie(t *testing.T) {
	key := []byte("0123456789abcdef")
	host := ".google.com"
	plain := "SID=secret-value"
	h := sha256.Sum256([]byte(host))
	raw := append(h[:], []byte(plain)...)
	pad := aes.BlockSize - len(raw)%aes.BlockSize
	raw = append(raw, []byte(strings.Repeat(string(rune(pad)), pad))...)
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	dst := make([]byte, len(raw))
	cipher.NewCBCEncrypter(block, []byte(strings.Repeat(" ", 16))).CryptBlocks(dst, raw)
	enc := append([]byte("v10"), dst...)
	got, err := decryptChromeCookie(host, enc, key, 24)
	if err != nil {
		t.Fatal(err)
	}
	if got != plain {
		t.Fatalf("decrypted %q, want %q", got, plain)
	}
}

func TestValidateImportedCookies(t *testing.T) {
	if err := validateImportedCookies([]importedCookie{{Name: "SID"}}); err == nil || !strings.Contains(err.Error(), "SAPISID") {
		t.Fatalf("expected missing-cookie error, got %v", err)
	}
	var all []importedCookie
	for _, name := range importRequiredCookieNames {
		all = append(all, importedCookie{Name: name, Value: "x", Domain: ".google.com", Path: "/"})
	}
	if err := validateImportedCookies(all); err != nil {
		t.Fatalf("complete set rejected: %v", err)
	}
}

func TestServiceRendering(t *testing.T) {
	plist := launchdPlistContent(serviceOptions{
		binary: "/opt/gw/bin", config: "/etc/gw/config.json",
		dataDir: "/var/lib/gw", label: "com.test.gw", system: true,
	})
	for _, want := range []string{"<string>com.test.gw</string>", "<string>/opt/gw/bin</string>", "KeepAlive", "/var/lib/gw/gemini-web2api.log"} {
		if !strings.Contains(plist, want) {
			t.Errorf("plist missing %q", want)
		}
	}
	unit := systemdUnitContent(serviceOptions{
		binary: "/usr/local/bin/gw", config: "/etc/gw/config.json",
		dataDir: "/var/lib/gw", name: "gemini-web2api", system: true, port: 8083,
	})
	for _, want := range []string{"ExecStart=/usr/local/bin/gw", "--port 8083", "Restart=always", "WantedBy=multi-user.target"} {
		if !strings.Contains(unit, want) {
			t.Errorf("systemd unit missing %q\n%s", want, unit)
		}
	}
}
