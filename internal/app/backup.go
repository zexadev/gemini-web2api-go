package app

import (
	"database/sql"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// SQLite backup/restore commands for local deployments.
// Uses VACUUM INTO for a consistent online SQLite snapshot. Non-SQLite SQL_DSN
// deployments are rejected with a clear message (use the database's own backup).

func backupConfigPath(flagPath string) string {
	if strings.TrimSpace(flagPath) != "" {
		return flagPath
	}
	if _, err := os.Stat("config.json"); err == nil {
		return "config.json"
	}
	if home, err := os.UserHomeDir(); err == nil {
		p := filepath.Join(home, ".config", "gemini-web2api", "config.json")
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

func sqliteQuotePath(p string) string {
	return "'" + strings.ReplaceAll(p, "'", "''") + "'"
}

func backupSQLiteTo(dbPath, dest string) error {
	if strings.TrimSpace(os.Getenv("SQL_DSN")) != "" {
		return fmt.Errorf("backup/restore only supports the default SQLite database (SQL_DSN is set; use your DB's own backup tools)")
	}
	if _, err := os.Stat(dbPath); err != nil {
		return fmt.Errorf("database not found: %s", dbPath)
	}
	if _, err := os.Stat(dest); err == nil {
		return fmt.Errorf("destination already exists: %s", dest)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	conn, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.Exec(`VACUUM INTO ` + sqliteQuotePath(dest)); err != nil {
		return fmt.Errorf("VACUUM INTO failed: %w", err)
	}
	return os.Chmod(dest, 0o600)
}

func pruneBackupDirs(root string, keep int) {
	if keep <= 0 {
		return
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, e.Name())
		}
	}
	sort.Strings(dirs)
	if len(dirs) <= keep {
		return
	}
	for _, name := range dirs[:len(dirs)-keep] {
		_ = os.RemoveAll(filepath.Join(root, name))
	}
}

func runBackupCommand(args []string) {
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	configPath := fs.String("config", "", "config.json path")
	output := fs.String("output", "", "backup root directory")
	keep := fs.Int("keep", 14, "number of timestamped backups to keep")
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	if err := loadConfig(*configPath); err != nil {
		fmt.Fprintf(os.Stderr, "backup: config: %v\n", err)
		os.Exit(1)
	}
	dbPath := cfg.DBPath
	if dbPath == "" {
		dbPath = filepath.Join("data", "gemini.db")
	}
	root := strings.TrimSpace(*output)
	if root == "" {
		home, _ := os.UserHomeDir()
		root = filepath.Join(home, ".local", "share", "gemini-web2api", "backups")
	}
	stamp := time.Now().Format("20060102-150405")
	destDir := filepath.Join(root, stamp)
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		fmt.Fprintf(os.Stderr, "backup: %v\n", err)
		os.Exit(1)
	}
	_ = os.Chmod(destDir, 0o700)
	dbDest := filepath.Join(destDir, "gemini.db")
	if err := backupSQLiteTo(dbPath, dbDest); err != nil {
		_ = os.RemoveAll(destDir)
		fmt.Fprintf(os.Stderr, "backup: %v\n", err)
		os.Exit(1)
	}
	if cp := backupConfigPath(*configPath); cp != "" {
		if err := copyFileMode(cp, filepath.Join(destDir, "config.json"), 0o600); err == nil {
			_ = os.Chmod(filepath.Join(destDir, "config.json"), 0o600)
		}
	}
	pruneBackupDirs(root, *keep)
	fmt.Printf("backup created: %s\n", destDir)
}

func runRestoreCommand(args []string) {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	configPath := fs.String("config", "", "config.json path")
	from := fs.String("from", "", "backup directory (contains gemini.db)")
	yes := fs.Bool("yes", false, "confirm overwriting the current database/config")
	if err := fs.Parse(args); err != nil {
		os.Exit(2)
	}
	src := strings.TrimSpace(*from)
	if src == "" {
		fmt.Fprintln(os.Stderr, "restore: --from <backup-dir> is required")
		os.Exit(2)
	}
	if !*yes {
		fmt.Fprintln(os.Stderr, "restore: refusing to overwrite without --yes (stop the service first)")
		os.Exit(2)
	}
	backupDB := filepath.Join(src, "gemini.db")
	if _, err := os.Stat(backupDB); err != nil {
		fmt.Fprintf(os.Stderr, "restore: backup database not found: %s\n", backupDB)
		os.Exit(1)
	}
	if err := loadConfig(*configPath); err != nil {
		fmt.Fprintf(os.Stderr, "restore: config: %v\n", err)
		os.Exit(1)
	}
	if strings.TrimSpace(os.Getenv("SQL_DSN")) != "" {
		fmt.Fprintln(os.Stderr, "restore: only SQLite deployments are supported (SQL_DSN is set)")
		os.Exit(1)
	}
	dbPath := cfg.DBPath
	if dbPath == "" {
		dbPath = filepath.Join("data", "gemini.db")
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "restore: %v\n", err)
		os.Exit(1)
	}
	// Keep a safety snapshot if a current database exists.
	if _, err := os.Stat(dbPath); err == nil {
		_ = backupSQLiteTo(dbPath, fmt.Sprintf("%s.pre-restore-%s", dbPath, time.Now().Format("20060102-150405")))
	}
	tmp := filepath.Join(filepath.Dir(dbPath), ".restore-"+randHex(8))
	if err := copyFileMode(backupDB, tmp, 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "restore: %v\n", err)
		os.Exit(1)
	}
	if err := os.Rename(tmp, dbPath); err != nil {
		_ = os.Remove(tmp)
		fmt.Fprintf(os.Stderr, "restore: %v\n", err)
		os.Exit(1)
	}
	if cfgFile := backupConfigPath(*configPath); cfgFile != "" {
		if _, err := os.Stat(filepath.Join(src, "config.json")); err == nil {
			_ = copyFileMode(filepath.Join(src, "config.json"), cfgFile, 0o600)
		}
	}
	fmt.Printf("restored %s -> %s (restart the service)\n", backupDB, dbPath)
	_ = io.Discard
}
