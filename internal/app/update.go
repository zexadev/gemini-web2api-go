package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	updateDefaultRepo     = "zexadev/gemini-web2api-go"
	autoUpdateInterval    = 6 * time.Hour
	autoUpdateInitialWait = 2 * time.Minute
)

type releaseAsset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
}

type latestRelease struct {
	TagName string         `json:"tag_name"`
	Assets  []releaseAsset `json:"assets"`
}

func updateHTTPClient() *http.Client {
	return &http.Client{Timeout: 60 * time.Second}
}

func fetchLatestRelease(repo string) (latestRelease, error) {
	repo = strings.Trim(strings.TrimSpace(repo), "/")
	if repo == "" {
		repo = updateDefaultRepo
	}
	url := fmt.Sprintf("https://api.github.com/repos/%s/releases/latest", repo)
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		return latestRelease{}, err
	}
	req.Header.Set("User-Agent", "gemini-web2api-go/"+Version)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := updateHTTPClient().Do(req)
	if err != nil {
		return latestRelease{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return latestRelease{}, fmt.Errorf("github releases HTTP %d", resp.StatusCode)
	}
	var rel latestRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&rel); err != nil {
		return latestRelease{}, err
	}
	if strings.TrimSpace(rel.TagName) == "" {
		return latestRelease{}, fmt.Errorf("latest release has no tag_name")
	}
	return rel, nil
}

func parseVersionParts(v string) []int {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	// Strip pre-release/build suffixes for comparison.
	if i := strings.IndexAny(v, "-+"); i >= 0 {
		v = v[:i]
	}
	parts := strings.Split(v, ".")
	out := make([]int, len(parts))
	for i, p := range parts {
		n := 0
		for _, r := range p {
			if r < '0' || r > '9' {
				break
			}
			n = n*10 + int(r-'0')
		}
		out[i] = n
	}
	return out
}

// versionNewer reports whether latest is a higher semantic version than current.
func versionNewer(latest, current string) bool {
	l := parseVersionParts(latest)
	c := parseVersionParts(current)
	n := len(l)
	if len(c) > n {
		n = len(c)
	}
	for i := 0; i < n; i++ {
		var lv, cv int
		if i < len(l) {
			lv = l[i]
		}
		if i < len(c) {
			cv = c[i]
		}
		if lv != cv {
			return lv > cv
		}
	}
	return false
}

func updateAssetName(tag, goos, goarch string) string {
	name := fmt.Sprintf("gemini-web2api-go_%s_%s_%s", tag, goos, goarch)
	if goos == "windows" {
		name += ".exe"
	}
	return name
}

// verifyChecksum finds the expected SHA-256 for assetName in a SHA256SUMS file.
// Lines look like "<hex>  <name>" or "<hex> *<name>".
func verifyChecksum(sums, assetName, gotHex string) error {
	for _, line := range strings.Split(sums, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		if filepath.Base(name) != assetName {
			continue
		}
		want := strings.ToLower(strings.TrimSpace(fields[0]))
		got := strings.ToLower(strings.TrimSpace(gotHex))
		if want != got {
			return fmt.Errorf("checksum mismatch for %s: expected %s, got %s", assetName, want, got)
		}
		return nil
	}
	return fmt.Errorf("checksum for %s not found in SHA256SUMS.txt", assetName)
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func downloadToFile(url, dest string) error {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "gemini-web2api-go/"+Version)
	resp, err := updateHTTPClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: HTTP %d", url, resp.StatusCode)
	}
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func copyFileMode(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Chmod(dst, mode)
}

// applyRelease downloads the matching release asset, verifies its checksum and
// atomically replaces the running executable (keeping a .bak copy).
func applyRelease(rel latestRelease, repo, exePath string) error {
	assetName := updateAssetName(rel.TagName, runtime.GOOS, runtime.GOARCH)
	var assetURL string
	for _, a := range rel.Assets {
		if a.Name == assetName {
			assetURL = a.URL
			break
		}
	}
	if assetURL == "" {
		return fmt.Errorf("release %s has no asset %s (available: %s)", rel.TagName, assetName, strings.Join(assetNames(rel), ", "))
	}
	var sumsURL string
	for _, a := range rel.Assets {
		if a.Name == "SHA256SUMS.txt" {
			sumsURL = a.URL
			break
		}
	}
	if sumsURL == "" {
		return fmt.Errorf("release %s has no SHA256SUMS.txt", rel.TagName)
	}
	tmpDir, err := os.MkdirTemp("", "gemini-web2api-update-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)
	assetPath := filepath.Join(tmpDir, assetName)
	sumsPath := filepath.Join(tmpDir, "SHA256SUMS.txt")
	if err := downloadToFile(assetURL, assetPath); err != nil {
		return err
	}
	if err := downloadToFile(sumsURL, sumsPath); err != nil {
		return err
	}
	sums, err := os.ReadFile(sumsPath)
	if err != nil {
		return err
	}
	got, err := fileSHA256(assetPath)
	if err != nil {
		return err
	}
	if err := verifyChecksum(string(sums), assetName, got); err != nil {
		return err
	}
	if exePath == "" {
		exePath, err = os.Executable()
		if err != nil {
			return err
		}
	}
	if resolved, err := filepath.EvalSymlinks(exePath); err == nil {
		exePath = resolved
	}
	if runtime.GOOS == "windows" {
		return fmt.Errorf("self-update cannot replace a running .exe on Windows; extract %s manually over %s", assetName, exePath)
	}
	// Back up the current binary next to itself for manual rollback.
	if _, err := os.Stat(exePath); err == nil {
		_ = copyFileMode(exePath, exePath+".bak", 0o755)
	}
	tmpBin, err := os.CreateTemp(filepath.Dir(exePath), ".gemini-web2api-go.update-*")
	if err != nil {
		return err
	}
	tmpName := tmpBin.Name()
	tmpBin.Close()
	if err := copyFileMode(assetPath, tmpName, 0o755); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, exePath); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

func assetNames(rel latestRelease) []string {
	names := make([]string, 0, len(rel.Assets))
	for _, a := range rel.Assets {
		names = append(names, a.Name)
	}
	return names
}

func runUpdateCommand(args []string) {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	check := fs.Bool("check", false, "check for an update without installing")
	apply := fs.Bool("apply", false, "download, verify and install the latest release")
	repo := fs.String("repo", updateDefaultRepo, "GitHub repo owner/name")
	restart := fs.Bool("restart", false, "restart the service after installing")
	label := fs.String("service-label", envOr("GEMINI_WEB2API_LABEL", "com.gemini-web2api"), "service label/name to restart")
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	if *check && *apply {
		fmt.Fprintln(os.Stderr, "update: --check and --apply cannot be combined")
		os.Exit(2)
	}
	current := Version
	rel, err := fetchLatestRelease(*repo)
	if err != nil {
		fmt.Fprintf(os.Stderr, "update: %v\n", err)
		os.Exit(1)
	}
	latest := strings.TrimPrefix(rel.TagName, "v")
	fmt.Printf("current: %s\nlatest:  %s\n", current, latest)
	if !versionNewer(latest, current) {
		fmt.Println("already up to date")
		return
	}
	if !*apply {
		assetName := updateAssetName(rel.TagName, runtime.GOOS, runtime.GOARCH)
		fmt.Printf("update available: %s\nrun with --apply to install (%s) and verify SHA256SUMS.txt\n", latest, assetName)
		return
	}
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "update: %v\n", err)
		os.Exit(1)
	}
	if err := applyRelease(rel, *repo, exe); err != nil {
		fmt.Fprintf(os.Stderr, "update failed: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("installed %s -> %s (previous kept as %s.bak)\n", latest, exe, exe)
	if *restart {
		if err := restartService(*label); err != nil {
			fmt.Fprintf(os.Stderr, "update installed, but service restart failed (%v); restart it manually\n", err)
			os.Exit(1)
		}
		fmt.Printf("restarted service %s\n", *label)
	} else {
		fmt.Println("restart the service to use the new version (or pass --restart)")
	}
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

// autoUpdateOnce checks GitHub and installs a newer release if available.
func autoUpdateOnce() (string, bool, error) {
	rel, err := fetchLatestRelease(updateDefaultRepo)
	if err != nil {
		return "", false, err
	}
	latest := strings.TrimPrefix(rel.TagName, "v")
	if !versionNewer(latest, Version) {
		return latest, false, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return latest, false, err
	}
	if err := applyRelease(rel, updateDefaultRepo, exe); err != nil {
		return latest, false, err
	}
	return latest, true, nil
}

func startAutoUpdater() {
	fmt.Fprintf(os.Stderr, "[auto-update] enabled; checking for updates every %s\n", autoUpdateInterval)
	go func() {
		timer := time.NewTimer(autoUpdateInitialWait)
		defer timer.Stop()
		for range timer.C {
			latest, updated, err := autoUpdateOnce()
			switch {
			case err != nil:
				fmt.Fprintf(os.Stderr, "[auto-update] check failed: %v\n", err)
			case updated:
				fmt.Fprintf(os.Stderr, "[auto-update] installed %s; exiting so the service supervisor restarts with the new binary\n", latest)
				os.Stdout.Sync()
				os.Stderr.Sync()
				os.Exit(0)
			default:
				fmt.Fprintf(os.Stderr, "[auto-update] up to date (%s)\n", latest)
			}
			timer.Reset(autoUpdateInterval)
		}
	}()
}
