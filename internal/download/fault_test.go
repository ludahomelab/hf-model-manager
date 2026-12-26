package download

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"golang.org/x/sys/unix"
)

func TestDiskFullAtSync(t *testing.T) {
	l := testLibrary(t)
	store := newStore(t, t.TempDir())
	q := queue(t, l, store, full)
	q.syncPart = func(f, dir *os.File) error {
		st, err := f.Stat()
		if err != nil {
			return err
		}
		if st.Size() > 0 {
			return unix.ENOSPC
		}
		return syncEntry(f, dir)
	}
	id := enqueue(t, q)
	j := wait(t, q, id, WaitingSpace)
	if j.Items[0].Offset != 0 || j.Problem != unix.ENOSPC.Error() {
		t.Fatal(j)
	}
	durable, err := store.Load()
	if err != nil || len(durable) != 1 || durable[0].Items[0].Offset != 0 {
		t.Fatal(durable, err)
	}
	missing(t, final(l))
	q.syncPart = syncEntry
	if err = q.Resume(id); err != nil {
		t.Fatal(err)
	}
	wait(t, q, id, Complete)
	content(t, final(l), data)
}

func TestRecoveryAfterRename(t *testing.T) {
	l := testLibrary(t)
	store := newStore(t, t.TempDir())
	q := queue(t, l, store, full)
	var intent Job
	q.rename = func(fd int, name string, out int, dest string, flags uint) error {
		jobs, err := store.Load()
		if err != nil || len(jobs) != 1 {
			return unix.EIO
		}
		intent = jobs[0]
		return unix.Renameat2(fd, name, out, dest, flags)
	}
	id := enqueue(t, q)
	wait(t, q, id, Complete)
	q.Close()
	if intent.State != Publishing || intent.Items[0].Published || intent.Items[0].Offset != 16 {
		t.Fatal(intent)
	}
	// Reopen with the checkpoint that existed at the exact time of rename.
	if err := store.Save(intent); err != nil {
		t.Fatal(err)
	}
	q = queue(t, l, store, func(w http.ResponseWriter, r *http.Request) { t.Error("recovery used network"); http.NotFound(w, r) })
	wait(t, q, id, Complete)
	content(t, final(l), data)
	missing(t, part(l, id))
}

func TestHashMismatchStopsEntireSelection(t *testing.T) {
	l := testLibrary(t)
	q := queue(t, l, newStore(t, t.TempDir()), full)
	s := selection()
	bad := s.Files[0]
	bad.Path = "bad.bin"
	bad.Hash = strings.Repeat("0", 64)
	s.Files = append(s.Files, bad)
	id, err := q.Enqueue(s)
	if err != nil {
		t.Fatal(err)
	}
	j := wait(t, q, id, Failed)
	if j.Problem != ErrDigest.Error() {
		t.Fatal(j)
	}
	for _, it := range j.Items {
		missing(t, filepath.Join(l.dir.Name(), it.Destination))
	}
	if err = q.Cancel(id); err != nil {
		t.Fatal(err)
	}
	for i := range j.Items {
		missing(t, filepath.Join(l.dir.Name(), "org/model", partName(id, i)))
	}
}

func TestStorageIsolation(t *testing.T) {
	l := testLibrary(t)
	directory := t.TempDir()
	store := newStore(t, directory)
	if second, err := openCatalog(directory, describe); err == nil {
		second.Close()
		t.Fatal("second writer admitted")
	}
	if q, err := NewQueue(l, store, Options{}); err == nil {
		q.Close()
		t.Fatal("container storage accepted")
	}
	for _, name := range []string{"../file", "x/../../file", ".hfmm-root", ".hfmm.json", "x/._junk", "CON", "sub/desktop.ini", "/etc/passwd", "a\\b"} {
		s := selection()
		s.Files[0].Path = name
		if _, err := plan(s); err == nil {
			t.Error(name)
		}
	}
	for _, paths := range [][]string{{"file", "FILE"}, {"é", "e\u0301"}, {"a/x.gguf", "b/x.gguf"}, {"dir", "dir/file"}} {
		s := selection()
		s.Files = append(s.Files, s.Files[0])
		for i, p := range paths {
			s.Files[i].Path = p
		}
		if _, err := plan(s); !errors.Is(err, ErrConflict) {
			t.Error(paths, err)
		}
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(l.dir.Name(), "org")); err != nil {
		t.Fatal(err)
	}
	q := queue(t, l, store, full)
	if _, err := q.Enqueue(selection()); err == nil {
		t.Fatal("symlink accepted")
	}
	missing(t, filepath.Join(outside, "model"))
}

func TestDoNotReplaceConcurrentFile(t *testing.T) {
	l := testLibrary(t)
	q := queue(t, l, newStore(t, t.TempDir()), full)
	q.rename = func(fd int, part string, out int, dest string, flags uint) error {
		if err := os.WriteFile(final(l), []byte("foreign"), 0600); err != nil {
			return err
		}
		return unix.Renameat2(fd, part, out, dest, flags)
	}
	id := enqueue(t, q)
	wait(t, q, id, Recovery)
	content(t, part(l, id), data)
	content(t, final(l), "foreign")
}

func TestRedirectsAndBackoff(t *testing.T) {
	l := testLibrary(t)
	var requests atomic.Int32
	q := queue(t, l, newStore(t, t.TempDir()), func(w http.ResponseWriter, r *http.Request) {
		switch r.Host {
		case "huggingface.co":
			if r.Header.Get("Authorization") != "Bearer mock" {
				t.Error("missing bearer")
			}
			if requests.Add(1) == 1 {
				w.Header().Set("Retry-After", "0")
				w.WriteHeader(429)
				return
			}
			w.Header().Set("X-Repo-Commit", commit)
			w.Header().Set("X-Linked-Etag", selection().Files[0].Hash)
			http.Redirect(w, r, "https://us.aws.cdn.hf.co/part", 302)
		case "us.aws.cdn.hf.co":
			if r.Header.Get("Authorization") != "" || r.Header.Get("Referer") != "" {
				t.Error("credentials forwarded")
			}
			if requests.Load() == 2 {
				w.WriteHeader(403)
				return
			}
			fmt.Fprint(w, data)
		default:
			t.Error("unexpected host", r.Host)
		}
	})
	j := wait(t, q, enqueue(t, q), Complete)
	if j.Attempts != 0 || !j.RateLimitUntil.IsZero() || requests.Load() != 3 {
		t.Fatal(j, requests.Load())
	}
	content(t, final(l), data)
}

func TestRejectContradictoryOrUntrustedResponse(t *testing.T) {
	for _, header := range []string{"Location", "X-Linked-Etag", "X-Repo-Commit", "X-Linked-Size", "Content-Encoding"} {
		t.Run(header, func(t *testing.T) {
			src := mockSource(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Host != "huggingface.co" {
					t.Error("untrusted redirect followed")
				}
				switch header {
				case "Location":
					http.Redirect(w, r, "https://127.0.0.1/untrusted", 302)
				case "Content-Encoding":
					w.Header().Set(header, "gzip")
					fmt.Fprint(w, data)
				default:
					w.Header().Set(header, strings.Repeat("a", 64))
					fmt.Fprint(w, data)
				}
			})
			s := selection()
			body, err := src.stream(t.Context(), s.Revision, s.Files[0], 0)
			if body != nil {
				body.Close()
			}
			if !errors.Is(err, ErrMetadata) {
				t.Fatal(header, err)
			}
		})
	}
}

func TestCustomMargin(t *testing.T) {
	l := testLibrary(t)
	q, err := newQueue(l, newStore(t, t.TempDir()), Options{Margin: 128}, mockSource(t, full))
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	q.free = func() (uint64, error) { return 143, nil }
	if _, err = q.Preflight(selection()); !errors.Is(err, unix.ENOSPC) {
		t.Fatal(err)
	}
	q.free = func() (uint64, error) { return 144, nil }
	if s, err := q.Preflight(selection()); err != nil || s.Margin != 128 || s.Remaining != 16 {
		t.Fatal(s, err)
	}
}

func TestUnpinnedJobRejected(t *testing.T) {
	s := selection()
	s.Revision.SHA = "main"
	if _, err := plan(s); err == nil {
		t.Fatal("unpinned plan")
	}
	s = selection()
	s.Files = []hub.File{{Path: "test", Algorithm: "sha256", Hash: "missing"}}
	if _, err := plan(s); err == nil {
		t.Fatal("bad digest")
	}
}
