package app

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"
)

// TOTP (RFC 6238, SHA-1, 30s period, 6 digits) for optional admin 2FA.
func decodeTOTPSecret(secret string) ([]byte, error) {
	s := strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(strings.TrimSpace(secret)))
	if pad := len(s) % 8; pad != 0 {
		s += strings.Repeat("=", 8-pad)
	}
	return base32.StdEncoding.DecodeString(s)
}

func generateTOTPSecret() string {
	b := make([]byte, 20)
	_, _ = rand.Read(b)
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b)
}

func totpCode(secret string, at time.Time) (string, error) {
	key, err := decodeTOTPSecret(secret)
	if err != nil || len(key) == 0 {
		return "", fmt.Errorf("invalid TOTP secret")
	}
	counter := uint64(at.Unix() / 30)
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)
	mac := hmac.New(sha1.New, key)
	mac.Write(msg[:])
	sum := mac.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	bin := (binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff) % 1000000
	return fmt.Sprintf("%06d", bin), nil
}

func verifyTOTP(secret, code string, now time.Time) bool {
	code = strings.TrimSpace(code)
	if len(code) != 6 {
		return false
	}
	for _, delta := range []int64{-1, 0, 1} {
		want, err := totpCode(secret, time.Unix(now.Unix()+delta*30, 0))
		if err == nil && subtle.ConstantTimeCompare([]byte(code), []byte(want)) == 1 {
			return true
		}
	}
	return false
}

func runTOTPCommand(args []string) {
	fs := flag.NewFlagSet("totp", flag.ContinueOnError)
	secret := fs.String("secret", "", "existing base32 TOTP secret (default: generate a new one)")
	if err := fs.Parse(args); err != nil {
		return
	}
	sec := strings.TrimSpace(*secret)
	if sec == "" {
		sec = generateTOTPSecret()
	}
	code, err := totpCode(sec, time.Now())
	if err != nil {
		fmt.Fprintln(os.Stderr, "totp:", err)
		return
	}
	fmt.Printf("secret: %s\ncurrent code: %s\notpauth: otpauth://totp/gemini-web2api?secret=%s&issuer=gemini-web2api\n", sec, code, sec)
}
