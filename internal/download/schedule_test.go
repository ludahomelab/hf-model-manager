package download

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"golang.org/x/sys/unix"
)

func mockChecks(t *testing.T, fn func(*http.Request, http.Header) (int, any)) {
	t.Helper()
	orig := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = orig })
	http.DefaultTransport = transport(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host != "huggingface.co" || !strings.HasPrefix(req.URL.Path, "/api/models/") {
			t.Fatalf("unexpected request %s", req.URL)
		}
		h := http.Header{}
		status, body := fn(req, h)
		raw, _ := json.Marshal(body)
		return &http.Response{Request: req, StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
	})
}
func apiFile(name, body string) any {
	f := testFile(name, body)
	return map[string]any{"type": "file", "path": name, "size": f.Size, "lfs": map[string]any{"size": f.Size, "oid": f.Hash}}
}
func trackForTest(t *testing.T, c *Catalog) *Tracker {
	t.Helper()
	tr, err := newTracker(c, "")
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func TestCheckUsesOnlyCatalogAndAPI(t *testing.T) {
	s := stageSetup(t)
	const quant = "Orchid-Q4_K_M.gguf"
	sel := selection()
	sel.Files = []hub.File{testFile(quant, "original"), testFile("notes.md", "original")}
	sel.ChoiceIDs = []string{quant}
	sel.Explicit = []string{"notes.md"}
	sel.Revision.Ref = "dev"
	sel.Revision.RefKind = "branch"
	folder := modelDir(sel.Revision)
	installSelection(t, s.q, sel)
	for _, ref := range []string{commit, "v1.0"} {
		sel.Revision.Ref = ref
		if ref == "v1.0" {
			sel.Revision.RefKind = "tag"
		}
		installSelection(t, s.q, sel)
	}
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	for _, dir := range []string{"", "org", folder} {
		if _, err = unix.InotifyAddWatch(fd, filepath.Join(s.l.dir.Name(), dir), unix.IN_ACCESS|unix.IN_OPEN); err != nil {
			t.Fatal(err)
		}
	}
	head := updatedSHA
	calls := 0
	mockChecks(t, func(r *http.Request, h http.Header) (int, any) {
		calls++
		switch r.URL.Path {
		case "/api/models/org/model/revision/dev":
			return 200, map[string]string{"sha": head}
		case "/api/models/org/model/tree/" + head:
			return 200, []any{apiFile("Orchid-Q4_K_M-00001-of-00002.gguf", "aaa"), apiFile("Orchid-Q4_K_M-00002-of-00002.gguf", "bbbb"), apiFile("Orchid-Q8_0.gguf", "else")}
		case "/api/models/org/model/tree/" + commit:
			return 200, []any{apiFile(quant, "original"), apiFile("notes.md", "original")}
		default:
			t.Fatalf("wrong ref or pinned/tag request: %v", r.URL)
			return 500, nil
		}
	})
	tr := trackForTest(t, s.c)
	check := func() *Candidate {
		t.Helper()
		if err := tr.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		rows, err := s.c.Tracked()
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.Installed.Folder == folder {
				return row.Candidate
			}
		}
		t.Fatal("missing model")
		return nil
	}
	first := check()
	if first == nil || len(first.Changes) != 4 || len(first.Outside) != 1 || first.Bytes != 7 || first.Delta != -9 || len(first.Target.Files) != 2 || first.Target.ChoiceIDs[0] != "Orchid-Q4_K_M-00001-of-00002.gguf" {
		t.Fatal(first)
	}
	if err := s.q.Policy(folder, commit, "ignore", head); err != nil {
		t.Fatal(err)
	}
	if check() != nil || calls != 4 {
		t.Fatal("ignored commit fetched")
	}
	head = strings.Repeat("a", 40)
	if next := check(); next == nil || next.SHA != head {
		t.Fatal(next)
	}
	if err := s.q.Policy(folder, commit, "pin", ""); err != nil {
		t.Fatal(err)
	}
	if check() != nil || calls != 7 {
		t.Fatal("pin ignored", calls)
	}
	if err := s.q.Policy(folder, commit, "track", ""); err != nil {
		t.Fatal(err)
	}
	if check() == nil || calls != 10 {
		t.Fatal("tracking not restored")
	}
	if n, err := unix.Read(fd, make([]byte, 4096)); n > 0 || !errors.Is(err, unix.EAGAIN) {
		t.Fatal("models accessed", n, err)
	}
}

func seedChecks(t *testing.T, c *Catalog) {
	for _, folder := range []string{"a/one", "b/two"} {
		sel := selection()
		sel.Revision.Repo = folder
		items, _ := plan(sel)
		m := Job{Library: randomID(), Revision: sel.Revision, Items: items}.manifest()
		if err := c.write(func(tx *sql.Tx) error { return install(tx, m) }); err != nil {
			t.Fatal(err)
		}
	}
}
func TestMissedScheduleRunsOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newStore(t, t.TempDir())
		seedChecks(t, c)
		tracker := trackForTest(t, c)
		if err := tracker.Configure(Schedule{Enabled: true, Days: 3, At: "03:15", ReminderDays: 2}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(14 * 24 * time.Hour)
		var calls []time.Time
		mockChecks(t, func(r *http.Request, h http.Header) (int, any) {
			calls = append(calls, time.Now())
			return 200, map[string]string{"sha": commit}
		})
		tracker = trackForTest(t, c)
		tracker.start()
		defer func() { tracker.cancel(); <-tracker.done }()
		time.Sleep(time.Minute)
		synctest.Wait()
		if len(calls) != 2 || calls[1].Sub(calls[0]) < time.Second {
			t.Fatal("burst or missed", calls)
		}
		s := trackForTest(t, c).Status()
		if s.Next.Hour() != 3 || s.Next.Minute() != 15 || s.Next.Sub(time.Now()) < 48*time.Hour || s.ReminderDays != 2 {
			t.Fatal(s)
		}
		if err := tracker.Configure(Schedule{Days: 1, At: "05:15", ReminderDays: 2}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(7 * 24 * time.Hour)
		synctest.Wait()
		if len(calls) != 2 {
			t.Fatal("disabled timer")
		}
	})
}
func TestCheckRateLimits(t *testing.T) {
	for _, retry := range []bool{true, false} {
		t.Run(fmt.Sprint(retry), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := newStore(t, t.TempDir())
				seedChecks(t, c)
				tr := trackForTest(t, c)
				calls := 0
				mockChecks(t, func(r *http.Request, h http.Header) (int, any) {
					calls++
					if calls == 2 {
						if retry {
							h.Set("Retry-After", "90")
						} else {
							h.Set("RateLimit", `"api";r=0;t=90`)
						}
						return 429, nil
					}
					if calls == 3 && !strings.Contains(r.URL.Path, "b/two") {
						t.Error("repeated successful checks")
					}
					return 200, map[string]string{"sha": commit}
				})
				if err := tr.Check(t.Context()); err != nil {
					t.Fatal(err)
				}
				tr = trackForTest(t, c)
				if time.Until(tr.Status().Cooldown) != 90*time.Second || tr.Check(t.Context()) == nil || calls != 2 {
					t.Fatal(tr.Status(), calls)
				}
				time.Sleep(90 * time.Second)
				if err := tr.Check(t.Context()); err != nil || calls != 3 {
					t.Fatal(err, calls)
				}
			})
		})
	}
}

func TestLastAllowedCheckResponse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := newStore(t, t.TempDir())
		seedChecks(t, c)
		tr := trackForTest(t, c)
		calls := 0
		mockChecks(t, func(r *http.Request, h http.Header) (int, any) {
			calls++
			if calls == 1 {
				h.Set("RateLimit", `"api";r=0;t=90`)
			}
			return 200, map[string]string{"sha": commit}
		})
		if err := tr.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		s := trackForTest(t, c).Status()
		if s.ResumeFrom != "b/two" || calls != 1 || time.Until(s.Cooldown) != 89*time.Second {
			t.Fatal(s, calls)
		}
		time.Sleep(89 * time.Second)
		if err := tr.Check(t.Context()); err != nil || calls != 2 {
			t.Fatal(err, calls)
		}
	})
}

func TestLegacyTagIdentifiedOnce(t *testing.T) {
	s := stageSetup(t)
	sel := selection()
	sel.Revision.Ref = "v2.4"
	sel.Files = []hub.File{testFile("model.safetensors", "original")}
	installSelection(t, s.q, sel)
	calls := 0
	mockChecks(t, func(req *http.Request, h http.Header) (int, any) {
		if !strings.HasSuffix(req.URL.Path, "/refs") {
			t.Fatal(req.URL)
		}
		calls++
		return 200, map[string]any{"tags": []map[string]string{{"name": "v2.4"}}}
	})
	for range 2 {
		if err := trackForTest(t, s.c).Check(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := s.c.Tracked()
	if err != nil || len(rows) != 1 || !rows[0].Fixed || calls != 1 || s.q.Policy(modelDir(sel.Revision), commit, "track", "") == nil {
		t.Fatal(rows, err, calls)
	}
}
