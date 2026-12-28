package download

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"golang.org/x/sys/unix"
)

func mustExec(t *testing.T, c *Catalog, query string, args ...any) {
	t.Helper()
	if _, err := c.db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func checkCount(t *testing.T, c *Catalog, query string, want int) {
	t.Helper()
	var n int
	if err := c.db.QueryRow(query).Scan(&n); err != nil || n != want {
		t.Fatalf("%s = %d, want %d, %v", query, n, want, err)
	}
}

func previewFixture(t *testing.T, root string) Mount {
	t.Helper()
	dir, err := openDir(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	m, err := describe(dir)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestCatalogDurabilityAndPairing(t *testing.T) {
	root, models := t.TempDir(), t.TempDir()
	if _, err := OpenCatalog(root); !errors.Is(err, ErrStorage) {
		t.Fatal("ordinary appdata directory accepted", err)
	}
	missing(t, filepath.Join(root, catalogName))
	c := newStore(t, root)
	checkCount(t, c, "PRAGMA user_version", 4)
	checkCount(t, c, "PRAGMA synchronous", 2)
	checkCount(t, c, "PRAGMA foreign_keys", 1)
	if c.db.Stats().MaxOpenConnections != 1 {
		t.Fatal("multiple writers")
	}
	var mode string
	if err := c.db.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatal(mode, err)
	}
	m := previewFixture(t, models)
	if _, err := c.Initialize(models, m); !errors.Is(err, ErrStorage) {
		t.Fatal("shared device accepted", err)
	}
	missing(t, filepath.Join(models, marker))
	id, err := c.initialize(models, m, describe)
	if err != nil {
		t.Fatal(err)
	}
	content(t, filepath.Join(models, marker), id+"\n")
	if err = c.Close(); err != nil {
		t.Fatal(err)
	}
	c = newStore(t, root)
	p, err := c.Pairing()
	if err != nil || p.Library != id || p.Mount != m {
		t.Fatal(p, err)
	}
	if _, err := newQueue(testLibrary(t), c, Options{}, newSource("")); !errors.Is(err, ErrStorage) {
		t.Fatal("wrong pairing", err)
	}
	lib := reopen(t, models, id)
	q := queue(t, lib, c, full)
	if _, err := newQueue(lib, c, Options{}, newSource("")); !errors.Is(err, ErrState) {
		t.Fatal("second queue", err)
	}
	q.Close()
	mustExec(t, c, "PRAGMA user_version=999")
	c.Close()
	if next, err := openCatalog(root, describe); err == nil {
		next.Close()
		t.Fatal("future schema accepted")
	}
}

func writeFixture(t *testing.T, name string, contents []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, contents, 0600); err != nil {
		t.Fatal(err)
	}
}

func offline(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s", r.URL.Path)
		http.NotFound(w, r)
	}
}

func TestFileStoreMigration(t *testing.T) {
	root, l := t.TempDir(), testLibrary(t)
	writeFixture(t, final(l), []byte(data))
	f, err := os.Open(final(l))
	if err != nil {
		t.Fatal(err)
	}
	owner, err := identity(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	s := selection()
	items, err := plan(s)
	if err != nil {
		t.Fatal(err)
	}
	items[0].Owner, items[0].Published, items[0].Offset = owner, true, int64(len(data))
	complete := Job{ID: randomID(), Library: l.id, Revision: s.Revision, Items: items, State: Complete}
	s.Revision.Ref = "dev"
	items, err = plan(s)
	if err != nil {
		t.Fatal(err)
	}
	paused := Job{ID: randomID(), Library: l.id, Revision: s.Revision, Items: items, State: Paused, Attempts: 2}
	save := func(j Job) {
		raw, err := json.Marshal(j)
		if err != nil {
			t.Fatal(err)
		}
		writeFixture(t, filepath.Join(root, "jobs", j.ID+".json"), raw)
	}
	save(complete)
	bad := filepath.Join(root, "jobs", paused.ID+".json")
	writeFixture(t, bad, []byte("{"))
	if c, err := openCatalog(root, describe); err == nil {
		c.Close()
		t.Fatal("broken import committed")
	}
	save(paused)
	c := newStore(t, root)
	q := queue(t, l, c, offline(t))
	wait(t, q, complete.ID, Complete)
	j := wait(t, q, paused.ID, Paused)
	if j.Attempts != 2 || !slices.Equal(j.Explicit, []string{"model.safetensors"}) {
		t.Fatal(j)
	}
	m, err := c.Installed("org/model")
	if err != nil || m == nil || !slices.Equal(m.Explicit, j.Explicit) {
		t.Fatal(m, err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(final(l)), manifestName)); err != nil {
		t.Fatal(err)
	}
	if err = q.Cancel(paused.ID); err != nil {
		t.Fatal(err)
	}
	q.Close()
	c.Close()
	writeFixture(t, bad, []byte("{"))
	c = newStore(t, root)
	q = queue(t, l, c, offline(t))
	wait(t, q, paused.ID, Canceled)
	checkCount(t, c, "SELECT count(*) FROM jobs", 2)
}

func TestCrashBeforeCatalogCommit(t *testing.T) {
	root, l := t.TempDir(), testLibrary(t)
	c := newStore(t, root)
	q := queue(t, l, c, full)
	// Abort at the last statement, after installed rows have been written
	// in the same transaction. The previous durable intent must survive.
	mustExec(t, c, `CREATE TRIGGER fail_completion BEFORE UPDATE ON jobs
		WHEN json_extract(CAST(NEW.snapshot AS TEXT),'$.State')='complete'
		BEGIN SELECT RAISE(ABORT,'simulated crash'); END`)
	id := enqueue(t, q)
	j := wait(t, q, id, Recovery)
	if !strings.Contains(j.Problem, "simulated crash") {
		t.Fatal(j.Problem)
	}
	content(t, final(l), data)
	raw, err := j.manifest().encode()
	if err != nil {
		t.Fatal(err)
	}
	content(t, filepath.Join(filepath.Dir(final(l)), manifestName), string(raw))
	checkCount(t, c, "SELECT count(*) FROM models", 0)
	checkCount(t, c, "SELECT count(*) FROM files", 0)
	jobs, err := c.Load()
	if err != nil || len(jobs) != 1 || jobs[0].State != Publishing {
		t.Fatal(jobs, err)
	}
	q.Close()
	c.Close()
	c = newStore(t, root)
	mustExec(t, c, "DROP TRIGGER fail_completion")
	q = queue(t, l, c, offline(t))
	wait(t, q, id, Complete)
	checkCount(t, c, "SELECT count(*) FROM models", 1)
	checkCount(t, c, "SELECT count(*) FROM files", 1)
	var stored []byte
	if err := c.db.QueryRow("SELECT manifest FROM models").Scan(&stored); err != nil || !slices.Equal(stored, raw) {
		t.Fatal(string(stored), err)
	}
}

func installSelection(t *testing.T, q *Queue, s hub.Selection) Job {
	t.Helper()
	id, err := q.Enqueue(s)
	if err != nil {
		t.Fatal(err)
	}
	return wait(t, q, id, Complete)
}

func TestAdditiveDownload(t *testing.T) {
	for _, tc := range []struct{ shared, first, second string }{
		{"config.json", "model.safetensors", "model.fp16.safetensors"},
		{"model_index.json", "unet/model.safetensors", "vae/model.safetensors"},
		{"README.md", "Q4/a.gguf", "Q8/b.gguf"},
	} {
		t.Run(tc.shared, func(t *testing.T) {
			l, c := testLibrary(t), newStore(t, t.TempDir())
			var requests atomic.Int32
			release := make(chan struct{})
			q := queue(t, l, c, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if strings.HasSuffix(r.URL.Path, "/"+tc.second) {
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
				}
				full(w, r)
			})
			a := hub.Analysis{Revision: selection().Revision, Choices: []hub.Choice{
				{ID: "first", Paths: []string{tc.shared, tc.first}},
				{ID: "second", Paths: []string{tc.shared, tc.second}},
			}}
			for _, name := range []string{tc.shared, tc.first, "imatrix.dat", tc.second} {
				f := selection().Files[0]
				f.Path = name
				a.Files = append(a.Files, f)
			}
			first, err := a.Select([]string{"first"}, []string{"imatrix.dat"})
			if err != nil {
				t.Fatal(err)
			}
			installSelection(t, q, first)
			mustExec(t, c, "UPDATE models SET pinned=1,ignored_sha=?", strings.Repeat("2", 40))
			second, err := a.Select([]string{"second"}, nil)
			if err != nil {
				t.Fatal(err)
			}
			space, err := q.Preflight(second)
			if err != nil || space.Remaining != uint64(len(data)) || len(space.Items) != 4 {
				t.Fatal(space, err)
			}
			for i, it := range space.Items {
				if it.Reused != (i < 3) {
					t.Fatal(it)
				}
			}
			id, err := q.Enqueue(second)
			if err != nil {
				t.Fatal(err)
			}
			before, err := c.RestorePlan()
			if err != nil || !reflect.DeepEqual(before, []hub.Selection{first}) {
				t.Fatal("pending selection leaked", before, err)
			}
			close(release)
			j := wait(t, q, id, Complete)
			if requests.Load() != 4 {
				t.Fatal("repeated requests", requests.Load())
			}
			for _, it := range j.Items[:3] {
				if !it.Reused || it.Published || it.Owner != (Identity{}) {
					t.Fatal(it)
				}
			}
			after, err := c.RestorePlan()
			want, selectErr := a.Select([]string{"first", "second"}, []string{"imatrix.dat"})
			if err != nil || selectErr != nil || !reflect.DeepEqual(after, []hub.Selection{want}) {
				t.Fatal(after, err, selectErr)
			}
			checkCount(t, c, "SELECT count(*) FROM models WHERE pinned AND ignored_sha IS NOT NULL AND tracked_ref='main'", 1)
			checkCount(t, c, "SELECT count(*) FROM files WHERE size=16 AND algorithm='sha256' AND length(digest)=64", 4)
			raw, err := j.manifest().encode()
			if err != nil {
				t.Fatal(err)
			}
			content(t, filepath.Join(filepath.Dir(final(l)), manifestName), string(raw))
		})
	}
}

func TestAdditiveConflicts(t *testing.T) {
	l, c := testLibrary(t), newStore(t, t.TempDir())
	q := queue(t, l, c, full)
	writeFixture(t, final(l), []byte(data))
	if _, err := q.Enqueue(selection()); !errors.Is(err, ErrConflict) {
		t.Fatal("foreign match adopted", err)
	}
	if err := os.Remove(final(l)); err != nil {
		t.Fatal(err)
	}
	installSelection(t, q, selection())
	s := selection()
	s.Files[0].Hash = strings.Repeat("a", 64)
	if _, err := q.Preflight(s); !errors.Is(err, ErrConflict) {
		t.Fatal("wrong catalog digest", err)
	}
	s = selection()
	s.Revision.SHA = strings.Repeat("2", 40)
	if _, err := q.Enqueue(s); !errors.Is(err, ErrConflict) {
		t.Fatal("mixed commits", err)
	}
	tampered := strings.Repeat("X", len(data))
	writeFixture(t, final(l), []byte(tampered))
	if _, err := q.Enqueue(selection()); !errors.Is(err, ErrConflict) {
		t.Fatal("same-size corruption", err)
	}
	content(t, final(l), tampered)
	if err := os.Remove(final(l)); err != nil {
		t.Fatal(err)
	}
	space, err := q.Preflight(selection())
	if err != nil || space.Remaining != uint64(len(data)) || space.Items[0].Reused {
		t.Fatal(space, err)
	}
	installSelection(t, q, selection())
	content(t, final(l), data)
	name := filepath.Join(filepath.Dir(final(l)), manifestName)
	writeFixture(t, name, []byte("unmanaged"))
	if _, err := q.Enqueue(selection()); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	content(t, name, "unmanaged")
}

func TestUnpairedCatalog(t *testing.T) {
	c := newStore(t, t.TempDir())
	if _, err := c.Pairing(); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal(err)
	}
	if err := c.Save(Job{ID: randomID(), Library: randomID(), State: Queued}); !errors.Is(err, ErrStorage) {
		t.Fatal(err)
	}
}

func TestLegacyAdditionsShareOneFolder(t *testing.T) {
	root, l := t.TempDir(), testLibrary(t)
	save := func(j Job) {
		raw, err := json.Marshal(j)
		if err != nil {
			t.Fatal(err)
		}
		writeFixture(t, filepath.Join(root, "checkpoints", j.ID+".json"), raw)
	}
	record := func(name string) Identity {
		writeFixture(t, name, []byte(data))
		f, err := os.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		id, err := identity(f)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	job := func(name string) Job {
		s := selection()
		s.Files[0].Path = name
		items, err := plan(s)
		if err != nil {
			t.Fatal(err)
		}
		return Job{ID: randomID(), Library: l.id, Revision: s.Revision, Items: items}
	}
	for _, name := range []string{"config.json", "model.safetensors"} {
		j := job(name)
		j.State = Complete
		it := &j.Items[0]
		it.Owner = record(filepath.Join(l.dir.Name(), it.Destination))
		it.Published, it.Offset = true, it.File.Size
		save(j)
	}
	pending := job("model.bf16.safetensors")
	pending.State = Paused
	pending.Items[0].Owner = record(part(l, pending.ID))
	pending.Items[0].Offset = 16
	pending.Items = append(pending.Items, job("config.json").Items[0])
	save(pending)
	c, err := openCatalog(root, describe, "checkpoints")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	q := queue(t, l, c, offline(t))
	checkCount(t, c, "SELECT count(*) FROM files", 2)
	j := wait(t, q, pending.ID, Paused)
	if len(j.Items) != 3 || j.Items[0] != pending.Items[0] || !j.Items[1].Reused || !j.Items[2].Reused {
		t.Fatal(j)
	}
	if err = q.Resume(j.ID); err != nil {
		t.Fatal(err)
	}
	wait(t, q, j.ID, Complete)
	checkCount(t, c, "SELECT count(*) FROM files", 3)
	content(t, filepath.Join(l.dir.Name(), pending.Items[0].Destination), data)
}

// Watch actual payload accesses, including publication. A metadata-only
// check must leave both sparse files unopened for reading.
func TestAdditiveSkipsUnselectedPayloads(t *testing.T) {
	l, c := testLibrary(t), newStore(t, t.TempDir())
	s := selection()
	s.Files[0].Path = "config.json"
	dir := filepath.Dir(final(l))
	writeFixture(t, filepath.Join(dir, "config.json"), []byte(data))
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	for _, name := range []string{"old-q4.gguf", "old-q8.gguf"} {
		f := s.Files[0]
		f.Path, f.Size = name, 5<<30
		s.Files = append(s.Files, f)
		local := filepath.Join(dir, name)
		writeFixture(t, local, nil)
		if err := os.Truncate(local, f.Size); err != nil {
			t.Fatal(err)
		}
		if _, err := unix.InotifyAddWatch(fd, local, unix.IN_ACCESS|unix.IN_OPEN); err != nil {
			t.Fatal(err)
		}
	}
	items, err := plan(s)
	if err != nil {
		t.Fatal(err)
	}
	m := Job{Library: l.id, Revision: s.Revision, Items: items}.manifest()
	raw, err := m.encode()
	if err != nil {
		t.Fatal(err)
	}
	writeFixture(t, filepath.Join(dir, manifestName), raw)
	report, err := c.rebuild(l, false)
	if err != nil || report.Models != 1 {
		t.Fatal(report, err)
	}
	q := queue(t, l, c, full)
	q.free = func() (uint64, error) { return 12 << 30, nil }
	add := selection()
	add.Files = append(add.Files, s.Files[0])
	space, err := q.Preflight(add)
	if err != nil || space.Remaining != uint64(len(data)) {
		t.Fatal(space, err)
	}
	j := installSelection(t, q, add)
	if len(j.Items) != 4 || !j.Items[0].Reused || j.Items[0].RetainedOnly || !j.Items[1].RetainedOnly || !j.Items[2].RetainedOnly {
		t.Fatal(j.Items)
	}
	if n, err := unix.Read(fd, make([]byte, 4096)); !errors.Is(err, unix.EAGAIN) {
		t.Fatalf("unselected payload was opened or read (events %d bytes, %v)", n, err)
	}
	// Missing retained files must still be included in the transfer plan.
	if err := os.Remove(filepath.Join(dir, "old-q4.gguf")); err != nil {
		t.Fatal(err)
	}
	space, err = q.Preflight(add)
	if err != nil || space.Remaining != 5<<30 || space.Items[1].Reused || space.Items[1].RetainedOnly {
		t.Fatal(space, err)
	}
}
