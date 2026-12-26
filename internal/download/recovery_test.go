package download

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
)

func revisionSelection() hub.Selection {
	s := selection()
	s.Revision.Ref = "release/v2"
	s.ChoiceIDs = []string{"Q4_K_M/model.gguf"}
	s.Explicit = []string{"extras/imatrix.dat"}
	for _, p := range []string{s.ChoiceIDs[0], s.Explicit[0]} {
		f := s.Files[0]
		f.Path = p
		s.Files = append(s.Files, f)
		s.Bytes += f.Size
	}
	s.Files = s.Files[1:]
	return s
}

func TestRestoreAfterPoolLoss(t *testing.T) {
	l, root := testLibrary(t), t.TempDir()
	c := newStore(t, root)
	q := queue(t, l, c, full)
	want := revisionSelection()
	installSelection(t, q, want)
	q.Close()
	c.Close()
	// The old mount, including every manifest, is unreachable.
	if err := os.Rename(l.dir.Name(), l.dir.Name()+".lost"); err != nil {
		t.Fatal(err)
	}
	c = newStore(t, root)
	plans, err := c.RestorePlan()
	if err != nil || !reflect.DeepEqual(plans, []hub.Selection{want}) {
		t.Fatal(plans, err)
	}
	empty := t.TempDir()
	preview := previewFixture(t, empty)
	if _, err = c.replace(empty, preview, randomID(), describe); !errors.Is(err, ErrStorage) {
		t.Fatal(err)
	}
	missing(t, filepath.Join(empty, marker))
	id, err := c.replace(empty, preview, l.id, describe)
	if err != nil || id == l.id {
		t.Fatal(id, err)
	}
	next := reopen(t, empty, id)
	q = queue(t, next, c, full)
	if len(q.Jobs()) != 0 {
		t.Fatal("old inode claims followed to replacement")
	}
	space, err := q.Preflight(plans[0])
	if err != nil || space.Remaining != uint64(want.Bytes) {
		t.Fatal(space, err)
	}
	j := installSelection(t, q, plans[0])
	if j.Revision.SHA != commit || j.Items[0].Destination != modelDir(want.Revision)+"/model.gguf" {
		t.Fatal(j)
	}
	for _, it := range j.Items {
		content(t, filepath.Join(empty, it.Destination), data)
	}
	m, err := c.Installed(modelDir(want.Revision))
	if err != nil || m.Library != id {
		t.Fatal(m, err)
	}
}

func TestRebuildFromManifests(t *testing.T) {
	l, c := testLibrary(t), newStore(t, t.TempDir())
	q := queue(t, l, c, full)
	installSelection(t, q, selection())
	installSelection(t, q, revisionSelection())
	q.Close()
	want, err := c.RestorePlan()
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	writeFixture(t, filepath.Join(l.dir.Name(), "owner", "unmanaged", "example"), []byte("leave me"))
	writeFixture(t, filepath.Join(l.dir.Name(), "org", ".DS_Store"), []byte("clutter"))
	if err := os.Symlink(t.TempDir(), filepath.Join(l.dir.Name(), "link")); err != nil {
		t.Fatal(err)
	}
	for _, verify := range []bool{false, true} {
		fresh := newStore(t, t.TempDir())
		report, err := fresh.rebuild(l, verify)
		if err != nil || report.Models != 2 || report.FilesChecked != 3 || len(report.HashMismatches) != 0 {
			t.Fatal(report, err)
		}
		expected := 0
		if verify {
			expected = 3
		}
		if report.HashesChecked != expected {
			t.Fatal(report)
		}
		got, err := fresh.RestorePlan()
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatal(got, err)
		}
		p, err := fresh.Pairing()
		if err != nil || p.Library != l.id {
			t.Fatal(p, err)
		}
		checkCount(t, fresh, "SELECT count(*) FROM files", 3)
		checkCount(t, fresh, "SELECT count(*) FROM jobs", 0)
		if _, err = fresh.rebuild(l, false); !errors.Is(err, ErrConflict) {
			t.Fatal("overwrote existing catalog", err)
		}
	}
}

func TestRebuildSkipsDamagedModel(t *testing.T) {
	l, c := testLibrary(t), newStore(t, t.TempDir())
	q := queue(t, l, c, full)
	j := installSelection(t, q, selection())
	good := revisionSelection()
	installSelection(t, q, good)
	q.Close()
	c.Close()
	manifestPath := filepath.Join(filepath.Dir(final(l)), manifestName)
	writeManifest := func(m Manifest) {
		t.Helper()
		raw, err := m.encode()
		if err != nil {
			t.Fatal(err)
		}
		writeFixture(t, manifestPath, raw)
	}
	check := func(verify bool, reason string) RebuildReport {
		t.Helper()
		fresh := newStore(t, t.TempDir())
		report, err := fresh.rebuild(l, verify)
		if err != nil || report.Models != 1 || len(report.Skipped) != 1 || report.Skipped[0].Folder != "org/model" ||
			!strings.Contains(report.Skipped[0].Reason, reason) {
			t.Fatalf("expected skip for %q, got %+v, %v", reason, report, err)
		}
		checkCount(t, fresh, "SELECT count(*) FROM pairing", 1)
		checkCount(t, fresh, "SELECT count(*) FROM files", len(good.Files))
		got, err := fresh.RestorePlan()
		if err != nil || !reflect.DeepEqual(got, []hub.Selection{good}) {
			t.Fatal(got, err)
		}
		return report
	}
	if err := os.Remove(final(l)); err != nil {
		t.Fatal(err)
	}
	check(false, "missing file")
	writeFixture(t, final(l), []byte("short"))
	check(false, "size mismatch")
	writeFixture(t, final(l), []byte(strings.Repeat("x", len(data))))
	report := check(true, "hash mismatch")
	if report.HashesChecked != 3 || !slices.Equal(report.HashMismatches, []string{j.Items[0].Destination}) {
		t.Fatal(report)
	}
	writeFixture(t, final(l), []byte(data))
	m := j.manifest()
	m.Library = randomID()
	writeManifest(m)
	check(false, "wrong library")
	m = j.manifest()
	m.Files[0].Destination = "../../secret"
	writeManifest(m)
	check(false, "invalid manifest")
	writeFixture(t, manifestPath, []byte("{"))
	check(false, "invalid manifest")
	writeManifest(j.manifest())
	if err := os.Remove(final(l)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(l.dir.Name(), marker), final(l)); err != nil {
		t.Fatal(err)
	}
	check(false, ErrConflict.Error())
}

func TestRebuildAbortsOnDatabaseFailure(t *testing.T) {
	l, c := testLibrary(t), newStore(t, t.TempDir())
	q := queue(t, l, c, full)
	installSelection(t, q, selection())
	q.Close()
	fresh := newStore(t, t.TempDir())
	mustExec(t, fresh, `CREATE TRIGGER fail_rebuild BEFORE INSERT ON files
		BEGIN SELECT RAISE(ABORT,'write failure'); END`)
	report, err := fresh.rebuild(l, false)
	if err == nil || !strings.Contains(err.Error(), "write failure") || report.Models != 0 || len(report.Skipped) != 0 {
		t.Fatal(report, err)
	}
	checkCount(t, fresh, "SELECT count(*) FROM models", 0)
	checkCount(t, fresh, "SELECT count(*) FROM pairing", 0)
}

func TestOnlineBackupRoundTrip(t *testing.T) {
	l, root := testLibrary(t), t.TempDir()
	c := newStore(t, root)
	q := queue(t, l, c, full)
	s := revisionSelection()
	j := installSelection(t, q, s)
	// Keep committed frames in the live WAL. Reopening just the backup
	// must recover those frames and exclude subsequent commits.
	mustExec(t, c, "PRAGMA wal_autocheckpoint=0")
	mustExec(t, c, "UPDATE models SET pinned=1")
	if st, err := os.Stat(filepath.Join(root, catalogName+"-wal")); err != nil || st.Size() == 0 {
		t.Fatal(st, err)
	}
	name, err := c.Backup(t.Context())
	if err != nil || filepath.Dir(name) != root {
		t.Fatal(name, err)
	}
	missing(t, name+"-wal")
	missing(t, name+"-shm")
	installSelection(t, q, selection())
	checkCount(t, c, "SELECT count(*) FROM models", 2)
	restored := t.TempDir()
	if err := os.Rename(name, filepath.Join(restored, catalogName)); err != nil {
		t.Fatal(err)
	}
	copy := newStore(t, restored)
	checkCount(t, copy, "SELECT count(*) FROM models WHERE pinned", 1)
	checkCount(t, copy, "SELECT count(*) FROM files", 2)
	got, err := copy.RestorePlan()
	if err != nil || !reflect.DeepEqual(got, []hub.Selection{s}) {
		t.Fatal(got, err)
	}
	p, err := copy.Pairing()
	if err != nil || p.Library != l.id {
		t.Fatal(p, err)
	}
	jobs, err := copy.Load()
	if err != nil || len(jobs) != 1 || jobs[0].ID != j.ID || jobs[0].State != Complete {
		t.Fatal(jobs, err)
	}
	var integrity string
	if err := copy.db.QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatal(integrity, err)
	}
}
