package download

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestBackupRetention(t *testing.T) {
	root := t.TempDir()
	c := newStore(t, root)
	if keep, err := c.BackupRetention(); err != nil || keep != 7 {
		t.Fatal(keep, err)
	}
	backup := func() string {
		t.Helper()
		name, err := c.Backup(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return name
	}
	exists := func(name string) {
		t.Helper()
		if _, err := os.Stat(name); err != nil {
			t.Fatal(err)
		}
	}
	var names []string
	for range 8 {
		names = append(names, backup())
	}
	missing(t, names[0])
	for _, name := range names[1:] {
		exists(name)
	}
	checkCount(t, c, "SELECT count(*) FROM backups", 7)

	// A matching filename is not evidence of ownership. Protect edits in
	// place, replacements, symlinks and files with another hard link.
	foreign := filepath.Join(root, backupName(randomID()))
	writeFixture(t, foreign, []byte("foreign"))
	writeFixture(t, names[1], []byte("edited"))
	if err := os.Remove(names[2]); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, names[2], []byte("replacement"))
	if err := os.Remove(names[3]); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(foreign, names[3]); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(names[4], filepath.Join(root, "another-link")); err != nil {
		t.Fatal(err)
	}
	if err := c.SetBackupRetention(2); err != nil {
		t.Fatal(err)
	}
	if err := c.SetBackupRetention(0); err == nil {
		t.Fatal("accepted zero backups")
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	c = newStore(t, root)
	if keep, err := c.BackupRetention(); err != nil || keep != 2 {
		t.Fatal(keep, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Backup(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	exists(names[5])
	exists(names[6])
	newest := backup()
	content(t, foreign, "foreign")
	content(t, names[1], "edited")
	content(t, names[2], "replacement")
	if target, err := os.Readlink(names[3]); err != nil || target != foreign {
		t.Fatal(target, err)
	}
	exists(names[4])
	missing(t, names[5])
	missing(t, names[6])
	exists(names[7])
	exists(newest)
	checkCount(t, c, "SELECT count(*) FROM backups", 2)
}

func TestRetentionMigrationFromV1(t *testing.T) {
	root := t.TempDir()
	c := newStore(t, root)
	// Simulate a v1 catalog with an installed model and an untracked backup.
	l := testLibrary(t)
	q := queue(t, l, c, full)
	installSelection(t, q, selection())
	q.Close()
	old, err := c.Backup(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, c, "DROP TABLE adoption; DROP TABLE import_config; DROP TABLE deletions; DROP TABLE settings; DROP TABLE api_keys; DROP TABLE verify_settings; DROP TABLE verification; DROP TABLE skipped; DROP TABLE event_keys; DROP TABLE outbox; DROP TABLE candidates; DROP TABLE update_settings; DROP TABLE backups; DROP TABLE backup_settings; PRAGMA user_version=1")
	c.Close()

	c = newStore(t, root)
	checkCount(t, c, "PRAGMA user_version", 8)
	checkCount(t, c, "SELECT count(*) FROM models", 1)
	if err := c.SetBackupRetention(1); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := c.Backup(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	checkCount(t, c, "SELECT count(*) FROM backups", 1)
	if _, err := os.Stat(old); err != nil {
		t.Fatal("untracked v1 backup removed", err)
	}
}
