package app

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

type serviceOptions struct {
	action  string
	binary  string
	config  string
	dataDir string
	port    int
	label   string
	name    string
	system  bool
	dryRun  bool
}

func runServiceCommand(args []string) {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printServiceUsage()
		return
	}
	action := args[0]
	switch action {
	case "install", "uninstall", "status":
	default:
		fmt.Fprintf(os.Stderr, "service: unknown action %q\n", action)
		printServiceUsage()
		os.Exit(2)
	}
	fs := flag.NewFlagSet("service "+action, flag.ContinueOnError)
	opts := serviceOptions{action: action, label: "com.gemini-web2api", name: "gemini-web2api"}
	fs.StringVar(&opts.binary, "binary", "", "path to gemini-web2api-go binary (default: current executable)")
	fs.StringVar(&opts.config, "config", "", "path to config.json")
	fs.StringVar(&opts.dataDir, "data-dir", "", "data/working directory")
	fs.IntVar(&opts.port, "port", 0, "override config port")
	fs.StringVar(&opts.label, "label", opts.label, "launchd label (macOS)")
	fs.StringVar(&opts.name, "name", opts.name, "systemd unit name (Linux)")
	fs.BoolVar(&opts.system, "system", false, "install system-wide (requires root/sudo)")
	fs.BoolVar(&opts.dryRun, "dry-run", false, "print the generated unit/plist without installing")
	if err := fs.Parse(args[1:]); err != nil {
		os.Exit(2)
	}
	fillServiceDefaults(&opts)
	if err := runService(opts); err != nil {
		fmt.Fprintf(os.Stderr, "service %s: %v\n", action, err)
		os.Exit(1)
	}
}

func printServiceUsage() {
	fmt.Print(`Usage: gemini-web2api-go service <install|uninstall|status> [flags]

Flags:
  --binary PATH      Path to the binary (default: current executable)
  --config PATH      Path to config.json (created with defaults + random admin token if missing)
  --data-dir PATH    Data/working directory (DB + logs)
  --port PORT        Override the config port
  --label LABEL      launchd label on macOS (default com.gemini-web2api)
  --name NAME        systemd unit name on Linux (default gemini-web2api)
  --system           Install system-wide (LaunchDaemon / system systemd unit; needs sudo)
  --dry-run          Print the generated plist/unit without installing

Windows: use scripts/install-service.ps1 (elevated PowerShell).
`)
}

func fillServiceDefaults(o *serviceOptions) {
	home, _ := os.UserHomeDir()
	if o.binary == "" {
		if exe, err := os.Executable(); err == nil {
			o.binary = exe
		}
	}
	if o.binary != "" {
		if resolved, err := filepath.EvalSymlinks(o.binary); err == nil {
			o.binary = resolved
		}
	}
	if o.system {
		if o.dataDir == "" {
			o.dataDir = "/var/lib/gemini-web2api"
		}
		if o.config == "" {
			if runtime.GOOS == "darwin" {
				o.config = "/usr/local/etc/gemini-web2api/config.json"
			} else {
				o.config = "/etc/gemini-web2api/config.json"
			}
		}
		return
	}
	if o.dataDir == "" {
		o.dataDir = filepath.Join(home, ".local", "share", "gemini-web2api")
	}
	if o.config == "" {
		o.config = filepath.Join(home, ".config", "gemini-web2api", "config.json")
	}
}

func ensureServiceConfig(o serviceOptions) error {
	if _, err := os.Stat(o.config); err == nil {
		return nil
	}
	if o.dryRun {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(o.config), 0o700); err != nil {
		return err
	}
	if err := os.MkdirAll(o.dataDir, 0o700); err != nil {
		return err
	}
	c := defaultConfig()
	c.Host = "127.0.0.1"
	c.Port = 8083
	if o.port > 0 {
		c.Port = o.port
	}
	c.DBPath = filepath.Join(o.dataDir, "gemini.db")
	c.AdminToken = newSessionToken()
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(o.config, append(b, '\n'), 0o600); err != nil {
		return err
	}
	fmt.Printf("created %s (admin_token generated; read it from the config file)\n", o.config)
	return nil
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func serviceLogPath(o serviceOptions) string {
	return filepath.Join(o.dataDir, "gemini-web2api.log")
}

func launchdPlistContent(o serviceOptions) string {
	var args strings.Builder
	addArg := func(v string) {
		args.WriteString("    <string>")
		args.WriteString(xmlEscape(v))
		args.WriteString("</string>\n")
	}
	addArg(o.binary)
	addArg("--config")
	addArg(o.config)
	if o.port > 0 {
		addArg("--port")
		addArg(fmt.Sprintf("%d", o.port))
	}
	envHome := o.dataDir
	if !o.system {
		if h, err := os.UserHomeDir(); err == nil {
			envHome = h
		}
	}
	logPath := serviceLogPath(o)
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>%s</string>
  <key>ProgramArguments</key>
  <array>
%s  </array>
  <key>WorkingDirectory</key>
  <string>%s</string>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <true/>
  <key>StandardOutPath</key>
  <string>%s</string>
  <key>StandardErrorPath</key>
  <string>%s</string>
  <key>EnvironmentVariables</key>
  <dict>
    <key>HOME</key>
    <string>%s</string>
  </dict>
</dict>
</plist>
`, xmlEscape(o.label), args.String(), xmlEscape(o.dataDir), xmlEscape(logPath), xmlEscape(logPath), xmlEscape(envHome))
}

func systemdArg(s string) string {
	if strings.ContainsAny(s, " \t\"'\\") {
		return strconv.Quote(s)
	}
	return s
}

func systemdUnitContent(o serviceOptions) string {
	args := fmt.Sprintf("%s --config %s", systemdArg(o.binary), systemdArg(o.config))
	if o.port > 0 {
		args += fmt.Sprintf(" --port %d", o.port)
	}
	wanted := "default.target"
	if o.system {
		wanted = "multi-user.target"
	}
	return fmt.Sprintf(`[Unit]
Description=gemini-web2api-go (Gemini web to OpenAI-compatible API)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
WorkingDirectory=%s
ExecStart=%s
Restart=always
RestartSec=3

[Install]
WantedBy=%s
`, o.dataDir, args, wanted)
}

func runService(o serviceOptions) error {
	switch runtime.GOOS {
	case "darwin":
		return runDarwinService(o)
	case "linux":
		return runLinuxService(o)
	case "windows":
		return fmt.Errorf("use scripts/install-service.ps1 from an elevated PowerShell on Windows")
	default:
		return fmt.Errorf("unsupported OS %s", runtime.GOOS)
	}
}

func runDarwinService(o serviceOptions) error {
	home, _ := os.UserHomeDir()
	var plistPath, domain string
	if o.system {
		plistPath = filepath.Join("/Library/LaunchDaemons", o.label+".plist")
		domain = "system"
	} else {
		plistPath = filepath.Join(home, "Library", "LaunchAgents", o.label+".plist")
		domain = fmt.Sprintf("gui/%d", os.Getuid())
	}
	content := launchdPlistContent(o)
	switch o.action {
	case "status":
		cmd := exec.Command("launchctl", "print", domain+"/"+o.label)
		out, err := cmd.CombinedOutput()
		fmt.Print(string(out))
		if err != nil && len(out) == 0 {
			return err
		}
		return nil
	case "uninstall":
		_ = exec.Command("launchctl", "bootout", domain+"/"+o.label).Run()
		if err := os.Remove(plistPath); err != nil && !os.IsNotExist(err) {
			return err
		}
		fmt.Println("removed", plistPath)
		return nil
	}
	if o.dryRun {
		fmt.Print(content)
		return nil
	}
	if err := ensureServiceConfig(o); err != nil {
		return err
	}
	if st, err := os.Stat(o.binary); err != nil || st.IsDir() {
		return fmt.Errorf("binary not found: %s", o.binary)
	}
	if err := os.MkdirAll(filepath.Dir(plistPath), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(o.dataDir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(plistPath, []byte(content), 0o644); err != nil {
		return err
	}
	_ = exec.Command("launchctl", "bootout", domain+"/"+o.label).Run()
	bootCmd := exec.Command("launchctl", "bootstrap", domain, plistPath)
	if out, err := bootCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("launchctl bootstrap: %v: %s", err, strings.TrimSpace(string(out)))
	}
	if domain != "system" {
		_ = exec.Command("launchctl", "enable", domain+"/"+o.label).Run()
	}
	fmt.Println("installed launchd", domain+"/"+o.label)
	return nil
}

func runLinuxService(o serviceOptions) error {
	home, _ := os.UserHomeDir()
	var unitPath, wanted string
	var sysctlArgs []string
	if o.system {
		unitPath = filepath.Join("/etc/systemd/system", o.name+".service")
		wanted = "system"
		sysctlArgs = nil
	} else {
		configHome := os.Getenv("XDG_CONFIG_HOME")
		if configHome == "" {
			configHome = filepath.Join(home, ".config")
		}
		unitPath = filepath.Join(configHome, "systemd", "user", o.name+".service")
		wanted = "user"
		sysctlArgs = []string{"--user"}
	}
	content := systemdUnitContent(o)
	runSystemctl := func(args ...string) error {
		full := append(append([]string{}, sysctlArgs...), args...)
		cmd := exec.Command("systemctl", full...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("systemctl %s: %v: %s", strings.Join(full, " "), err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	switch o.action {
	case "status":
		cmd := exec.Command("systemctl", append(append([]string{}, sysctlArgs...), "status", o.name, "--no-pager")...)
		out, _ := cmd.CombinedOutput()
		fmt.Print(string(out))
		return nil
	case "uninstall":
		_ = runSystemctl("disable", "--now", o.name)
		_ = os.Remove(unitPath)
		_ = runSystemctl("daemon-reload")
		fmt.Println("removed", unitPath)
		return nil
	}
	if o.dryRun {
		fmt.Print(content)
		return nil
	}
	if err := ensureServiceConfig(o); err != nil {
		return err
	}
	if st, err := os.Stat(o.binary); err != nil || st.IsDir() {
		return fmt.Errorf("binary not found: %s", o.binary)
	}
	if err := os.MkdirAll(filepath.Dir(unitPath), 0o755); err != nil {
		return err
	}
	if err := os.MkdirAll(o.dataDir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(unitPath, []byte(content), 0o644); err != nil {
		return err
	}
	if err := runSystemctl("daemon-reload"); err != nil {
		return err
	}
	if err := runSystemctl("enable", "--now", o.name); err != nil {
		return err
	}
	fmt.Printf("installed systemd %s unit %s\n", wanted, unitPath)
	return nil
}

// restartService restarts a service managed by launchd (macOS) or systemd (Linux).
func restartService(label string) error {
	switch runtime.GOOS {
	case "darwin":
		domain := fmt.Sprintf("gui/%d", os.Getuid())
		cmd := exec.Command("launchctl", "kickstart", "-k", domain+"/"+label)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("launchctl kickstart: %v: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	case "linux":
		// Try user unit first, then system unit.
		for _, args := range [][]string{{"--user", "restart", label}, {"restart", label}} {
			cmd := exec.Command("systemctl", args...)
			if out, err := cmd.CombinedOutput(); err == nil {
				return nil
			} else if !strings.Contains(string(out), "Failed to connect") {
				return fmt.Errorf("systemctl %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
			}
		}
		return fmt.Errorf("could not restart systemd unit %s", label)
	default:
		return fmt.Errorf("restartService is not supported on %s", runtime.GOOS)
	}
}
