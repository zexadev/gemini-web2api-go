package app

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestSQLiteBackupAndRestoreHelpers(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "source.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE t (v TEXT); INSERT INTO t VALUES ('backup-me')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "backups", "snapshot.db")
	if err := backupSQLiteTo(dbPath, dest); err != nil {
		t.Fatalf("backup: %v", err)
	}
	if _, err := os.Stat(dest); err != nil {
		t.Fatal(err)
	}
	bdb, err := sql.Open("sqlite", dest)
	if err != nil {
		t.Fatal(err)
	}
	defer bdb.Close()
	var v string
	if err := bdb.QueryRow(`SELECT v FROM t`).Scan(&v); err != nil || v != "backup-me" {
		t.Fatalf("backup content v=%q err=%v", v, err)
	}
	// pruneBackupDirs keeps the newest N
	root := filepath.Join(dir, "backups")
	for _, name := range []string{"20200101-000000", "20210101-000000", "20220101-000000"} {
		_ = os.MkdirAll(filepath.Join(root, name), 0o700)
	}
	pruneBackupDirs(root, 2)
	entries, _ := os.ReadDir(root)
	dirCount := 0
	for _, e := range entries {
		if e.IsDir() {
			dirCount++
		}
	}
	if dirCount != 2 {
		t.Fatalf("prune left %d backup dirs", dirCount)
	}
	// destination already exists is rejected
	if err := backupSQLiteTo(dbPath, dest); err == nil {
		t.Fatal("expected existing destination error")
	}
}
