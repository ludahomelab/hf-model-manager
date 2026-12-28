package download

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"golang.org/x/sys/unix"
)

const updatedSHA = "2222222222222222222222222222222222222222"

func testFile(name, body string) hub.File {
	f := document([]byte(body))
	f.Path = name
	return f
}

type stagedFixture struct {
	l        *Library
	c        *Catalog
	q        *Queue
	requests atomic.Int32
}

func stageSetup(t *testing.T) *stagedFixture {
	s := &stagedFixture{l: testLibrary(t), c: newStore(t, t.TempDir())}
	s.q = queue(t, s.l, s.c, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, updatedSHA) {
			s.requests.Add(1)
			if strings.HasSuffix(r.URL.Path, "config.json") {
				t.Error("downloaded unchanged file")
			}
			fmt.Fprint(w, "updated")
		} else {
			fmt.Fprint(w, "original")
		}
	})
	return s
}
func (s *stagedFixture) stage(t *testing.T, folder string) string {
	t.Helper()
	sel := selection()
	sel.Revision.Repo = folder
	sel.ChoiceIDs = []string{"model.safetensors"}
	sel.Files = []hub.File{testFile("model.safetensors", "original"), testFile("config.json", "original"), testFile("old.txt", "original")}
	m := installSelection(t, s.q, sel).manifest()
	target := sel
	target.Revision.SHA = updatedSHA
	target.Files = []hub.File{testFile("model.safetensors", "updated"), sel.Files[1], testFile("new.txt", "updated")}
	candidate := Candidate{ID: randomID(), SHA: updatedSHA, Target: target}
	if err := s.c.record(TrackedModel{Installed: m}, &candidate); err != nil {
		t.Fatal(err)
	}
	id, err := s.q.Stage(folder, candidate.ID)
	if err != nil {
		t.Fatal(err)
	}
	wait(t, s.q, id, Staged)
	return id
}

func (s *stagedFixture) verify(t *testing.T, folder string, updated bool) {
	t.Helper()
	root := filepath.Join(s.l.dir.Name(), folder)
	sha, body, present, absent := commit, "original", "old.txt", "new.txt"
	if updated {
		sha, body, present, absent = updatedSHA, "updated", "new.txt", "old.txt"
	}
	content(t, root+"/model.safetensors", body)
	content(t, root+"/config.json", "original")
	content(t, root+"/"+present, body)
	missing(t, root+"/"+absent)
	m, err := s.c.Installed(folder)
	if err != nil || m == nil || m.Revision.SHA != sha {
		t.Fatal(m, err)
	}
	raw, _ := m.encode()
	content(t, root+"/"+manifestName, string(raw))
	files, err := os.ReadDir(root)
	if err != nil || len(files) != 4 {
		t.Fatal(files, err)
	}
}

func TestStageAndDiscard(t *testing.T) {
	s := stageSetup(t)
	id := s.stage(t, "org/model")
	if s.requests.Load() != 2 {
		t.Fatal("wrong transfer count")
	}
	content(t, final(s.l), "original")
	content(t, part(s.l, id), "updated")
	content(t, filepath.Join(s.l.dir.Name(), "org/model/old.txt"), "original")
	missing(t, filepath.Join(s.l.dir.Name(), "org/model/new.txt"))
	if s.q.Resume(id) == nil || s.q.Cancel(id) == nil {
		t.Fatal("ordinary controls changed stage")
	}
	if err := s.q.Discard(id); err != nil {
		t.Fatal(err)
	}
	s.verify(t, "org/model", false)
}

func TestSwapInterruptedAtEveryRename(t *testing.T) {
	// Notice, two originals, two promotions and the manifest pair. Inject
	// loss of the process on either side of the actual rename syscall.
	for _, rollback := range []bool{false, true} {
		for _, after := range []bool{false, true} {
			for step := 1; step <= 7; step++ {
				t.Run(fmt.Sprintf("step%d/after=%t/reverse=%t", step, after, rollback), func(t *testing.T) {
					s := stageSetup(t)
					id := s.stage(t, "org/model")
					n := 0
					s.q.rename = func(a int, b string, c int, d string, flags uint) error {
						n++
						if n == step && !after {
							return unix.EIO
						}
						if err := unix.Renameat2(a, b, c, d, flags); err != nil {
							return err
						}
						if n == step {
							return unix.EIO
						}
						return nil
					}
					if _, err := s.q.swap(id, false); !errors.Is(err, unix.EIO) {
						t.Fatal(n, err)
					}
					s.q.Close()
					root := s.c.dir.Name()
					s.c.Close()
					s.c = newStore(t, root)
					s.q = queue(t, reopen(t, s.l.dir.Name(), s.l.id), s.c, func(http.ResponseWriter, *http.Request) { t.Error("unexpected network") })
					j := wait(t, s.q, id, Swapping)
					if !j.Journal.Intent || j.Journal.Done != step-1 || s.q.Resume(id) == nil || s.q.Discard(id) == nil {
						t.Fatal(j)
					}
					if _, err := s.q.swap(id, rollback); err != nil {
						t.Fatal(err)
					}
					if rollback {
						wait(t, s.q, id, Staged)
						if err := s.q.Discard(id); err != nil {
							t.Fatal(err)
						}
					}
					s.verify(t, "org/model", !rollback)
				})
			}
		}
	}
}
func TestSwapBatchAndOpenReader(t *testing.T) {
	s := stageSetup(t)
	ids := []string{s.stage(t, "org/first"), s.stage(t, "org/second"), s.stage(t, "org/third")}
	old, err := os.Open(filepath.Join(s.l.dir.Name(), "org/first/model.safetensors"))
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	s.q.free = func() (uint64, error) { return 100, nil }
	s.q.rename = func(a int, b string, c int, d string, flags uint) error {
		if b == partName(ids[1], 0) {
			return unix.EXDEV
		}
		return unix.Renameat2(a, b, c, d, flags)
	}
	results := s.q.Swap(ids, false)
	if results[0].Problem != "" || !results[0].DelayedSpace || results[1].Problem == "" || results[2].Problem == "" {
		t.Fatal(results)
	}
	raw, err := io.ReadAll(old)
	if err != nil || string(raw) != "original" {
		t.Fatal(string(raw), err)
	}
	s.verify(t, "org/first", true)
	wait(t, s.q, ids[1], Swapping)
	wait(t, s.q, ids[2], Staged)
	if err = s.q.Discard(ids[2]); err != nil {
		t.Fatal(err)
	}
	s.verify(t, "org/third", false)
}

func TestSwapCatalogDecisionAndCleanupRecovery(t *testing.T) {
	for _, committed := range []bool{false, true} {
		t.Run(fmt.Sprint("committed=", committed), func(t *testing.T) {
			s := stageSetup(t)
			id := s.stage(t, "org/model")
			target := "models"
			if committed {
				target = "jobs WHEN json_extract(CAST(NEW.snapshot AS TEXT),'$.State')='complete'"
			}
			if _, err := s.c.db.Exec("CREATE TEMP TRIGGER fail BEFORE UPDATE ON " + target + " BEGIN SELECT RAISE(ABORT, 'interrupted'); END"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.q.swap(id, false); err == nil {
				t.Fatal("missing failure")
			}
			m, err := s.c.Installed("org/model")
			if err != nil || (m.Revision.SHA == updatedSHA) != committed {
				t.Fatal(m, err)
			}
			s.q.Close()
			root := s.c.dir.Name()
			s.c.Close()
			s.c = newStore(t, root)
			s.q = queue(t, reopen(t, s.l.dir.Name(), s.l.id), s.c, func(http.ResponseWriter, *http.Request) { t.Error("unexpected network") })
			d, err := s.q.Dashboard(1)
			if err != nil || len(d.Attention) != 1 {
				t.Fatal(d, err)
			}
			if committed {
				wait(t, s.q, id, Cleaning)
				if _, err = s.q.swap(id, true); !errors.Is(err, ErrState) {
					t.Fatal("reversed committed swap")
				}
			} else {
				wait(t, s.q, id, Swapping)
			}
			if _, err = s.q.swap(id, false); err != nil {
				t.Fatal(err)
			}
			s.verify(t, "org/model", true)
		})
	}
}

func TestNewSubdirectoryHiddenUntilSwap(t *testing.T) {
	s := stageSetup(t)
	sel := selection()
	sel.Files = []hub.File{testFile("unet/original.json", "original")}
	sel.Explicit = []string{"unet/original.json"}
	m := installSelection(t, s.q, sel).manifest()
	target := sel
	target.Revision.SHA = updatedSHA
	target.Files = append(target.Files, testFile("unet/nested/new.json", "updated"))
	v := Candidate{ID: randomID(), SHA: updatedSHA, Target: target}
	if err := s.c.record(TrackedModel{Installed: m}, &v); err != nil {
		t.Fatal(err)
	}
	for _, discard := range []bool{true, false} {
		id, err := s.q.Stage(m.Folder, v.ID)
		if err != nil {
			t.Fatal(err)
		}
		wait(t, s.q, id, Staged)
		dir := filepath.Join(s.l.dir.Name(), m.Folder, "unet/nested")
		missing(t, dir)
		if discard {
			if err = s.q.Discard(id); err != nil {
				t.Fatal(err)
			}
			missing(t, dir)
			continue
		}
		s.q.rename = func(a int, from string, b int, to string, flags uint) error {
			if err := unix.Renameat2(a, from, b, to, flags); err != nil {
				return err
			}
			if to == "new.json" {
				return unix.EIO
			}
			return nil
		}
		if _, err = s.q.swap(id, false); !errors.Is(err, unix.EIO) {
			t.Fatal(err)
		}
		if _, err = s.q.swap(id, false); err != nil {
			t.Fatal(err)
		}
		content(t, filepath.Join(dir, "new.json"), "updated")
	}
}

func TestSwapRefusesForeignFileBeforeMaintenance(t *testing.T) {
	s := stageSetup(t)
	id := s.stage(t, "org/model")
	name := filepath.Join(s.l.dir.Name(), "org/model/new.txt")
	if err := os.WriteFile(name, []byte("foreign"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.q.swap(id, false); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	wait(t, s.q, id, Staged)
	if err := s.q.Discard(id); err != nil {
		t.Fatal(err)
	}
	content(t, name, "foreign")
	content(t, final(s.l), "original")
}

func TestInterruptedRollback(t *testing.T) {
	s := stageSetup(t)
	id := s.stage(t, "org/model")
	for _, reverse := range []bool{false, true} {
		s.q.rename = func(a int, b string, c int, d string, flags uint) error {
			if err := unix.Renameat2(a, b, c, d, flags); err != nil {
				return err
			}
			if !reverse && d == manifestName || reverse && d == partName(id, 0) {
				return unix.EIO
			}
			return nil
		}
		if _, err := s.q.swap(id, reverse); !errors.Is(err, unix.EIO) {
			t.Fatal(reverse, err)
		}
	}
	s.q.Close()
	s.q = queue(t, s.l, s.c, func(http.ResponseWriter, *http.Request) { t.Error("unexpected network") })
	if _, err := s.q.swap(id, false); !errors.Is(err, ErrState) {
		t.Fatal("switched direction", err)
	}
	if _, err := s.q.swap(id, true); err != nil {
		t.Fatal(err)
	}
	if err := s.q.Discard(id); err != nil {
		t.Fatal(err)
	}
	s.verify(t, "org/model", false)
}

func TestRevisionOnlySwapAndStagedTotals(t *testing.T) {
	s := stageSetup(t)
	first := s.stage(t, "org/first")
	sel := selection()
	sel.Revision.Repo = "org/unchanged"
	sel.Files = []hub.File{testFile("model.safetensors", "original")}
	m := installSelection(t, s.q, sel).manifest()
	sel.Revision.SHA = updatedSHA
	v := Candidate{ID: randomID(), SHA: updatedSHA, Target: sel}
	if err := s.c.record(TrackedModel{Installed: m}, &v); err != nil {
		t.Fatal(err)
	}
	d, err := s.q.Dashboard(2)
	if err != nil || d.StagedCount != 1 || d.StagedBytes != 14 || d.Available != 1 {
		t.Fatal(d, err)
	}
	id, err := s.q.Stage(m.Folder, v.ID)
	if err != nil {
		t.Fatal(err)
	}
	wait(t, s.q, id, Staged)
	both, err := s.q.Dashboard(2)
	if err != nil || both.StagedCount != 2 || both.StagedBytes != 14 || both.Available != 0 || !d.ReminderAt.Equal(both.ReminderAt) {
		t.Fatal(both, err)
	}
	for _, r := range s.q.Swap([]string{first, id}, false) {
		if r.Problem != "" {
			t.Fatal(r)
		}
	}
	if s.requests.Load() != 2 {
		t.Fatal("downloaded unmodified bytes")
	}
	got, err := s.c.Installed(m.Folder)
	if err != nil || got.Revision.SHA != updatedSHA {
		t.Fatal(got, err)
	}
	content(t, filepath.Join(s.l.dir.Name(), m.Folder, "model.safetensors"), "original")
	d, err = s.q.Dashboard(2)
	if err != nil || d.Available != 0 || !d.ReminderAt.IsZero() || d.StagedCount != 0 {
		t.Fatal(d, err)
	}
}

func TestPublicationAndSwapRespectUmask(t *testing.T) {
	for _, mask := range []os.FileMode{0002, 0027, 0077} {
		t.Run(fmt.Sprintf("%04o", mask), func(t *testing.T) {
			s := &stagedFixture{l: testLibrary(t), c: newStore(t, t.TempDir())}
			src := mockSource(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.Contains(r.URL.Path, updatedSHA) {
					fmt.Fprint(w, "updated")
				} else {
					fmt.Fprint(w, "original")
				}
			})
			q, err := newQueue(s.l, s.c, Options{Umask: mask}, src)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(q.Close)
			s.q = q
			check := func(path string, want os.FileMode) {
				t.Helper()
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if got := info.Mode().Perm(); got != want {
					t.Fatalf("%s permissions %04o, want %04o", path, got, want)
				}
			}
			id := s.stage(t, "org/model")
			check(final(s.l), 0664&^mask)
			check(part(s.l, id), 0600)
			if result := q.Swap([]string{id}, false)[0]; result.Problem != "" {
				t.Fatal(result)
			}
			check(final(s.l), 0664&^mask)
			check(filepath.Join(s.l.dir.Name(), "org/model", manifestName), 0664&^mask)
		})
	}
}
