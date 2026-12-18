package app

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

type importedCookie struct {
	Name   string `json:"name"`
	Value  string `json:"value"`
	Domain string `json:"domain"`
	Path   string `json:"path"`
}

var importRequiredCookieNames = []string{
	"SID", "HSID", "SSID", "APISID", "SAPISID", "__Secure-1PSID",
}

func pbkdf2SHA1(password, salt []byte, iter, keyLen int) []byte {
	hashLen := sha1.Size
	numBlocks := (keyLen + hashLen - 1) / hashLen
	out := make([]byte, 0, numBlocks*hashLen)
	for block := 1; block <= numBlocks; block++ {
		mac := hmac.New(sha1.New, password)
		mac.Write(salt)
		mac.Write([]byte{byte(block >> 24), byte(block >> 16), byte(block >> 8), byte(block)})
		u := mac.Sum(nil)
		t := append([]byte(nil), u...)
		for i := 1; i < iter; i++ {
			mac.Reset()
			mac.Write(u)
			u = mac.Sum(nil)
			for j := range t {
				t[j] ^= u[j]
			}
		}
		out = append(out, t...)
	}
	return out[:keyLen]
}

func decryptChromeCookie(host string, enc, key []byte, schemaVersion int) (string, error) {
	if len(enc) < 3 || (string(enc[:3]) != "v10" && string(enc[:3]) != "v11") {
		return "", errors.New("unsupported chrome cookie encryption prefix")
	}
	ciphertext := enc[3:]
	if len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		return "", errors.New("invalid chrome ciphertext length")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	iv := bytes.Repeat([]byte{' '}, aes.BlockSize)
	dst := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(dst, ciphertext)
	pad := int(dst[len(dst)-1])
	if pad < 1 || pad > aes.BlockSize || pad > len(dst) {
		return "", errors.New("invalid chrome cookie padding (wrong key?)")
	}
	raw := dst[:len(dst)-pad]
	if schemaVersion >= 24 && len(raw) >= 32 {
		want := sha256.Sum256([]byte(host))
		if bytes.Equal(raw[:32], want[:]) {
			raw = raw[32:]
		}
	}
	return string(raw), nil
}

func chromeSafeStorageService(browser string) string {
	switch strings.ToLower(browser) {
	case "chromium":
		return "Chromium Safe Storage"
	case "edge":
		return "Microsoft Edge Safe Storage"
	case "brave":
		return "Brave Safe Storage"
	case "vivaldi":
		return "Vivaldi Safe Storage"
	case "opera":
		return "Opera Safe Storage"
	default:
		return "Chrome Safe Storage"
	}
}

func chromeSafeStorageKey(browser string) ([]byte, error) {
	if pw := strings.TrimRight(os.Getenv("CHROME_SAFE_STORAGE_PASSWORD"), "\r\n"); pw != "" {
		// Override for locked/custom keychains. Chrome on macOS derives with 1003
		// iterations; Linux/Windows use the single-iteration convention.
		if runtime.GOOS == "darwin" {
			return pbkdf2SHA1([]byte(pw), []byte("saltysalt"), 1003, 16), nil
		}
		return pbkdf2SHA1([]byte(pw), []byte("saltysalt"), 1, 16), nil
	}
	if runtime.GOOS == "darwin" {
		primary := chromeSafeStorageService(browser)
		services := []string{primary}
		if primary == "Chrome Safe Storage" {
			services = append(services, "Google Chrome Safe Storage")
		}
		var failures []string
		for _, svc := range services {
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			out, err := exec.CommandContext(ctx, "security", "find-generic-password", "-w", "-s", svc).Output()
			cancel()
			if err != nil {
				failures = append(failures, fmt.Sprintf("%s: %v", svc, err))
				continue
			}
			password := bytes.TrimRight(out, "\r\n")
			return pbkdf2SHA1(password, []byte("saltysalt"), 1003, 16), nil
		}
		return nil, fmt.Errorf("read browser safe-storage key from keychain failed (%s); unlock the login keychain and allow access, close/quit password-manager prompts, or set CHROME_SAFE_STORAGE_PASSWORD", strings.Join(failures, "; "))
	}
	return nil, errors.New("automatic Chromium-family cookie decryption is supported on macOS; use Firefox or pass the browser extension")
}

func chromeRootDir(browser string) string {
	home, _ := os.UserHomeDir()
	browser = strings.ToLower(strings.TrimSpace(browser))
	switch runtime.GOOS {
	case "darwin":
		support := filepath.Join(home, "Library", "Application Support")
		switch browser {
		case "chromium":
			return filepath.Join(support, "Chromium")
		case "edge":
			return filepath.Join(support, "Microsoft Edge")
		case "brave":
			return filepath.Join(support, "BraveSoftware", "Brave-Browser")
		case "vivaldi":
			return filepath.Join(support, "Vivaldi")
		case "opera":
			return filepath.Join(support, "com.operasoftware.Opera")
		default:
			return filepath.Join(support, "Google", "Chrome")
		}
	case "windows":
		base := os.Getenv("LOCALAPPDATA")
		switch browser {
		case "chromium":
			return filepath.Join(base, "Chromium", "User Data")
		case "edge":
			return filepath.Join(base, "Microsoft", "Edge", "User Data")
		case "brave":
			return filepath.Join(base, "BraveSoftware", "Brave-Browser", "User Data")
		case "vivaldi":
			return filepath.Join(base, "Vivaldi", "User Data")
		case "opera":
			return filepath.Join(base, "Opera Software", "Opera Stable")
		default:
			return filepath.Join(base, "Google", "Chrome", "User Data")
		}
	default:
		switch browser {
		case "chromium":
			return filepath.Join(home, ".config", "chromium")
		case "edge":
			return filepath.Join(home, ".config", "microsoft-edge")
		case "brave":
			return filepath.Join(home, ".config", "BraveSoftware", "Brave-Browser")
		case "vivaldi":
			return filepath.Join(home, ".config", "vivaldi")
		case "opera":
			return filepath.Join(home, ".config", "opera")
		default:
			return filepath.Join(home, ".config", "google-chrome")
		}
	}
}

func chromeCookieDBInProfile(profile string) (string, bool) {
	for _, rel := range []string{"Cookies", filepath.Join("Network", "Cookies")} {
		p := filepath.Join(profile, rel)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p, true
		}
	}
	return "", false
}

func defaultChromeCookieDB(browser, profile string) string {
	if profile != "" {
		if st, err := os.Stat(profile); err == nil && !st.IsDir() {
			return profile
		}
		if db, ok := chromeCookieDBInProfile(profile); ok {
			return db
		}
		return filepath.Join(profile, "Cookies")
	}
	root := chromeRootDir(browser)
	if db, ok := chromeCookieDBInProfile(filepath.Join(root, "Default")); ok {
		return db
	}
	return filepath.Join(root, "Default", "Cookies")
}

func chromeProfileCookieDBs(browser string) []string {
	root := chromeRootDir(browser)
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() || e.Name() == "Guest Profile" || e.Name() == "System Profile" {
			continue
		}
		if db, ok := chromeCookieDBInProfile(filepath.Join(root, e.Name())); ok {
			out = append(out, db)
		}
	}
	return out
}
func copySQLiteForRead(src string) (string, func(), error) {
	tmpDir, err := os.MkdirTemp("", "gw2a-cookies-")
	if err != nil {
		return "", nil, err
	}
	_ = os.Chmod(tmpDir, 0o700)
	cleanup := func() { _ = os.RemoveAll(tmpDir) }
	dest := filepath.Join(tmpDir, filepath.Base(src))
	if err := copyFileMode(src, dest, 0o600); err != nil {
		cleanup()
		return "", nil, err
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Stat(src + suffix); err == nil {
			_ = copyFileMode(src+suffix, dest+suffix, 0o600)
		}
	}
	return dest, cleanup, nil
}

func loadChromeCookies(browser, profile string) ([]importedCookie, error) {
	return loadChromeCookiesFromDB(browser, defaultChromeCookieDB(browser, profile))
}

func loadChromeCookiesFromDB(browser, dbPath string) ([]importedCookie, error) {
	if _, err := os.Stat(dbPath); err != nil {
		return nil, fmt.Errorf("%s cookie database not found: %s", browser, dbPath)
	}
	key, err := chromeSafeStorageKey(browser)
	if err != nil {
		return nil, err
	}
	tmpDB, cleanup, err := copySQLiteForRead(dbPath)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	db, err := sql.Open("sqlite", "file:"+tmpDB+"?mode=ro")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	version := 0
	var versionStr string
	if err := db.QueryRow(`SELECT value FROM meta WHERE key='version'`).Scan(&versionStr); err == nil {
		_, _ = fmt.Sscanf(strings.TrimSpace(versionStr), "%d", &version)
	}
	rows, err := db.Query(`SELECT host_key, name, value, path, encrypted_value FROM cookies
		WHERE host_key IN ('.google.com', '.gemini.google.com', 'gemini.google.com')`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cookies []importedCookie
	for rows.Next() {
		var host, name, value, path string
		var enc []byte
		if err := rows.Scan(&host, &name, &value, &path, &enc); err != nil {
			return nil, err
		}
		if name == "" {
			continue
		}
		val := value
		if val == "" && len(enc) > 0 {
			dec, err := decryptChromeCookie(host, enc, key, version)
			if err != nil {
				continue
			}
			val = dec
		}
		if val == "" {
			continue
		}
		if path == "" {
			path = "/"
		}
		cookies = append(cookies, importedCookie{Name: name, Value: val, Domain: host, Path: path})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return dedupeImportedCookies(cookies), nil
}

func firefoxProfileDBs() []string {
	home, _ := os.UserHomeDir()
	var roots []string
	switch runtime.GOOS {
	case "darwin":
		roots = []string{filepath.Join(home, "Library", "Application Support", "Firefox", "Profiles")}
	case "windows":
		roots = []string{filepath.Join(os.Getenv("APPDATA"), "Mozilla", "Firefox", "Profiles")}
	default:
		roots = []string{filepath.Join(home, ".mozilla", "firefox"), filepath.Join(home, "snap", "firefox", "common", ".mozilla", "firefox")}
	}
	var dbs []string
	for _, root := range roots {
		matches, _ := filepath.Glob(filepath.Join(root, "*", "cookies.sqlite"))
		dbs = append(dbs, matches...)
	}
	sort.Strings(dbs)
	return dbs
}

func loadFirefoxCookies(profile string) ([]importedCookie, error) {
	var dbs []string
	if profile != "" {
		if st, err := os.Stat(profile); err == nil && !st.IsDir() {
			dbs = []string{profile}
		} else {
			dbs = []string{filepath.Join(profile, "cookies.sqlite")}
		}
	} else {
		dbs = firefoxProfileDBs()
	}
	if len(dbs) == 0 {
		return nil, errors.New("no Firefox profile cookies.sqlite found")
	}
	var lastErr error
	for _, dbPath := range dbs {
		if _, err := os.Stat(dbPath); err != nil {
			lastErr = err
			continue
		}
		tmpDB, cleanup, err := copySQLiteForRead(dbPath)
		if err != nil {
			lastErr = err
			continue
		}
		db, err := sql.Open("sqlite", "file:"+tmpDB+"?mode=ro")
		if err != nil {
			cleanup()
			lastErr = err
			continue
		}
		rows, err := db.Query(`SELECT host, name, value, path FROM moz_cookies
			WHERE host IN ('.google.com', '.gemini.google.com', 'gemini.google.com')`)
		if err != nil {
			rows.Close()
			db.Close()
			cleanup()
			lastErr = err
			continue
		}
		var cookies []importedCookie
		for rows.Next() {
			var host, name, value, path string
			if err := rows.Scan(&host, &name, &value, &path); err != nil {
				continue
			}
			if name == "" || value == "" {
				continue
			}
			if path == "" {
				path = "/"
			}
			cookies = append(cookies, importedCookie{Name: name, Value: value, Domain: host, Path: path})
		}
		rows.Close()
		db.Close()
		cleanup()
		if err := validateImportedCookies(cookies); err == nil {
			return filterImportedCookies(dedupeImportedCookies(cookies)), nil
		} else {
			lastErr = err
		}
	}
	if lastErr == nil {
		lastErr = errors.New("no Gemini login cookies found")
	}
	return nil, lastErr
}

func validateImportedCookies(cookies []importedCookie) error {
	names := map[string]bool{}
	for _, c := range cookies {
		names[c.Name] = true
	}
	var missing []string
	for _, need := range importRequiredCookieNames {
		if !names[need] {
			missing = append(missing, need)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("incomplete cookie set; missing %s", strings.Join(missing, ", "))
	}
	return nil
}

func runImportCookiesCommand(args []string) {
	fs := flag.NewFlagSet("import-cookies", flag.ContinueOnError)
	browser := fs.String("browser", "auto", "browser to read: auto|chrome|chromium|edge|brave|vivaldi|opera|firefox")
	profile := fs.String("profile", "", "profile directory or cookie database path")
	label := fs.String("label", "", "account label (default: browser name)")
	authUser := fs.Int("authuser", 0, "Google account index (/u/N)")
	configPath := fs.String("config", "", "config.json path (for server address/token)")
	port := fs.Int("port", 0, "override config port")
	server := fs.String("server", "", "admin server base URL (default http://127.0.0.1:<port>)")
	adminToken := fs.String("admin-token", "", "admin token (default: config admin_token / ADMIN_TOKEN)")
	dryRun := fs.Bool("dry-run", false, "read and validate cookies without uploading")
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	choice := strings.ToLower(strings.TrimSpace(*browser))
	if choice == "" {
		choice = "auto"
	}
	var cookies []importedCookie
	var source string
	var err error
	tryChromiumAt := func(name, dbPath string) bool {
		c, e := loadChromeCookiesFromDB(name, dbPath)
		if e != nil {
			err = e
			return false
		}
		if e := validateImportedCookies(c); e != nil {
			err = e
			return false
		}
		cookies, source, err = dedupeImportedCookies(c), name, nil
		return true
	}
	tryChromium := func(name string) bool {
		return tryChromiumAt(name, defaultChromeCookieDB(name, *profile))
	}
	tryFirefox := func() bool {
		c, e := loadFirefoxCookies(*profile)
		if e == nil {
			if e := validateImportedCookies(c); e == nil {
				cookies, source, err = dedupeImportedCookies(c), "firefox", nil
				return true
			} else {
				err = e
			}
		} else {
			err = e
		}
		return false
	}
	switch choice {
	case "chrome", "chromium", "edge", "brave", "vivaldi", "opera":
		if !tryChromium(choice) {
			fmt.Fprintf(os.Stderr, "import-cookies: %v\n", err)
			os.Exit(1)
		}
	case "firefox":
		if !tryFirefox() {
			fmt.Fprintf(os.Stderr, "import-cookies: %v\n", err)
			os.Exit(1)
		}
	case "auto":
		type candidate struct {
			name   string
			dbPath string
			mtime  time.Time
		}
		var cands []candidate
		for _, b := range []string{"chrome", "chromium", "edge", "brave", "vivaldi", "opera"} {
			dbs := []string{defaultChromeCookieDB(b, *profile)}
			if *profile == "" {
				dbs = chromeProfileCookieDBs(b)
			}
			for _, db := range dbs {
				if st, e := os.Stat(db); e == nil {
					cands = append(cands, candidate{name: b, dbPath: db, mtime: st.ModTime()})
				}
			}
		}
		sort.Slice(cands, func(i, j int) bool { return cands[i].mtime.After(cands[j].mtime) })
		ok := false
		for _, c := range cands {
			if tryChromiumAt(c.name, c.dbPath) {
				ok = true
				break
			}
		}
		if !ok && tryFirefox() {
			ok = true
		}
		if !ok {
			fmt.Fprintf(os.Stderr, "import-cookies: no usable browser session found (last error: %v)\n", err)
			os.Exit(1)
		}
	default:
		fmt.Fprintf(os.Stderr, "import-cookies: unknown browser %q (use auto|chrome|chromium|edge|brave|vivaldi|opera|firefox)\n", *browser)
		os.Exit(2)
	}
	nameCounts := map[string]int{}
	for _, c := range cookies {
		nameCounts[c.Name]++
	}
	keys := make([]string, 0, len(nameCounts))
	for k := range nameCounts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fmt.Printf("found %d cookies from %s (key cookies present; names: %s)\n", len(cookies), source, strings.Join(keys, ", "))
	fmt.Println("note: only Google/Gemini cookies are uploaded; password-manager and other-site cookies are ignored")
	if nameCounts["OSID"] == 0 {
		fmt.Println("warning: no OSID cookie found; Gemini may redirect to login. Opening gemini.google.com in the browser usually creates it.")
	}
	if *dryRun {
		return
	}
	if err := loadConfig(*configPath); err != nil {
		fmt.Fprintf(os.Stderr, "import-cookies: load config: %v\n", err)
		os.Exit(1)
	}
	if *port > 0 {
		cfg.Port = *port
	}
	target := strings.TrimRight(strings.TrimSpace(*server), "/")
	if target == "" {
		target = fmt.Sprintf("http://%s:%d", resolveLocalHost(cfg.Host), cfg.Port)
	}
	token := strings.TrimSpace(*adminToken)
	if token == "" {
		token = strings.TrimSpace(cfg.AdminToken)
	}
	if token == "" {
		token = strings.TrimSpace(os.Getenv("ADMIN_TOKEN"))
	}
	accLabel := strings.TrimSpace(*label)
	if accLabel == "" {
		accLabel = map[string]string{
			"chrome": "Chrome", "chromium": "Chromium", "edge": "Edge", "brave": "Brave",
			"vivaldi": "Vivaldi", "opera": "Opera", "firefox": "Firefox",
		}[source]
		if accLabel == "" {
			accLabel = source
		}
	}
	body, err := json.Marshal(map[string]interface{}{
		"label":    accLabel,
		"authuser": *authUser,
		"cookie":   cookies,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "import-cookies: %v\n", err)
		os.Exit(1)
	}
	req, err := http.NewRequest(http.MethodPost, target+"/admin/api/cookies/sync", bytes.NewReader(body))
	if err != nil {
		fmt.Fprintf(os.Stderr, "import-cookies: %v\n", err)
		os.Exit(1)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "import-cookies: upload failed: %v\n", err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	var result struct {
		Success bool   `json:"success"`
		ID      int64  `json:"id"`
		Action  string `json:"action"`
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result); err != nil {
		fmt.Fprintf(os.Stderr, "import-cookies: invalid server response (HTTP %d)\n", resp.StatusCode)
		os.Exit(1)
	}
	if resp.StatusCode != http.StatusOK || !result.Success {
		msg := result.Error
		if msg == "" {
			msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		fmt.Fprintf(os.Stderr, "import-cookies: server rejected cookies: %s\n", msg)
		os.Exit(1)
	}
	fmt.Printf("synced account #%d (%s): %s\n", result.ID, result.Action, result.Message)
}

func dedupeImportedCookies(in []importedCookie) []importedCookie {
	seen := map[string]bool{}
	out := make([]importedCookie, 0, len(in))
	for _, c := range in {
		key := strings.ToLower(strings.TrimPrefix(c.Domain, ".")) + "|" + c.Path + "|" + c.Name
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, c)
	}
	return out
}

// filterImportedCookies keeps only cookies a browser would send to Gemini and
// explicitly drops password-manager/e2e credential stores. Structured browser
// exports may contain every cookie in the profile; never upload unrelated secrets.
func filterImportedCookies(in []importedCookie) []importedCookie {
	out := make([]importedCookie, 0, len(in))
	for _, c := range in {
		if isSensitiveCookieDomain(c.Domain) || !cookieDomainMatches(c.Domain) {
			continue
		}
		out = append(out, c)
	}
	return out
}
