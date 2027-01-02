package download

import (
	"crypto/sha1"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"golang.org/x/sys/unix"
)

func inboxFixture(t *testing.T) (*Queue, string) {
	l := testLibrary(t)
	q := queue(t, l, newStore(t, t.TempDir()), full)
	dir := filepath.Join(l.dir.Name(), "_import", "org--model")
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	writeFixture(t, dir+"/one.gguf", []byte(data))
	return q, dir
}
func localReview(t *testing.T, q *Queue) ImportResult {
	t.Helper()
	r, e := q.Identify(t.Context(), nil, "org--model", "org/model", "", "", true)
	if e != nil {
		t.Fatal(e)
	}
	return r
}
func TestImportHistory(t *testing.T) {
	for _, scenario := range []string{"exact", "subset", "limit", "rate", "no match", "conflict"} {
		t.Run(scenario, func(t *testing.T) {
			q, dir := inboxFixture(t)
			if scenario == "exact" {
				writeFixture(t, dir+"/config.json", []byte(data))
			}
			if scenario == "limit" {
				if err := q.ConfigureImports("", 1); err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "conflict" {
				s := selection()
				s.Files[0].Path = "one.gguf"
				installSelection(t, q, s)
				writeFixture(t, q.lib.dir.Name()+"/org/model/one.gguf", []byte("tampered"))
			}
			l := q.Imports(true)
			if l.At != "" || len(l.Items) != 1 || l.Items[0].Repo != "org/model" {
				t.Fatal(l)
			}
			calls := 0
			client := hub.New("").WithTransport(transport(func(req *http.Request) (*http.Response, error) {
				calls++
				body := "[]"
				status := 200
				switch {
				case scenario == "rate":
					status = 429
				case strings.Contains(req.URL.Path, "/commits/"):
					body = fmt.Sprintf(`[{"id":"%s"},{"id":"%s"}]`, strings.Repeat("a", 40), commit)
				case strings.HasSuffix(req.URL.Path, commit) && scenario != "no match":
					body = fmt.Sprintf(`[{"type":"file","path":"one.gguf","size":16,"lfs":{"size":16,"oid":"%s"}},{"type":"file","path":"config.json","size":16,"oid":"%x"}]`, selection().Files[0].Hash, sha1.Sum([]byte("blob 16\x00"+data)))
				}
				return &http.Response{Body: io.NopCloser(strings.NewReader(body)), StatusCode: status, Header: http.Header{}, Request: req}, nil
			}))
			r, e := q.Identify(t.Context(), client, "org--model", "org/model", "", "", false)
			if scenario == "rate" {
				var h *hub.HTTPError
				if !errors.As(e, &h) || h.Status != 429 || calls != 1 {
					t.Fatal(e, calls)
				}
				return
			}
			if e != nil {
				t.Fatal(e)
			}
			local := scenario == "limit" || scenario == "no match"
			if local {
				if r.Commit != "" || scenario == "limit" && calls != 2 {
					t.Fatal(r, calls)
				}
			} else if r.Commit != commit || len(r.Matched) != len(r.Files) || len(r.Extra) != 2-len(r.Files) {
				t.Fatal(r)
			}
			e = q.AdoptImport(r.Name, r.Token, local)
			if scenario == "conflict" {
				if e == nil {
					t.Fatal("accepted conflict")
				}
				content(t, dir+"/one.gguf", data)
				return
			}
			if e != nil {
				t.Fatal(e)
			}
			m, e := q.catalog.Installed("org/model")
			if e != nil || m == nil || len(m.Explicit) != len(r.Files) || fixed(m.Revision) != local {
				t.Fatal(m, e)
			}
			if v := verifyRun(t, q, ""); v.State != "Finished" {
				t.Fatal(v)
			}
			if _, e = q.PreviewDelete(m.Folder); e != nil {
				t.Fatal(e)
			}
		})
	}
}
func TestImportChangesAndCrossDevice(t *testing.T) {
	for _, scenario := range []string{"write", "exdev", "crash"} {
		t.Run(scenario, func(t *testing.T) {
			q, dir := inboxFixture(t)
			writeFixture(t, dir+"/two", []byte(data))
			r := localReview(t, q)
			if scenario == "write" {
				writeFixture(t, dir+"/two", []byte(strings.Repeat("x", 16)))
			} else {
				orig := q.rename
				q.rename = func(fd int, n string, to int, d string, f uint) error {
					if scenario == "exdev" {
						return unix.EXDEV
					}
					if n == "two" {
						return unix.EIO
					}
					return orig(fd, n, to, d, f)
				}
			}
			e := q.AdoptImport(r.Name, r.Token, true)
			if e == nil || scenario == "exdev" && !errors.Is(e, unix.EXDEV) {
				t.Fatal(e)
			}
			if scenario != "crash" {
				content(t, dir+"/one.gguf", data)
				return
			}
			q.Close()
			q = queue(t, q.lib, q.catalog, full)
			pending := q.Imports(false).Pending
			if len(pending) != 1 {
				t.Fatal(pending)
			}
			if e = q.RecoverImport(pending[0].Folder, pending[0].Token, false); e != nil {
				t.Fatal(e)
			}
			m, e := q.catalog.Installed("org/model")
			if e != nil || m == nil || len(m.Files) != 2 {
				t.Fatal(m, e)
			}
			checkCount(t, q.catalog, "SELECT count(*) FROM adoption", 0)
		})
	}
}
func TestCacheInode(t *testing.T) {
	q, dir := inboxFixture(t)
	name := "models--org--model"
	root := filepath.Join(filepath.Dir(dir), name)
	for _, p := range []string{"blobs", "refs", "snapshots/" + commit} {
		if e := os.MkdirAll(root+"/"+p, 0755); e != nil {
			t.Fatal(e)
		}
	}
	blob := "blobs/" + selection().Files[0].Hash
	writeFixture(t, root+"/"+blob, []byte(data))
	writeFixture(t, root+"/refs/main", []byte(commit))
	before, _ := os.Stat(root + "/" + blob)
	if e := os.Symlink("../../"+blob, root+"/snapshots/"+commit+"/one.gguf"); e != nil {
		t.Fatal(e)
	}
	r, e := q.Identify(t.Context(), nil, name, "org/model", "", commit, true)
	if e != nil {
		t.Fatal(e)
	}
	if e = q.AdoptImport(name, r.Token, true); e != nil {
		t.Fatal(e)
	}
	after, e := os.Stat(q.lib.dir.Name() + "/org/model/one.gguf")
	if e != nil || !os.SameFile(before, after) {
		t.Fatal(e)
	}
	missing(t, root)
}
func TestAcceptLocal(t *testing.T) {
	q, _ := inboxFixture(t)
	installSelection(t, q, selection())
	writeFixture(t, final(q.lib), []byte("changed"))
	verifyRun(t, q, "")
	reports, _, e := q.Reports()
	if e != nil || len(reports) != 1 {
		t.Fatal(reports, e)
	}
	if e = q.AcceptLocal("org/model", reports[0].ID); e != nil {
		t.Fatal(e)
	}
	m, e := q.catalog.Installed("org/model")
	if e != nil || m.Revision.RefKind != "local" {
		t.Fatal(m, e)
	}
	verifyRun(t, q, "")
	reports, _, e = q.Reports()
	if e != nil || len(reports) != 1 || len(reports[0].Bad) > 0 {
		t.Fatal(reports, e)
	}
}

func TestImportScheduleAndMetadata(t *testing.T) {
	q, dir := inboxFixture(t)
	plain := filepath.Dir(dir) + "/weights"
	if e := os.Rename(dir, plain); e != nil {
		t.Fatal(e)
	}
	writeFixture(t, plain+"/config.json", []byte(`{"_name_or_path": "team/Delta"}`))
	if got := q.Imports(true); len(got.Items) != 1 || got.Items[0].Repo != "team/Delta" {
		t.Fatal(got)
	}
	if e := q.ConfigureImports("14:00", 40); e != nil {
		t.Fatal(e)
	}
	q.Close()
	q = queue(t, q.lib, q.catalog, full)
	if got := q.Imports(false); got.At != "14:00" || got.Depth != 40 || len(got.Items) != 0 {
		t.Fatal(got)
	}
	if e := q.ConfigureImports("", 20); e != nil {
		t.Fatal(e)
	}
}

func TestMergeLocalImport(t *testing.T) {
	q, d := inboxFixture(t)
	for i := 0; i < 2; i++ {
		if i == 1 {
			writeFixture(t, d+"/other", []byte(data))
		}
		r := localReview(t, q)
		if e := q.AdoptImport(r.Name, r.Token, true); e != nil {
			t.Fatal(e)
		}
	}
	m, e := q.catalog.Installed("org/model")
	if e != nil || len(m.Files) != 2 {
		t.Fatal(e, m)
	}
}

func TestImportBudgetExhaustion(t *testing.T) {
	q, _ := inboxFixture(t)
	calls := 0
	client := hub.New("").WithTransport(transport(func(req *http.Request) (*http.Response, error) {
		calls++
		headers := http.Header{}
		headers.Set("RateLimit", `"api";r=0;t=45`)
		return &http.Response{Request: req, Body: io.NopCloser(strings.NewReader(`[{"id":"` + commit + `"}]`)), Header: headers, StatusCode: 200}, nil
	}))
	for range 2 {
		_, e := q.Identify(t.Context(), client, "org--model", "org/model", "", "", false)
		var h *hub.HTTPError
		if !errors.As(e, &h) || h.Status != 429 || calls != 1 {
			t.Fatal(e, calls)
		}
	}
}

func TestImportUntrustedPaths(t *testing.T) {
	q, d := inboxFixture(t)
	if e := os.Symlink("../outside", d+"/link"); e != nil {
		t.Fatal(e)
	}
	for _, name := range []string{"org--model", "../org", "org--model/../org--model"} {
		if _, e := q.Identify(t.Context(), nil, name, "org/model", "", "", true); e == nil {
			t.Fatal(name)
		}
	}
}

func TestAcceptRejectsStaleReport(t *testing.T) {
	q, _ := inboxFixture(t)
	installSelection(t, q, selection())
	writeFixture(t, final(q.lib), []byte("edited"))
	verifyRun(t, q, "")
	reports, _, e := q.Reports()
	if e != nil || len(reports) != 1 {
		t.Fatal(e)
	}
	writeFixture(t, final(q.lib), []byte("edited again"))
	if e = q.AcceptLocal("org/model", reports[0].ID); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
}
