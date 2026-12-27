package download

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"golang.org/x/sys/unix"
)

const data = "0123456789abcdef"
const commit = "1111111111111111111111111111111111111111"

func selection() hub.Selection {
	return hub.Selection{Revision: hub.Revision{Repo: "org/model", Ref: "main", SHA: commit}, Files: []hub.File{{
		Path: "model.safetensors", Size: int64(len(data)), Hash: fmt.Sprintf("%x", sha256.Sum256([]byte(data))), Algorithm: "sha256",
	}}}
}

type transport func(*http.Request) (*http.Response, error)

func (fn transport) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

// Route production HTTPS requests to a loopback fixture, without a production
// URL override. Redirect handling still sees the real Hub and delivery hosts.
func mockSource(t *testing.T, h http.HandlerFunc) source {
	t.Helper()
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	s := newSource("mock")
	s.client.Transport = transport(func(req *http.Request) (*http.Response, error) {
		r := req.Clone(req.Context())
		r.URL.Scheme = "http"
		r.URL.Host = server.Listener.Addr().String()
		r.Host = req.URL.Host
		res, err := server.Client().Transport.RoundTrip(r)
		if err == nil {
			res.Request = req
		}
		return res, err
	})
	return s
}

func newStore(t *testing.T, root string) *Catalog {
	t.Helper()
	store, err := openCatalog(root, describe)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func queue(t *testing.T, lib *Library, store *Catalog, h http.HandlerFunc) *Queue {
	t.Helper()
	src := mockSource(t, h)
	q, err := newQueue(lib, store, Options{}, src)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.Close)
	return q
}

func enqueue(t *testing.T, q *Queue) string {
	t.Helper()
	id, err := q.Enqueue(selection())
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func wait(t *testing.T, q *Queue, id string, state State) Job {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	j, err := q.Wait(ctx, id)
	if err != nil || j.State != state {
		t.Fatalf("want %s, got %+v, %v", state, j, err)
	}
	return j
}

func part(l *Library, id string) string {
	return filepath.Join(l.dir.Name(), "org/model", partName(id, 0))
}
func final(l *Library) string { return filepath.Join(l.dir.Name(), "org/model/model.safetensors") }
func content(t *testing.T, p, want string) {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil || string(b) != want {
		t.Fatalf("%s = %q, %v", p, b, err)
	}
}
func missing(t *testing.T, p string) {
	t.Helper()
	if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected absent %s: %v", p, err)
	}
}
func eventually(t *testing.T, ready func() bool) {
	t.Helper()
	end := time.Now().Add(4 * time.Second)
	for !ready() {
		if time.Now().After(end) {
			t.Fatal("timed out waiting for download")
		}
		time.Sleep(time.Millisecond)
	}
}
func stalled(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Length", "16")
	fmt.Fprint(w, data[:6])
	w.(http.Flusher).Flush()
	<-r.Context().Done()
}
func full(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, data) }
func resumed(t *testing.T, w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Range") != "bytes=6-" || r.URL.Path != "/org/model/resolve/"+commit+"/model.safetensors" || r.Header.Get("Accept-Encoding") != "identity" {
		t.Error("not pinned or invalid resume", r.URL, r.Header.Get("Range"))
	}
	w.Header().Set("Content-Range", "bytes 6-15/16")
	w.WriteHeader(206)
	fmt.Fprint(w, data[6:])
}

func partial(t *testing.T, l *Library, store *Catalog, h http.HandlerFunc) (*Queue, string) {
	t.Helper()
	q := queue(t, l, store, h)
	q.interval = 4
	id := enqueue(t, q)
	eventually(t, func() bool { return q.Jobs()[0].Items[0].Offset == 6 })
	content(t, part(l, id), data[:6])
	missing(t, final(l))
	return q, id
}

func TestRestartDuringDownload(t *testing.T) {
	for _, corrupt := range []bool{false, true} {
		t.Run(fmt.Sprint("corrupt=", corrupt), func(t *testing.T) {
			l := testLibrary(t)
			dir := t.TempDir()
			store := newStore(t, dir)
			q, id := partial(t, l, store, stalled)
			// Capture the last durable checkpoint while the request is in flight.
			saved, err := store.Load()
			if err != nil || len(saved) != 1 || saved[0].State != Transferring {
				t.Fatal(saved, err)
			}
			q.Close()
			if err = store.Save(saved[0]); err != nil {
				t.Fatal(err)
			}
			store.Close()
			// Simulate a write that reached disk after that checkpoint.
			tail := data[:6] + "uncommitted"
			if corrupt {
				tail = "X" + tail[1:]
			}
			if err = os.WriteFile(part(l, id), []byte(tail), 0600); err != nil {
				t.Fatal(err)
			}
			next := reopen(t, l.dir.Name(), l.id)
			q = queue(t, next, newStore(t, dir), func(w http.ResponseWriter, r *http.Request) {
				resumed(t, w, r)
			})
			if corrupt {
				j := wait(t, q, id, Failed)
				if j.Problem != ErrDigest.Error() || j.ProblemCode != "verification" {
					t.Fatal(j)
				}
				missing(t, final(l))
			} else {
				wait(t, q, id, Complete)
				content(t, final(l), data)
				missing(t, part(l, id))
			}
		})
	}
}

func TestShareDisappears(t *testing.T) {
	l := testLibrary(t)
	store := newStore(t, t.TempDir())
	var next atomic.Bool
	release := make(chan struct{})
	q, id := partial(t, l, store, func(w http.ResponseWriter, r *http.Request) {
		if next.Load() {
			resumed(t, w, r)
			return
		}
		fmt.Fprint(w, data[:6])
		w.(http.Flusher).Flush()
		select {
		case <-release:
			fmt.Fprint(w, data[6:])
		case <-r.Context().Done():
		}
	})
	root := l.dir.Name()
	if err := os.Rename(root, root+".away"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	close(release)
	j := wait(t, q, id, WaitingStorage)
	if j.Items[0].Offset != 6 {
		t.Fatal(j)
	}
	missing(t, filepath.Join(root, "org"))
	if err := os.Remove(root); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(root+".away", root); err != nil {
		t.Fatal(err)
	}
	content(t, part(l, id), data[:6])
	if !errors.Is(q.Resume(id), ErrStorage) {
		t.Fatal("lost session reused")
	}
	q.Close()
	next.Store(true)
	q = queue(t, reopen(t, root, l.id), store, func(w http.ResponseWriter, r *http.Request) { resumed(t, w, r) })
	if err := q.Resume(id); err != nil {
		t.Fatal(err)
	}
	wait(t, q, id, Complete)
	content(t, final(l), data)
}

func TestResumeResponses(t *testing.T) {
	for _, tc := range []struct {
		status int
		cr     string
		want   State
	}{
		{200, "", Paused}, {416, "bytes */16", Paused}, {206, "bytes 0-9/16", Paused}, {206, "bytes 6-15/17", Paused}, {206, "bytes 6-15/16", Complete},
	} {
		t.Run(fmt.Sprint(tc.status, tc.cr), func(t *testing.T) {
			l := testLibrary(t)
			q, id := partial(t, l, newStore(t, t.TempDir()), func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Range") == "" {
					stalled(w, r)
					return
				}
				if r.Header.Get("Range") != "bytes=6-" {
					t.Error("wrong offset")
				}
				w.Header().Set("Content-Range", tc.cr)
				w.WriteHeader(tc.status)
				if tc.status == 200 {
					fmt.Fprint(w, data)
				} else {
					fmt.Fprint(w, data[6:])
				}
			})
			if err := q.Pause(id); err != nil {
				t.Fatal(err)
			}
			wait(t, q, id, Paused)
			if err := q.Resume(id); err != nil {
				t.Fatal(err)
			}
			j := wait(t, q, id, tc.want)
			if tc.want == Paused {
				if !strings.Contains(j.Problem, ErrRange.Error()) || j.ProblemCode != "range" {
					t.Fatal(j)
				}
				content(t, part(l, id), data[:6])
				missing(t, final(l))
			} else {
				content(t, final(l), data)
			}
		})
	}
}

func TestCancelDuringTransfer(t *testing.T) {
	for _, replace := range []bool{false, true} {
		t.Run(fmt.Sprint("foreign=", replace), func(t *testing.T) {
			l := testLibrary(t)
			q, id := partial(t, l, newStore(t, t.TempDir()), stalled)
			p := part(l, id)
			clutter := filepath.Join(filepath.Dir(p), ".DS_Store")
			if err := os.WriteFile(clutter, []byte("mac"), 0600); err != nil {
				t.Fatal(err)
			}
			if replace {
				if err := os.Rename(p, p+".aside"); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte("foreign"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			err := q.Cancel(id)
			if replace {
				if err == nil {
					t.Fatal("replaced part accepted")
				}
				content(t, p, "foreign")
			} else {
				if err != nil {
					t.Fatal(err)
				}
				wait(t, q, id, Canceled)
				missing(t, p)
			}
			missing(t, final(l))
			content(t, clutter, "mac")
		})
	}
}

func TestCancelDuringPublication(t *testing.T) {
	l := testLibrary(t)
	q := queue(t, l, newStore(t, t.TempDir()), full)
	entered, release := make(chan struct{}), make(chan struct{})
	q.rename = func(a int, b string, c int, d string, flags uint) error {
		close(entered)
		<-release
		return unix.Renameat2(a, b, c, d, flags)
	}
	id := enqueue(t, q)
	select {
	case <-entered:
	case <-time.After(4 * time.Second):
		close(release)
		t.Fatal("no publication")
	}
	err := q.Cancel(id)
	close(release)
	if !errors.Is(err, ErrPublishing) {
		t.Fatal(err)
	}
	wait(t, q, id, Complete)
	content(t, final(l), data)
}

func TestSpaceReservation(t *testing.T) {
	l := testLibrary(t)
	q := queue(t, l, newStore(t, t.TempDir()), stalled)
	q.free = func() (uint64, error) { return DefaultMargin + 25, nil }
	id := enqueue(t, q)
	other := selection()
	other.Revision.Repo = "org/second"
	check, err := q.Preflight(other)
	if !errors.Is(err, unix.ENOSPC) || check.Reserved != 16 || check.Margin != DefaultMargin {
		t.Fatal(check, err)
	}
	if _, err = q.Enqueue(other); !errors.Is(err, unix.ENOSPC) {
		t.Fatal(err)
	}
	if err = q.Cancel(id); err != nil {
		t.Fatal(err)
	}
	if s, err := q.Preflight(other); err != nil || s.Reserved != 0 {
		t.Fatal(s, err)
	}
}

func TestPublicationErrors(t *testing.T) {
	for _, failure := range []error{unix.EXDEV, unix.ENOSPC} {
		t.Run(failure.Error(), func(t *testing.T) {
			l := testLibrary(t)
			q := queue(t, l, newStore(t, t.TempDir()), full)
			q.rename = func(int, string, int, string, uint) error { return failure }
			id := enqueue(t, q)
			j := wait(t, q, id, Recovery)
			if j.Problem != failure.Error() {
				t.Fatal(j)
			}
			missing(t, final(l))
			content(t, part(l, id), data)
			if !errors.Is(q.Cancel(id), ErrPublishing) {
				t.Fatal("abandoned publication")
			}
		})
	}
}

func TestGitHashAndMultipleFiles(t *testing.T) {
	l := testLibrary(t)
	q := queue(t, l, newStore(t, t.TempDir()), full)
	s := selection()
	s.Revision.Ref = "dev/small"
	s.Files = append(s.Files, hub.File{Path: "sub/config.json", Size: 16, Algorithm: "git-sha1", Hash: fmt.Sprintf("%x", sha1.Sum([]byte("blob 16\x00"+data)))})
	id, err := q.Enqueue(s)
	if err != nil {
		t.Fatal(err)
	}
	j := wait(t, q, id, Complete)
	for _, it := range j.Items {
		if !it.Published || !strings.HasPrefix(it.Destination, "org/model--rev-dev-small-") {
			t.Fatal(it)
		}
		content(t, filepath.Join(l.dir.Name(), it.Destination), data)
	}
}

func TestPauseFlushesUnsyncedBatch(t *testing.T) {
	const prefix = 256 << 10
	payload := strings.Repeat("p", prefix) + "tail"
	l := testLibrary(t)
	store := newStore(t, t.TempDir())
	q := queue(t, l, store, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") == "" {
			fmt.Fprint(w, payload[:prefix])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		if r.Header.Get("Range") != "bytes=262144-" {
			t.Error("wrong durable offset")
		}
		w.Header().Set("Content-Range", "bytes 262144-262147/262148")
		w.WriteHeader(206)
		fmt.Fprint(w, "tail")
	})
	s := selection()
	s.Files[0].Hash = fmt.Sprintf("%x", sha256.Sum256([]byte(payload)))
	s.Files[0].Size = int64(len(payload))
	id, err := q.Enqueue(s)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return q.Jobs()[0].Received == prefix })
	if q.Jobs()[0].Items[0].Offset != 0 {
		t.Fatal("progress became durable before sync")
	}
	if err = q.Pause(id); err != nil {
		t.Fatal(err)
	}
	saved, err := store.Load()
	if err != nil || len(saved) != 1 || saved[0].State != Paused || saved[0].Items[0].Offset != prefix {
		t.Fatal(saved, err)
	}
	if err = q.Resume(id); err != nil {
		t.Fatal(err)
	}
	wait(t, q, id, Complete)
	content(t, final(l), payload)
}

func TestProblemSurvivesRestartAndClearsOnResume(t *testing.T) {
	l := testLibrary(t)
	store := newStore(t, t.TempDir())
	q := queue(t, l, store, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	})
	id := enqueue(t, q)
	failed := wait(t, q, id, Failed)
	q.Close()

	q = queue(t, reopen(t, l.dir.Name(), l.id), store, full)
	jobs, _ := q.Observe()
	if len(jobs) != 1 || jobs[0].ProblemCode != "access" || jobs[0].Problem != failed.Problem || !strings.Contains(jobs[0].Problem, "403") {
		t.Fatal(jobs)
	}
	if err := q.Resume(id); err != nil {
		t.Fatal(err)
	}
	done := wait(t, q, id, Complete)
	if done.ProblemCode != "" || done.Problem != "" {
		t.Fatal("stale problem after resume", done)
	}
}
