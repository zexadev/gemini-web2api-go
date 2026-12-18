package app

import (
	"encoding/json"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// dispatchCommand handles the built-in CLI subcommands before normal flag parsing.
// Returns true when a subcommand handled the invocation.
func dispatchCommand(args []string) bool {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return false
	}
	switch args[0] {
	case "update":
		runUpdateCommand(args[1:])
		return true
	case "service":
		runServiceCommand(args[1:])
		return true
	case "import-cookies":
		runImportCookiesCommand(args[1:])
		return true
	case "backup":
		runBackupCommand(args[1:])
		return true
	case "restore":
		runRestoreCommand(args[1:])
		return true
	case "healthcheck":
		os.Exit(runHealthcheckCommand(args[1:]))
	case "print-client-config":
		runPrintClientConfigCommand(args[1:])
		return true
	case "version":
		fmt.Printf("gemini-web2api-go %s\n", Version)
		return true
	case "help":
		printCommandHelp()
		return true
	}
	return false
}

func printCommandHelp() {
	fmt.Print(`gemini-web2api-go - Gemini web to OpenAI-compatible API

Usage:
  gemini-web2api-go [server flags]
  gemini-web2api-go version
  gemini-web2api-go update [--check | --apply] [--restart] [--service-label LABEL]
  gemini-web2api-go service <install|uninstall|status> [flags]
  gemini-web2api-go import-cookies [--browser auto|chrome|firefox] [--profile PATH]
  gemini-web2api-go backup [--config PATH] [--output DIR] [--keep N]
  gemini-web2api-go restore --from DIR --yes [--config PATH]
  gemini-web2api-go healthcheck [--url URL | --config PATH --port PORT]
  gemini-web2api-go print-client-config [--format opencode|codex|claude|cursor|gemini|mcp|all]

Run "gemini-web2api-go service <action> --help" or "gemini-web2api-go update --help"
for per-command flags; server flags (--port, --config, --db, --admin-token, ...)
are unchanged.
`)
}

func resolveLocalHost(host string) string {
	switch strings.TrimSpace(host) {
	case "", "0.0.0.0", "::", "[::]":
		return "127.0.0.1"
	default:
		return host
	}
}

func localBaseURL(configPath string, portOverride int) (string, Config, error) {
	if err := loadConfig(configPath); err != nil {
		return "", cfg, err
	}
	if portOverride > 0 {
		cfg.Port = portOverride
	}
	host := resolveLocalHost(cfg.Host)
	return fmt.Sprintf("http://%s:%d", host, cfg.Port), cfg, nil
}

func runHealthcheckCommand(args []string) int {
	fs := flag.NewFlagSet("healthcheck", flag.ContinueOnError)
	configPath := fs.String("config", "", "config.json path")
	port := fs.Int("port", 0, "override config port")
	urlFlag := fs.String("url", "", "health URL (default http://127.0.0.1:<port>/)")
	timeout := fs.Duration("timeout", 5*time.Second, "request timeout")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	target := strings.TrimSpace(*urlFlag)
	if target == "" {
		base, _, err := localBaseURL(*configPath, *port)
		if err != nil {
			fmt.Fprintf(os.Stderr, "healthcheck: %v\n", err)
			return 1
		}
		target = base + "/"
	}
	client := &http.Client{Timeout: *timeout}
	resp, err := client.Get(target)
	if err != nil {
		fmt.Fprintf(os.Stderr, "healthcheck failed: %v\n", err)
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		fmt.Fprintf(os.Stderr, "healthcheck failed: HTTP %d\n", resp.StatusCode)
		return 1
	}
	var root struct {
		Status string `json:"status"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&root); err != nil {
		fmt.Fprintf(os.Stderr, "healthcheck failed: invalid response: %v\n", err)
		return 1
	}
	if root.Status != "ok" {
		fmt.Fprintf(os.Stderr, "healthcheck failed: status=%q\n", root.Status)
		return 1
	}
	return 0
}

func runPrintClientConfigCommand(args []string) {
	fs := flag.NewFlagSet("print-client-config", flag.ContinueOnError)
	configPath := fs.String("config", "", "config.json path")
	port := fs.Int("port", 0, "override config port")
	format := fs.String("format", "all", "opencode|codex|claude|cursor|gemini|mcp|all")
	apiKeyOverride := fs.String("api-key", "", "API key to print instead of reading the DB")
	redact := fs.Bool("redact", false, "mask the API key")
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	base, _, err := localBaseURL(*configPath, *port)
	if err != nil {
		fmt.Fprintf(os.Stderr, "print-client-config: %v\n", err)
		os.Exit(1)
	}
	apiKey := strings.TrimSpace(*apiKeyOverride)
	if apiKey == "" {
		if env := strings.TrimSpace(os.Getenv("API_KEY")); env != "" {
			apiKey = env
		} else {
			getDB()
			apiKey = kvGet("api_key")
		}
	}
	if apiKey == "" {
		apiKey = "<GEMINI_WEB2API_API_KEY>"
	}
	if *redact && !strings.HasPrefix(apiKey, "<") && len(apiKey) > 8 {
		apiKey = maskKey(apiKey)
	}
	baseV1 := base + "/v1"
	mcpURL := base + "/mcp"
	modelNames := []string{"gemini-3.6-flash", "gemini-4-hydrogen", "gemini-4-neon", "gemini-4-carbon"}
	printSection := func(name, text string) {
		fmt.Printf("## %s\n%s\n", name, text)
	}
	want := strings.ToLower(strings.TrimSpace(*format))
	all := want == "" || want == "all"
	if all || want == "opencode" {
		var b strings.Builder
		b.WriteString("{\n  \"provider\": {\n    \"gemini-web\": {\n      \"npm\": \"@ai-sdk/openai-compatible\",\n")
		b.WriteString("      \"name\": \"Gemini Web\",\n      \"options\": {\n")
		fmt.Fprintf(&b, "        \"baseURL\": %q,\n        \"apiKey\": %q\n      },\n", baseV1, apiKey)
		b.WriteString("      \"models\": {\n")
		for i, m := range modelNames {
			comma := ","
			if i == len(modelNames)-1 {
				comma = ""
			}
			fmt.Fprintf(&b, "        %q: {}%s\n", m, comma)
		}
		b.WriteString("      }\n    }\n  }\n}")
		printSection("OpenCode (~/.config/opencode/opencode.json)", b.String())
	}
	if all || want == "codex" {
		text := fmt.Sprintf(`model_provider = "gemini-web"

[model_providers.gemini-web]
name = "Gemini Web"
base_url = %q
env_key = "GEMINI_WEB_API_KEY"
`, baseV1)
		printSection("Codex CLI (~/.codex/config.toml)", text)
	}
	if all || want == "claude" {
		text := fmt.Sprintf("ANTHROPIC_BASE_URL=%s\nANTHROPIC_API_KEY=%s\n", base, apiKey)
		printSection("Claude Code (direct /v1/messages)", text)
	}
	if all || want == "cursor" {
		text := fmt.Sprintf("Base URL: %s\nAPI Key:  %s\nModel:    gemini-3.6-flash\n", baseV1, apiKey)
		printSection("Cursor / OpenAI-compatible clients", text)
	}
	if all || want == "gemini" {
		text := fmt.Sprintf(`from google import genai
from google.genai import types

client = genai.Client(
    api_key=%q,
    http_options=types.HttpOptions(base_url=%q),
)
# model: gemini-3.6-flash; generateContent / streamGenerateContent / countTokens
`, apiKey, base)
		printSection("Gemini native API (google-genai)", text)
	}
	if all || want == "mcp" {
		text := fmt.Sprintf(`{
  "mcpServers": {
    "gemini-search": {
      "url": %q,
      "headers": { "Authorization": "Bearer %s" }
    }
  }
}`, mcpURL, apiKey)
		printSection("MCP (Claude Code / Claude Desktop)", text)
	}
	// Verify the host resolves to loopback for safety hints.
	if host, _, err := net.SplitHostPort(strings.TrimPrefix(strings.TrimPrefix(base, "http://"), "https://")); err == nil && host != "127.0.0.1" && host != "localhost" {
		fmt.Fprintf(os.Stderr, "note: base URL host is %s (not loopback)\n", host)
	}
}
