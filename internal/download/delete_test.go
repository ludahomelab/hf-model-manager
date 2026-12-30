package download

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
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
