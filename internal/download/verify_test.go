package download

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"golang.org/x/sys/unix"
)

func verifyRun(t *testing.T, q *Queue, adopt string) VerifyStatus {
	t.Helper()
	if q.Verify == nil {
		if err := q.startVerifier(); err != nil {
			t.Fatal(err)
		}
	}
	action := "start"
	if adopt != "" {
		action = "adopt"
	}
	if err := q.Verify.Control(action, adopt); err != nil {
		t.Fatal(err)
	}
	for {
		s, next := q.Verify.Status()
		if s.State != "Running" {
			return s
		}
		select {
		case <-next:
		case <-time.After(5 * time.Second):
			t.Fatal("verification stalled")
		}
	}
}

func TestVerifyAndTargetedRepair(t *testing.T) {
	for _, adopt := range []bool{false, true} {
		t.Run(fmt.Sprint("adopt=", adopt), func(t *testing.T) {
			l, c := testLibrary(t), newStore(t, t.TempDir())
			q := queue(t, l, c, full)
			sel := selection()
			sel.Files = []hub.File{testFile("weights.safetensors", data), testFile("config.json", data), testFile("vocab.txt", data), testFile("tokenizer.json", data)}
			sel.ChoiceIDs = []string{"weights.safetensors"}
			sel.Explicit = []string{"vocab.txt"}
			j := installSelection(t, q, sel)
			q.Close()
			m := j.manifest()
			root := filepath.Join(l.dir.Name(), m.Folder)
			writeFixture(t, root+"/config.json", []byte("a"+data[1:]))
			writeFixture(t, root+"/vocab.txt", []byte(data[:4]))
			if err := os.Remove(root + "/tokenizer.json"); err != nil {
				t.Fatal(err)
			}
			if adopt {
				c = newStore(t, t.TempDir())
				report, err := c.rebuild(l, true)
				if err != nil || len(report.Skipped) != 1 || !report.Skipped[0].Repairable {
					t.Fatal(report, err)
				}
			}
			var transfers atomic.Int32
			q = queue(t, l, c, func(w http.ResponseWriter, r *http.Request) {
				if !strings.Contains(r.URL.Path, "/resolve/"+commit+"/") || strings.HasSuffix(r.URL.Path, "weights.safetensors") {
					t.Error(r.URL.Path)
				}
				transfers.Add(1)
				full(w, r)
			})
			var id string
			if adopt {
				if v := verifyRun(t, q, m.Folder); v.State != "Finished" {
					t.Fatal(v)
				}
				id = q.Jobs()[0].ID
				if got, err := c.Installed(m.Folder); err != nil || got != nil {
					t.Fatal("adopted before swap")
				}
			} else {
				if v := verifyRun(t, q, ""); v.Checked != 1 || v.State != "Finished" {
					t.Fatal(v)
				}
				reports, _, err := q.Reports()
				if err != nil || len(reports) != 1 || len(reports[0].Bad) != 3 {
					t.Fatal(reports, err)
				}
				for i, want := range []string{"Mismatched", "Size changed", "Missing"} {
					if reports[0].Bad[i].Kind != want {
						t.Fatal(reports)
					}
				}
				if _, err = q.Repair(m.Folder, "stale"); !errors.Is(err, ErrState) {
					t.Fatal(err)
				}
				id, err = q.Repair(m.Folder, reports[0].ID)
				if err != nil {
					t.Fatal(err)
				}
			}
			wait(t, q, id, Staged)
			if transfers.Load() != 3 {
				t.Fatal(transfers.Load())
			}
			rows, err := q.Updates()
			if err != nil || len(rows) != 1 || !rows[0].Repair || rows[0].Adopt != adopt || len(rows[0].Candidate.Changes) != 3 {
				t.Fatal(rows, err)
			}
			assertOld := func() {
				content(t, root+"/config.json", "a"+data[1:])
				content(t, root+"/vocab.txt", data[:4])
				missing(t, root+"/tokenizer.json")
			}
			assertOld()
			q.rename = func(a int, from string, b int, to string, flags uint) error {
				if err := unix.Renameat2(a, from, b, to, flags); err != nil {
					return err
				}
				if to == "tokenizer.json" {
					return unix.EIO
				}
				return nil
			}
			if _, err = q.swap(id, false); !errors.Is(err, unix.EIO) {
				t.Fatal(err)
			}
			q.Close()
			q = queue(t, l, c, func(http.ResponseWriter, *http.Request) { t.Error("unexpected redownload") })
			if _, err = q.swap(id, true); err != nil {
				t.Fatal(err)
			}
			assertOld()
			if _, err = q.swap(id, false); err != nil {
				t.Fatal(err)
			}
			got, err := c.Installed(m.Folder)
			if err != nil || got == nil || got.Revision.SHA != commit || len(got.Files) != 4 {
				t.Fatal(got, err)
			}
			for _, f := range got.Files {
				content(t, filepath.Join(l.dir.Name(), f.Destination), data)
			}
			if v := verifyRun(t, q, ""); v.Checked != 1 {
				t.Fatal(v)
			}
			reports, skipped, err := q.Reports()
			if err != nil || len(skipped) != 0 || len(reports) != 1 || len(reports[0].Bad) != 0 || reports[0].Problem != "" {
				t.Fatal(reports, skipped, err)
			}
		})
	}
}

func TestThrottledVerifyPauseAndCancel(t *testing.T) {
	l, c := testLibrary(t), newStore(t, t.TempDir())
	q := queue(t, l, c, full)
	installSelection(t, q, selection())
	if err := os.Truncate(final(l), 8<<20); err != nil {
		t.Fatal(err)
	}
	if err := q.startVerifier(); err != nil {
		t.Fatal(err)
	}
	v := q.Verify
	if s, _ := v.Status(); s.Settings.Enabled {
		t.Fatal(s)
	}
	if err := v.Configure(VerifyConfig{Days: 3, At: "03:20", MiB: 1}); err != nil {
		t.Fatal(err)
	}
	if err := v.Control("start", ""); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { s, _ := v.Status(); return s.Bytes > 0 })
	if _, err := q.Preflight(selection()); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if err := v.Control("pause", ""); err != nil {
		t.Fatal(err)
	}
	paused, _ := v.Status()
	time.Sleep(300 * time.Millisecond)
	if s, _ := v.Status(); s.Bytes != paused.Bytes || s.Bytes >= 8<<20 || s.State != "Paused" {
		t.Fatal(s)
	}
	if err := v.Control("resume", ""); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { s, _ := v.Status(); return s.Bytes > paused.Bytes })
	if err := v.Control("cancel", ""); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { s, _ := v.Status(); return s.State == "Canceled" })
	checkCount(t, c, "SELECT COUNT(*) FROM verification", 0)
}

func TestVerifyMissedSchedule(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newStore(t, t.TempDir())
		q := &Queue{catalog: c}
		if err := q.startVerifier(); err != nil {
			t.Fatal(err)
		}
		cfg := VerifyConfig{Enabled: true, At: "09:15", Days: 5, MiB: 4}
		if err := q.Verify.Configure(cfg); err != nil {
			t.Fatal(err)
		}
		q.Verify.close()
		time.Sleep(20 * 24 * time.Hour)
		if err := q.startVerifier(); err != nil {
			t.Fatal(err)
		}
		defer q.Verify.close()
		time.Sleep(time.Minute)
		synctest.Wait()
		s, _ := q.Verify.Status()
		if s.State != "Finished" || s.Settings.VerifyConfig != cfg || time.Until(s.Settings.Next) < 4*24*time.Hour {
			t.Fatal(s)
		}
	})
}

func TestRestorePreviewCommitUnavailable(t *testing.T) {
	l, c := testLibrary(t), newStore(t, t.TempDir())
	q := queue(t, l, c, full)
	sel := revisionSelection()
	installSelection(t, q, sel)
	sel.Revision.Repo = "org/gone"
	installSelection(t, q, sel)
	q.Close()
	empty := t.TempDir()
	id, err := c.replace(empty, previewFixture(t, empty), l.id, describe)
	if err != nil {
		t.Fatal(err)
	}
	q = queue(t, reopen(t, empty, id), c, full)
	mockChecks(t, func(r *http.Request, _ http.Header) (int, any) {
		if !strings.HasSuffix(r.URL.Path, "/revision/"+commit) {
			t.Errorf("resolved mutable ref %s", r.URL.Path)
		}
		if strings.Contains(r.URL.Path, "org/gone") {
			return 404, nil
		}
		return 200, map[string]string{"sha": commit}
	})
	p, err := q.RestorePreview(context.Background(), hub.New(""))
	if err != nil || len(p.Entries) != 2 || p.Available == 0 || p.Margin == 0 {
		t.Fatal(p, err)
	}
	if !strings.Contains(p.Entries[0].Problem, "no longer available") || p.Entries[1].Bytes != uint64(sel.Bytes) {
		t.Fatal(p.Entries)
	}
	if _, err = q.Restore(p.Entries[0]); !errors.Is(err, ErrState) {
		t.Fatal(err)
	}
	job, err := q.Restore(p.Entries[1])
	if err != nil {
		t.Fatal(err)
	}
	j := wait(t, q, job, Complete)
	if j.Revision.SHA != commit || len(j.ChoiceIDs) != 1 || len(j.Explicit) != 1 || j.Library != id {
		t.Fatal(j)
	}
}

func TestRepairRefusesReplacedFile(t *testing.T) {
	for _, staged := range []bool{false, true} {
		t.Run(fmt.Sprint("already staged=", staged), func(t *testing.T) {
			l, c := testLibrary(t), newStore(t, t.TempDir())
			q := queue(t, l, c, full)
			installSelection(t, q, selection())
			writeFixture(t, final(l), []byte("bad"))
			verifyRun(t, q, "")
			reports, _, err := q.Reports()
			if err != nil || len(reports) != 1 || len(reports[0].Bad) != 1 {
				t.Fatal(reports, err)
			}
			report := reports[0]
			var id string
			if staged {
				id, err = q.Repair(report.Folder, report.ID)
				if err != nil {
					t.Fatal(err)
				}
				wait(t, q, id, Staged)
			}
			if err := os.Rename(final(l), final(l)+".old"); err != nil {
				t.Fatal(err)
			}
			writeFixture(t, final(l), []byte("new"))
			if staged {
				_, err = q.swap(id, false)
			} else {
				_, err = q.Repair(report.Folder, report.ID)
			}
			if !errors.Is(err, ErrConflict) {
				t.Fatalf("replacement accepted: %v", err)
			}
			content(t, final(l), "new")
		})
	}
}

func TestAdoptAlreadyCorrectedModel(t *testing.T) {
	l := testLibrary(t)
	q := queue(t, l, newStore(t, t.TempDir()), full)
	m := installSelection(t, q, selection()).manifest()
	q.Close()
	if err := os.Remove(final(l)); err != nil {
		t.Fatal(err)
	}
	c := newStore(t, t.TempDir())
	report, err := c.rebuild(l, false)
	if err != nil || len(report.Skipped) != 1 || !report.Skipped[0].Repairable {
		t.Fatal(report, err)
	}
	writeFixture(t, final(l), []byte(data))
	q = queue(t, l, c, offline(t))
	if s := verifyRun(t, q, m.Folder); s.State != "Finished" || s.Checked != 1 {
		t.Fatal(s)
	}
	reports, skipped, err := q.Reports()
	if err != nil || len(skipped) != 0 || len(reports) != 1 || len(reports[0].Bad) != 0 || len(q.Jobs()) != 0 {
		t.Fatal(reports, skipped, err)
	}
}
