package download

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"golang.org/x/sys/unix"
)

const deleteFolder = "org/model"

func installedForDelete(t *testing.T) *stagedFixture {
	t.Helper()
	s := stageSetup(t)
	sel := selection()
	sel.Files = []hub.File{testFile("config.json", "original"), testFile("weights/model.safetensors", "original")}
	installSelection(t, s.q, sel)
	return s
}

func reviewDelete(t *testing.T, q *Queue) DeletePlan {
	t.Helper()
	p, err := q.PreviewDelete(deleteFolder)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDeleteListedFiles(t *testing.T) {
	for _, keep := range []bool{false, true} {
		t.Run(fmt.Sprint("unknown=", keep), func(t *testing.T) {
			s := installedForDelete(t)
			root := filepath.Join(s.l.dir.Name(), deleteFolder)
			var unknown []string
			if keep {
				for _, path := range []string{".DS_Store", "weights/notes.txt"} {
					if err := os.WriteFile(filepath.Join(root, path), []byte("extra"), 0600); err != nil {
						t.Fatal(err)
					}
					unknown = append(unknown, deleteFolder+"/"+path)
				}
				if err := os.Symlink(t.TempDir(), root+"/personal"); err != nil {
					t.Fatal(err)
				}
				unknown = append(unknown, deleteFolder+"/personal")
				slices.Sort(unknown)
			}
			p := reviewDelete(t, s.q)
			mf, err := os.Stat(root + "/" + manifestName)
			if err != nil {
				t.Fatal(err)
			}
			if len(p.Files) != 3 || p.Bytes != mf.Size()+16 || p.Files[2].Path != deleteFolder+"/"+manifestName || !slices.Equal(p.Unknown, unknown) {
				t.Fatal(p)
			}
			var held *os.File
			if keep {
				held, err = os.Open(root + "/config.json")
				if err != nil {
					t.Fatal(err)
				}
				defer held.Close()
			}
			// File lengths never get credited to available storage.
			calls := 0
			s.q.free = func() (uint64, error) {
				calls++
				if !keep && calls > 1 {
					return uint64(100 + p.Bytes), nil
				}
				return 100, nil
			}
			result, err := s.q.DeleteModel(p)
			if err != nil || !slices.Equal(result.Unknown, unknown) || result.DelayedSpace != keep {
				t.Fatal(result, err)
			}
			for _, f := range p.Files {
				missing(t, filepath.Join(s.l.dir.Name(), f.Path))
			}
			if keep {
				content(t, root+"/.DS_Store", "extra")
				content(t, root+"/weights/notes.txt", "extra")
				if _, err := os.Readlink(root + "/personal"); err != nil {
					t.Fatal(err)
				}
				if raw, err := io.ReadAll(held); err != nil || string(raw) != "original" {
					t.Fatal(string(raw), err)
				}
			} else {
				missing(t, root)
			}
			if m, err := s.c.Installed(deleteFolder); err != nil || m != nil {
				t.Fatal(m, err)
			}
			var files int
			if err := s.c.db.QueryRow("SELECT count(*) FROM files").Scan(&files); err != nil || files != 0 {
				t.Fatal(files, err)
			}
			if _, err := s.q.DeleteModel(p); err == nil {
				t.Fatal("replay succeeded")
			}
		})
	}
}

func TestDeleteRechecksOwnership(t *testing.T) {
	for _, what := range []string{"manifest", "catalog", "content", "replacement", "extra", "storage"} {
		t.Run(what, func(t *testing.T) {
			s := installedForDelete(t)
			p := reviewDelete(t, s.q)
			root := filepath.Join(s.l.dir.Name(), deleteFolder)
			file := root + "/weights/model.safetensors"
			var err error
			switch what {
			case "manifest":
				err = os.WriteFile(root+"/"+manifestName, []byte("{}"), 0600)
			case "catalog":
				mustExec(t, s.c, "DELETE FROM files WHERE path='config.json'")
			case "content":
				err = os.WriteFile(file, []byte("tampered"), 0600)
			case "replacement":
				if err = os.Rename(file, file+".bak"); err != nil {
					t.Fatal(err)
				}
				err = os.WriteFile(file, []byte("original"), 0600)
			case "extra":
				err = os.WriteFile(root+"/more.txt", nil, 0600)
			case "storage":
				err = os.Remove(filepath.Join(s.l.dir.Name(), ".hfmm-root"))
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.q.DeleteModel(p); err == nil {
				t.Fatal("unsafe delete")
			}
			content(t, root+"/config.json", "original")
			if _, err := os.Stat(file); err != nil {
				t.Fatal(err)
			}
			if len(s.q.Deleting()) != 0 {
				t.Fatal("unexpected journal")
			}
		})
	}
}

func TestDeleteBlockedByWork(t *testing.T) {
	s := stageSetup(t)
	id := s.stage(t, deleteFolder)
	if _, err := s.q.PreviewDelete(deleteFolder); !errors.Is(err, ErrDeleteStage) {
		t.Fatal(err)
	}
	for _, state := range []State{Queued, Transferring, Paused, Failed} {
		s.q.mu.Lock()
		s.q.jobs[id].State = state
		s.q.mu.Unlock()
		if _, err := s.q.PreviewDelete(deleteFolder); !errors.Is(err, ErrDeleteJob) {
			t.Fatal(state, err)
		}
	}
	s.q.mu.Lock()
	s.q.jobs[id].State = Staged
	s.q.mu.Unlock()
	s.q.rename = func(int, string, int, string, uint) error { return unix.EIO }
	if _, err := s.q.swap(id, false); !errors.Is(err, unix.EIO) {
		t.Fatal(err)
	}
	if _, err := s.q.PreviewDelete(deleteFolder); !errors.Is(err, ErrDeleteSwap) {
		t.Fatal(err)
	}
}

func TestDeleteRestart(t *testing.T) {
	// Stop after each unlink but before its checkpoint, or inside the
	// transaction after DELETE FROM models but before the receipt commits.
	for step := 1; step <= 4; step++ {
		t.Run(fmt.Sprint(step), func(t *testing.T) {
			s := installedForDelete(t)
			p := reviewDelete(t, s.q)
			when := fmt.Sprintf("next ON deletions WHEN NEW.next=%d", step)
			if step == 4 {
				when = "completed ON deletions"
			}
			mustExec(t, s.c, "CREATE TRIGGER stop BEFORE UPDATE OF "+when+" BEGIN SELECT RAISE(ABORT,'stop'); END")
			if _, err := s.q.DeleteModel(p); !errors.Is(err, ErrDeleteInterrupted) {
				t.Fatal(err)
			}
			if step < 3 {
				if _, err := os.Stat(filepath.Join(s.l.dir.Name(), deleteFolder, manifestName)); err != nil {
					t.Fatal(err)
				}
			}
			s.q.Close()
			root := s.c.dir.Name()
			s.c.Close()
			c := newStore(t, root)
			mustExec(t, c, "DROP TRIGGER stop")
			q := queue(t, reopen(t, s.l.dir.Name(), s.l.id), c, full)
			if !slices.Equal(q.Deleting(), []string{deleteFolder}) {
				t.Fatal(q.Deleting())
			}
			if _, err := q.Preflight(selection()); !errors.Is(err, ErrDeleteInterrupted) {
				t.Fatal(err)
			}
			if m, err := c.Installed(deleteFolder); err != nil || m == nil {
				t.Fatal(m, err)
			}
			if models, err := c.Tracked(); err != nil || len(models) != 0 {
				t.Fatal(models, err)
			}
			again := reviewDelete(t, q)
			if !again.Resume || len(again.Files) != max(0, 3-step) {
				t.Fatal(again)
			}
			if _, err := q.DeleteModel(again); err != nil {
				t.Fatal(err)
			}
			if m, err := c.Installed(deleteFolder); err != nil || m != nil || len(q.Deleting()) != 0 {
				t.Fatal(m, err)
			}
			missing(t, filepath.Join(s.l.dir.Name(), deleteFolder))
		})
	}
}

func TestDeleteConfirmationDuringAddition(t *testing.T) {
	l, c := testLibrary(t), newStore(t, t.TempDir())
	started := make(chan struct{}, 1)
	q := queue(t, l, c, func(w http.ResponseWriter, r *http.Request) {
		if filepath.Base(r.URL.Path) == "extra.safetensors" {
			select {
			case started <- struct{}{}:
			default:
			}
			stalled(w, r)
			return
		}
		full(w, r)
	})
	installSelection(t, q, selection())
	p := reviewDelete(t, q)
	extra := selection()
	extra.Files[0].Path = "extra.safetensors"
	id, err := q.Enqueue(extra)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("addition did not start")
	}
	if _, err := q.DeleteModel(p); !errors.Is(err, ErrDeleteJob) {
		t.Fatal(err)
	}
	if _, err := q.PreviewDelete(deleteFolder); !errors.Is(err, ErrDeleteJob) {
		t.Fatal(err)
	}
	content(t, final(l), data)
	if err := q.Cancel(id); err != nil {
		t.Fatal(err)
	}
	wait(t, q, id, Canceled)
	if _, err := q.DeleteModel(reviewDelete(t, q)); err != nil {
		t.Fatal(err)
	}
	missing(t, final(l))
}

func TestDeleteResumePreservesRecreatedPath(t *testing.T) {
	s := installedForDelete(t)
	p := reviewDelete(t, s.q)
	// The first unlink is checkpointed. A new user file at the old path
	// must never be mistaken for part of the remaining work.
	mustExec(t, s.c, "CREATE TRIGGER stop BEFORE UPDATE OF next ON deletions WHEN NEW.next=2 BEGIN SELECT RAISE(ABORT,'stop'); END")
	if _, err := s.q.DeleteModel(p); !errors.Is(err, ErrDeleteInterrupted) {
		t.Fatal(err)
	}
	mustExec(t, s.c, "DROP TRIGGER stop")
	oldPath := filepath.Join(s.l.dir.Name(), p.Files[0].Path)
	if err := os.WriteFile(oldPath, []byte("personal"), 0600); err != nil {
		t.Fatal(err)
	}
	resume := reviewDelete(t, s.q)
	if !slices.Equal(resume.Unknown, []string{p.Files[0].Path}) {
		t.Fatal(resume)
	}
	if _, err := s.q.DeleteModel(resume); err != nil {
		t.Fatal(err)
	}
	content(t, oldPath, "personal")
}

func TestDeletePermissionMigration(t *testing.T) {
	c := newStore(t, t.TempDir())
	a := &Access{c: c}
	secret, err := a.CreateKey("existing", "manage", true, false)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, c, "DROP TABLE adoption; DROP TABLE import_config; ALTER TABLE api_keys DROP COLUMN imports; ALTER TABLE api_keys DROP COLUMN deletes; ALTER TABLE deletions DROP COLUMN quarantine; PRAGMA user_version=6")
	if err = c.migrate(nil); err != nil {
		t.Fatal(err)
	}
	k, err := a.Authenticate(secret)
	if err != nil || !k.Swaps || k.Deletes || k.Imports {
		t.Fatal(k, err)
	}
	if _, err = a.CreateKey("bad", "read", false, true); !errors.Is(err, ErrState) {
		t.Fatal(err)
	}
}

func TestDeleteQuarantineRace(t *testing.T) {
	for _, replace := range []bool{false, true} {
		t.Run(fmt.Sprint("replace=", replace), func(t *testing.T) {
			s := installedForDelete(t)
			p := reviewDelete(t, s.q)
			file := filepath.Join(s.l.dir.Name(), p.Files[0].Path)
			var hidden string
			s.q.rename = func(a int, from string, b int, to string, flags uint) error {
				if flags != unix.RENAME_NOREPLACE || a != b || to[0] != '.' {
					t.Fatal("unsafe rename")
				}
				hidden = filepath.Join(filepath.Dir(file), to)
				if replace {
					if err := os.Rename(file, file+".saved"); err != nil {
						t.Fatal(err)
					}
				}
				if err := os.WriteFile(file, []byte("client edit"), 0600); err != nil {
					t.Fatal(err)
				}
				return unix.Renameat2(a, from, b, to, flags)
			}
			if _, err := s.q.DeleteModel(p); !errors.Is(err, ErrDeleteChanged) || hidden == "" {
				t.Fatal(err)
			}
			content(t, file, "client edit")
			missing(t, hidden)
			content(t, filepath.Join(s.l.dir.Name(), p.Files[1].Path), "original")
		})
	}
}

func TestDeleteQuarantineResume(t *testing.T) {
	for _, mode := range []string{"before checkpoint", "after checkpoint", "removed parent", "removed file", "lost mount"} {
		t.Run(mode, func(t *testing.T) {
			s := installedForDelete(t)
			p := reviewDelete(t, s.q)
			if mode == "after checkpoint" {
				// Simulate a crash by losing the mount on the check just before unlink.
				s.q.rename = func(a int, from string, b int, to string, flags uint) error {
					err := unix.Renameat2(a, from, b, to, flags)
					s.l.lost.Store(true)
					return err
				}
			} else {
				mustExec(t, s.c, "CREATE TRIGGER stop BEFORE UPDATE OF quarantine ON deletions WHEN OLD.quarantine IS NOT NULL BEGIN SELECT RAISE(ABORT,'stop'); END")
			}
			if _, err := s.q.DeleteModel(p); !errors.Is(err, ErrDeleteInterrupted) {
				t.Fatal(err)
			}
			root := s.l.dir.Name()
			missing(t, filepath.Join(root, p.Files[0].Path))
			s.q.Close()
			mustExec(t, s.c, "DROP TRIGGER IF EXISTS stop")
			l := reopen(t, root, s.l.id)
			var remounted atomic.Bool
			l.probe = func(f *os.File) (Mount, error) {
				m, e := describe(f)
				if remounted.Load() {
					m.ID++
				}
				return m, e
			}
			q := queue(t, l, s.c, full)
			if mode == "removed file" {
				if err := os.Remove(filepath.Join(root, p.Files[1].Path)); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "removed parent" || mode == "lost mount" {
				if err := os.RemoveAll(filepath.Join(root, "org")); err != nil {
					t.Fatal(err)
				}
				if mode == "lost mount" {
					remounted.Store(true)
					if _, err := q.PreviewDelete(deleteFolder); !errors.Is(err, ErrStorage) {
						t.Fatal(err)
					}
					if len(q.Deleting()) != 1 {
						t.Fatal("lost journal")
					}
					return
				}
			}
			again := reviewDelete(t, q)
			if mode != "removed parent" && (!again.moved || len(again.Unknown) > 0) {
				t.Fatal(again)
			}
			if _, err := q.DeleteModel(again); err != nil {
				t.Fatal(err)
			}
			missing(t, filepath.Join(root, deleteFolder))
			if mode == "removed parent" {
				missing(t, filepath.Join(root, "org"))
			}
		})
	}
}

func TestCleanupQuarantineRetry(t *testing.T) {
	s := installedForDelete(t)
	p := reviewDelete(t, s.q)
	name := filepath.Base(p.Files[0].Path)
	owner := p.journal.Owners[0]
	var hidden string
	s.q.rename = func(a int, from string, b int, to string, flags uint) error {
		hidden = filepath.Join(s.l.dir.Name(), deleteFolder, to)
		if err := unix.Renameat2(a, from, b, to, flags); err != nil {
			return err
		}
		return unix.EIO
	}
	if err := s.q.unlinkOwned(deleteFolder, name, owner); !errors.Is(err, unix.EIO) {
		t.Fatal(err)
	}
	content(t, hidden, "original")
	s.q.rename = unix.Renameat2
	for _, edit := range []string{"original", "modified"} {
		if err := os.WriteFile(hidden, []byte(edit), 0600); err != nil {
			t.Fatal(err)
		}
		if err := s.q.unlinkOwned(deleteFolder, name, owner); !errors.Is(err, ErrQuarantineConflict) {
			t.Fatal(err)
		}
		content(t, hidden, edit)
	}
	original := filepath.Join(s.l.dir.Name(), deleteFolder, name)
	if err := os.WriteFile(original, []byte("occupied"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.q.unlinkOwned(deleteFolder, name, owner); !errors.Is(err, ErrQuarantineConflict) {
		t.Fatal(err)
	}
	content(t, hidden, "modified")
	content(t, original, "occupied")
}

func TestCleanupQuarantineRace(t *testing.T) {
	for _, suffix := range []string{".old", ".part"} {
		t.Run(suffix, func(t *testing.T) {
			s := stageSetup(t)
			id := s.stage(t, deleteFolder)
			var changed string
			s.q.rename = func(a int, from string, b int, to string, flags uint) error {
				if filepath.Ext(from) == suffix && filepath.Ext(to) == ".remove" {
					changed = filepath.Join(s.l.dir.Name(), deleteFolder, from)
					if err := os.WriteFile(changed, []byte("client edit"), 0600); err != nil {
						return err
					}
				}
				return unix.Renameat2(a, from, b, to, flags)
			}
			var err error
			if suffix == ".old" {
				_, err = s.q.swap(id, false)
			} else {
				err = s.q.Discard(id)
			}
			if !errors.Is(err, ErrConflict) || changed == "" {
				t.Fatal(err, changed)
			}
			content(t, changed, "client edit")
		})
	}
}

func editAndResetTime(t *testing.T, file string) string {
	t.Helper()
	st, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	raw[0] ^= 1
	if err = os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Chtimes(file, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(file)
	if err != nil || !os.SameFile(st, after) || st.Size() != after.Size() || !after.ModTime().Equal(st.ModTime()) {
		t.Fatal("unexpected metadata", err)
	}
	return string(raw)
}

func TestDeleteRestoredMtime(t *testing.T) {
	for _, target := range []string{"config.json", manifestName} {
		t.Run(target, func(t *testing.T) {
			s := installedForDelete(t)
			p := reviewDelete(t, s.q)
			file := filepath.Join(s.l.dir.Name(), deleteFolder, target)
			var edited string
			s.q.rename = func(a int, from string, b int, to string, flags uint) error {
				if from == target {
					edited = editAndResetTime(t, file)
				}
				return unix.Renameat2(a, from, b, to, flags)
			}
			if _, err := s.q.DeleteModel(p); !errors.Is(err, ErrQuarantineRestored) || edited == "" {
				t.Fatal(err)
			}
			content(t, file, edited)
		})
	}
}

func TestReconcileChangedQuarantine(t *testing.T) {
	for _, mode := range []string{"same size", "size", "identity", "occupied", "after checkpoint"} {
		t.Run(mode, func(t *testing.T) {
			s := installedForDelete(t)
			p := reviewDelete(t, s.q)
			root := s.l.dir.Name()
			original := filepath.Join(root, p.Files[0].Path)
			var hidden string
			s.q.rename = func(a int, from string, b int, to string, flags uint) error {
				hidden = filepath.Join(filepath.Dir(original), to)
				if err := unix.Renameat2(a, from, b, to, flags); err != nil {
					return err
				}
				if mode == "after checkpoint" {
					s.l.lost.Store(true)
					return nil
				}
				return unix.EIO
			}
			if _, err := s.q.DeleteModel(p); !errors.Is(err, ErrDeleteInterrupted) {
				t.Fatal(err)
			}
			s.q.Close()
			edited := "modified longer"
			switch mode {
			case "same size", "after checkpoint":
				edited = editAndResetTime(t, hidden)
			case "identity":
				if err := os.Rename(hidden, hidden+".saved"); err != nil {
					t.Fatal(err)
				}
				edited = "original"
				fallthrough
			default:
				if err := os.WriteFile(hidden, []byte(edited), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "occupied" {
				if err := os.WriteFile(original, []byte("occupied"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			q := queue(t, reopen(t, root, s.l.id), s.c, full)
			before := deletionSnapshot(t, s.c.db)
			plan, err := q.PreviewDelete(deleteFolder)
			if before != deletionSnapshot(t, s.c.db) {
				t.Fatal("preview wrote deletion journal")
			}
			content(t, hidden, edited)
			if mode == "occupied" {
				if !errors.Is(err, ErrQuarantineConflict) {
					t.Fatal(err)
				}
				content(t, original, "occupied")
				content(t, hidden, edited)
			} else {
				missing(t, original)
				if err != nil || plan.Recovery == nil || plan.Recovery.Original != p.Files[0].Path || filepath.Join(root, plan.Recovery.Hidden) != hidden {
					t.Fatal(plan, err)
				}
				if _, err = q.DeleteModel(plan); !errors.Is(err, ErrDeleteChanged) {
					t.Fatal("accepted recovery as delete", err)
				}
				if mode == "size" {
					edited = editAndResetTime(t, hidden)
					if err = q.RestoreQuarantine(plan); !errors.Is(err, ErrDeleteChanged) {
						t.Fatal("accepted stale approval", err)
					}
					missing(t, original)
					plan = reviewDelete(t, q)
				}
				if err = q.RestoreQuarantine(plan); err != nil {
					t.Fatal(err)
				}
				if before != deletionSnapshot(t, s.c.db) {
					t.Fatal("restoration advanced journal")
				}
				content(t, original, edited)
				missing(t, hidden)
			}
			content(t, filepath.Join(root, p.Files[1].Path), "original")
			checkCount(t, s.c, "SELECT next FROM deletions", 0)
		})
	}
}

func TestCleanupRestoreOccupied(t *testing.T) {
	s := installedForDelete(t)
	p := reviewDelete(t, s.q)
	original := filepath.Join(s.l.dir.Name(), p.Files[0].Path)
	var hidden string
	s.q.rename = func(a int, from string, b int, to string, flags uint) error {
		hidden = filepath.Join(filepath.Dir(original), to)
		if err := unix.Renameat2(a, from, b, to, flags); err != nil {
			return err
		}
		if err := os.WriteFile(hidden, []byte("edited during cleanup"), 0600); err != nil {
			return err
		}
		return os.WriteFile(original, []byte("occupied"), 0600)
	}
	if err := s.q.unlinkOwned(deleteFolder, filepath.Base(original), p.journal.Owners[0]); !errors.Is(err, ErrQuarantineConflict) || !errors.Is(err, unix.EEXIST) {
		t.Fatal(err)
	}
	content(t, original, "occupied")
	content(t, hidden, "edited during cleanup")
}

func deletionSnapshot(t *testing.T, db *sql.DB) string {
	t.Helper()
	var raw string
	if err := db.QueryRow("SELECT hex(journal)||':'||next||':'||hex(quarantine)||':'||ifnull(completed,'pending') FROM deletions").Scan(&raw); err != nil {
		t.Fatal(err)
	}
	return raw
}
func FixtureDeletionSnapshot(t *testing.T, r *Runtime) string {
	return deletionSnapshot(t, r.catalog.db)
}
func FixtureStopQuarantine(t *testing.T, r *Runtime) {
	mustExec(t, r.catalog, "CREATE TRIGGER stop BEFORE UPDATE OF quarantine ON deletions WHEN OLD.quarantine IS NOT NULL BEGIN SELECT RAISE(ABORT,'stop'); END")
}

func TestCleanupRestoredMtime(t *testing.T) {
	for _, suffix := range []string{".old", ".part"} {
		t.Run(suffix, func(t *testing.T) {
			s := stageSetup(t)
			id := s.stage(t, deleteFolder)
			var file, edited string
			s.q.rename = func(a int, from string, b int, to string, flags uint) error {
				if filepath.Ext(from) == suffix && filepath.Ext(to) == ".remove" {
					file = filepath.Join(s.l.dir.Name(), deleteFolder, from)
					st, e := os.Stat(file)
					if e != nil {
						return e
					}
					raw, e := os.ReadFile(file)
					if e != nil {
						return e
					}
					raw[0] ^= 1
					edited = string(raw)
					if e = os.WriteFile(file, raw, 0600); e != nil {
						return e
					}
					if e = os.Chtimes(file, st.ModTime(), st.ModTime()); e != nil {
						return e
					}
				}
				return unix.Renameat2(a, from, b, to, flags)
			}
			var err error
			if suffix == ".old" {
				_, err = s.q.swap(id, false)
			} else {
				err = s.q.Discard(id)
			}
			if !errors.Is(err, ErrConflict) || edited == "" {
				t.Fatal(err)
			}
			content(t, file, edited)
		})
	}
}

func TestPartialCleanupRestoredMtime(t *testing.T) {
	s := installedForDelete(t)
	p := reviewDelete(t, s.q)
	file := filepath.Join(s.l.dir.Name(), p.Files[0].Path)
	var edited string
	s.q.rename = func(a int, from string, b int, to string, flags uint) error {
		edited = editAndResetTime(t, file)
		return unix.Renameat2(a, from, b, to, flags)
	}
	if err := s.q.unlinkOwned(deleteFolder, filepath.Base(file), p.journal.Owners[0]); !errors.Is(err, ErrConflict) || edited == "" {
		t.Fatal(err)
	}
	content(t, file, edited)
}
