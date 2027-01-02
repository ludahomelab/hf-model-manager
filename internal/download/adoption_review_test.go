package download

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"golang.org/x/sys/unix"
)

func TestRenameBoundary(t *testing.T) {
	for _, local := range []bool{false, true} {
		for _, attack := range []string{"edit", "replace", "occupied", "success"} {
			t.Run(fmt.Sprint(local, "-", attack), func(t *testing.T) {
				q, d := inboxFixture(t)
				src := d + "/one.gguf"
				dest := q.lib.dir.Name() + "/org/model/one.gguf"
				if e := os.Chmod(src, 0600); e != nil {
					t.Fatal(e)
				}
				st, _ := os.Stat(src)
				r := localReview(t, q)
				if !local {
					r.Commit = commit
					q.inbox.list.Results[r.Name] = r
				}
				other := strings.Repeat("x", len(data))
				q.rename = func(fd int, n string, to int, name string, flags uint) error {
					if attack == "replace" {
						if e := os.Rename(src, src+".saved"); e != nil {
							t.Fatal(e)
						}
					}
					if attack != "success" {
						writeFixture(t, src, []byte(other))
						if e := os.Chtimes(src, st.ModTime(), st.ModTime()); e != nil {
							t.Fatal(e)
						}
					}
					e := unix.Renameat2(fd, n, to, name, flags)
					if attack == "occupied" {
						writeFixture(t, src, []byte("new"))
					}
					return e
				}
				e := q.AdoptImport(r.Name, r.Token, local)
				if attack == "success" {
					if e != nil {
						t.Fatal(e)
					}
					info, e := os.Stat(dest)
					if e != nil || info.Mode().Perm() != q.publishMode || !os.SameFile(info, st) {
						t.Fatal(info, e)
					}
					content(t, dest, data)
					return
				}
				if !errors.Is(e, ErrImportChanged) {
					t.Fatal(e)
				}
				checkCount(t, q.catalog, "SELECT count(*) FROM models", 0)
				if attack == "occupied" {
					content(t, dest, other)
					content(t, src, "new")
					p := q.Imports(false).Pending[0]
					if q.RecoverImport(p.Folder, p.Token, true) == nil {
						t.Fatal("overwrote upload")
					}
					content(t, dest, other)
					content(t, src, "new")
					return
				}
				if attack == "replace" {
					content(t, src+".saved", data)
				}
				missing(t, dest)
				content(t, src, other)
				checkCount(t, q.catalog, "SELECT count(*) FROM adoption", 0)
			})
		}
	}
}

func interruptedImport(t *testing.T) (*Queue, string) {
	t.Helper()
	q, d := inboxFixture(t)
	writeFixture(t, d+"/two", []byte(data))
	r := localReview(t, q)
	q.rename = func(fd int, n string, to int, dest string, flags uint) error {
		if n == "two" {
			return unix.EIO
		}
		return unix.Renameat2(fd, n, to, dest, flags)
	}
	if !errors.Is(q.AdoptImport(r.Name, r.Token, true), ErrAdoptionPending) {
		t.Fatal("missing recovery")
	}
	q.Close()
	return queue(t, q.lib, q.catalog, full), d
}

func TestImportRecoveryIsolation(t *testing.T) {
	for _, scenario := range []string{"changed", "occupied", "catalog", "pool"} {
		t.Run(scenario, func(t *testing.T) {
			q, d := interruptedImport(t)
			p := q.Imports(false).Pending[0]
			if _, e := q.Identify(t.Context(), nil, "org--model/two", "other/repo", "", "", true); !errors.Is(e, ErrAdoptionPending) {
				t.Fatal(e)
			}
			if _, e := q.PreviewDelete("org/model"); e == nil {
				t.Fatal("unreserved target")
			}
			sel := selection()
			sel.Revision.Repo = "other/repo"
			installSelection(t, q, sel)
			dest := q.lib.dir.Name() + "/org/model/two"
			switch scenario {
			case "changed":
				writeFixture(t, d+"/two", []byte("client edit"))
			case "occupied":
				writeFixture(t, dest, []byte("unrelated"))
			case "catalog":
				mustExec(t, q.catalog, "CREATE TRIGGER fail_install BEFORE INSERT ON models BEGIN SELECT RAISE(ABORT,'interrupted'); END")
				if q.RecoverImport(p.Folder, p.Token, false) == nil {
					t.Fatal("wanted failure")
				}
				mustExec(t, q.catalog, "DROP TRIGGER fail_install")
				q.Close()
				q = queue(t, q.lib, q.catalog, full)
				p = q.Imports(false).Pending[0]
				if e := q.RecoverImport(p.Folder, p.Token, false); e != nil {
					t.Fatal(e)
				}
				if e := q.RecoverImport(p.Folder, p.Token, false); !errors.Is(e, ErrState) {
					t.Fatal(e)
				}
				content(t, dest, data)
				return
			case "pool":
				q.Close()
				empty := t.TempDir()
				id, e := q.catalog.replace(empty, previewFixture(t, empty), q.lib.id, describe)
				if e != nil {
					t.Fatal(e)
				}
				q = queue(t, reopen(t, empty, id), q.catalog, full)
				if len(q.Imports(false).Pending) > 0 {
					t.Fatal("stale adoption")
				}
				missing(t, empty+"/org")
				return
			}
			q.Close()
			q = queue(t, q.lib, q.catalog, full)
			p = q.Imports(false).Pending[0]
			if q.RecoverImport(p.Folder, p.Token, false) == nil {
				t.Fatal("unsafe resume")
			}
			p = q.Imports(false).Pending[0]
			if e := q.RecoverImport(p.Folder, p.Token, true); e != nil {
				t.Fatal(e)
			}
			content(t, d+"/one.gguf", data)
			if scenario == "occupied" {
				content(t, dest, "unrelated")
			} else {
				content(t, d+"/two", "client edit")
			}
			content(t, q.lib.dir.Name()+"/other/repo/model.safetensors", data)
		})
	}
}
func TestCacheCleanupReplacement(t *testing.T) {
	for _, scenario := range []string{"link", "ref", "shared", "late"} {
		t.Run(scenario, func(t *testing.T) {
			q, d := inboxFixture(t)
			name := "models--org--model"
			root := filepath.Dir(d) + "/" + name
			for _, dir := range []string{"refs", "blobs", "snapshots/" + commit} {
				if e := os.MkdirAll(root+"/"+dir, 0755); e != nil {
					t.Fatal(e)
				}
			}
			blob := "blobs/" + selection().Files[0].Hash
			ref := root + "/refs/main"
			link := root + "/snapshots/" + commit + "/file"
			writeFixture(t, ref, []byte(commit))
			writeFixture(t, root+"/"+blob, []byte(data))
			if e := os.Symlink("../../"+blob, link); e != nil {
				t.Fatal(e)
			}
			r, e := q.Identify(t.Context(), nil, name, "org/model", "", commit, true)
			if e != nil {
				t.Fatal(e)
			}
			share := func() {
				dir := root + "/snapshots/" + strings.Repeat("2", 40)
				if e := os.Mkdir(dir, 0755); e != nil {
					t.Fatal(e)
				}
				if e := os.Symlink("../../"+blob, dir+"/file"); e != nil {
					t.Fatal(e)
				}
			}
			if scenario == "shared" {
				share()
			}
			q.rename = func(fd int, n string, to int, dest string, flags uint) error {
				if strings.HasSuffix(blob, n) {
					switch scenario {
					case "link":
						if e := os.Rename(link, link+".old"); e != nil {
							t.Fatal(e)
						}
						if e := os.Symlink("../../"+blob, link); e != nil {
							t.Fatal(e)
						}
					case "ref":
						if e := os.Rename(ref, ref+".old"); e != nil {
							t.Fatal(e)
						}
						writeFixture(t, ref, []byte(commit))
					case "late":
						share()
					}
				}
				return unix.Renameat2(fd, n, to, dest, flags)
			}
			e = q.AdoptImport(name, r.Token, true)
			if scenario == "late" || scenario == "shared" {
				if e == nil {
					t.Fatal("shared blob moved")
				}
				if scenario == "late" {
					p := q.Imports(false).Pending[0]
					if e = q.RecoverImport(p.Folder, p.Token, true); e != nil {
						t.Fatal(e)
					}
				}
				content(t, root+"/"+blob, data)
				return
			}
			if e != nil {
				t.Fatal(e)
			}
			if scenario == "link" {
				if target, e := os.Readlink(link); e != nil || target != "../../"+blob {
					t.Fatal(target, e)
				}
			} else {
				content(t, ref, commit)
			}
		})
	}
}

func TestLocalLifecycle(t *testing.T) {
	q, _ := inboxFixture(t)
	installSelection(t, q, selection())
	models, e := q.catalog.Tracked()
	if e != nil {
		t.Fatal(e)
	}
	if e = q.catalog.record(models[0], &Candidate{SHA: commit}); e != nil {
		t.Fatal(e)
	}
	writeFixture(t, final(q.lib), []byte("replacement"))
	verifyRun(t, q, "")
	reports, _, _ := q.Reports()
	r := reports[0]
	if e = q.AcceptLocal(r.Folder, r.ID); e != nil {
		t.Fatal(e)
	}
	if e = q.AcceptLocal(r.Folder, r.ID); !errors.Is(e, ErrState) {
		t.Fatal(e)
	}
	checkCount(t, q.catalog, "SELECT count(*) FROM models WHERE tracked_ref='' AND pinned=1 AND ignored_sha IS NULL", 1)
	checkCount(t, q.catalog, "SELECT count(*) FROM candidates", 0)
	tracker, e := newTracker(q.catalog, "")
	if e != nil {
		t.Fatal(e)
	}
	tracker.client = hub.New("").WithTransport(transport(func(*http.Request) (*http.Response, error) { t.Fatal("Local contacted Hub"); return nil, ErrState }))
	if e = tracker.Check(t.Context()); e != nil {
		t.Fatal(e)
	}
	verifyRun(t, q, "")
	p, e := q.PreviewDelete(r.Folder)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = q.DeleteModel(p); e != nil {
		t.Fatal(e)
	}
	missing(t, final(q.lib))
}

func TestImportLegacyAndReplay(t *testing.T) {
	q, _ := inboxFixture(t)
	a := &Access{c: q.catalog}
	key, e := a.CreateKey("legacy", "manage", true, true)
	if e != nil {
		t.Fatal(e)
	}
	q.Close()
	mustExec(t, q.catalog, "ALTER TABLE api_keys DROP COLUMN imports; DROP TABLE adoption; DROP TABLE import_config; PRAGMA user_version=7")
	if e = q.catalog.migrate(nil); e != nil {
		t.Fatal(e)
	}
	k, e := a.Authenticate(key)
	if e != nil || k.Imports || !k.Swaps || !k.Deletes {
		t.Fatal(k, e)
	}
	q = queue(t, q.lib, q.catalog, full)
	old := localReview(t, q)
	fresh := localReview(t, q)
	if e = q.AdoptImport(old.Name, old.Token, true); !errors.Is(e, ErrState) {
		t.Fatal(e)
	}
	if e = q.AdoptImport(fresh.Name, fresh.Token, true); e != nil {
		t.Fatal(e)
	}
	if e = q.AdoptImport(fresh.Name, fresh.Token, true); !errors.Is(e, ErrState) {
		t.Fatal(e)
	}
}

func TestOverlappingImportClaims(t *testing.T) {
	q, d := inboxFixture(t)
	if e := os.Mkdir(d+"/sub", 0755); e != nil {
		t.Fatal(e)
	}
	writeFixture(t, d+"/sub/two", []byte(data))
	first := localReview(t, q)
	other, e := q.Identify(t.Context(), nil, "org--model/sub", "other/repo", "", "", true)
	if e != nil {
		t.Fatal(e)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	q.rename = func(fd int, n string, to int, dest string, flags uint) error {
		if n == "one.gguf" {
			close(entered)
			<-release
		}
		return unix.Renameat2(fd, n, to, dest, flags)
	}
	done := make(chan error, 1)
	go func() { done <- q.AdoptImport(first.Name, first.Token, true) }()
	<-entered
	e = q.AdoptImport(other.Name, other.Token, true)
	close(release)
	if err := <-done; err != nil || !errors.Is(e, ErrState) {
		t.Fatal(e, err)
	}
	content(t, q.lib.dir.Name()+"/org/model/sub/two", data)
	missing(t, q.lib.dir.Name()+"/other")
}

// FixtureInterruptedImport exposes only the injected failure in the test binary.
func FixtureInterruptedImport(t *testing.T, rt *Runtime, root string) {
	t.Helper()
	_, q, _, e := rt.Session()
	if e != nil {
		t.Fatal(e)
	}
	d := root + "/_import/studio--Delta"
	if e = os.Mkdir(d, 0755); e != nil {
		t.Fatal(e)
	}
	for _, n := range []string{"config.json", "weights.gguf"} {
		writeFixture(t, d+"/"+n, []byte(data))
	}
	r, e := q.Identify(t.Context(), nil, "studio--Delta", "studio/Delta", "", "", true)
	if e != nil {
		t.Fatal(e)
	}
	original := q.rename
	q.rename = func(fd int, n string, to int, dest string, flags uint) error {
		if n == "weights.gguf" {
			return unix.EIO
		}
		return original(fd, n, to, dest, flags)
	}
	defer func() { q.rename = original }()
	if e = q.AdoptImport(r.Name, r.Token, true); !errors.Is(e, ErrAdoptionPending) {
		t.Fatal(e)
	}
}

func TestInterruptedReviewIntegrity(t *testing.T) {
	q, d := interruptedImport(t)
	p := q.Imports(false).Pending[0]
	mustExec(t, q.catalog, "UPDATE adoption SET intent='{}'")
	if e := q.RecoverImport(p.Folder, p.Token, false); !errors.Is(e, ErrConflict) {
		t.Fatal(e)
	}
	content(t, d+"/two", data)
}
func TestInterruptedReviewStorage(t *testing.T) {
	q, d := interruptedImport(t)
	p := q.Imports(false).Pending[0]
	if e := os.Rename(q.lib.dir.Name()+"/"+marker, q.lib.dir.Name()+"/moved"); e != nil {
		t.Fatal(e)
	}
	if e := q.RecoverImport(p.Folder, p.Token, false); !errors.Is(e, ErrStorage) {
		t.Fatal(e)
	}
	content(t, d+"/two", data)
}

func TestRollbackLocations(t *testing.T) {
	for _, scenario := range []string{"missing", "foreign destination", "foreign source", "missing parent", "replaced parent", "replace during rename", "replace parent during rename", "occupied never moved", "changed never moved"} {
		t.Run(scenario, func(t *testing.T) {
			q, dir := interruptedImport(t)
			dst := q.lib.dir.Name() + "/org/model"
			source := dir + "/one.gguf"
			dest := dst + "/one.gguf"
			rename := func(a, b string) {
				t.Helper()
				if e := os.Rename(a, b); e != nil {
					t.Fatal(e)
				}
			}
			replaceParent := func() {
				rename(dir, dir+".saved")
				if e := os.Mkdir(dir, 0755); e != nil {
					t.Fatal(e)
				}
				rename(dir+".saved/two", dir+"/two")
			}
			switch scenario {
			case "missing", "foreign destination", "foreign source":
				rename(dest, dest+".saved")
				if scenario == "foreign destination" {
					writeFixture(t, dest, []byte("unrelated"))
				}
				if scenario == "foreign source" {
					writeFixture(t, source, []byte("unrelated"))
				}
			case "missing parent":
				rename(dir, dir+".saved")
			case "replaced parent":
				replaceParent()
			case "replace during rename", "replace parent during rename":
				q.rename = func(fd int, n string, to int, out string, flags uint) error {
					if scenario == "replace during rename" {
						rename(dest, dest+".saved")
						writeFixture(t, dest, []byte("unrelated"))
					} else {
						replaceParent()
					}
					return unix.Renameat2(fd, n, to, out, flags)
				}
			case "occupied never moved":
				writeFixture(t, dst+"/two", []byte("unrelated"))
			case "changed never moved":
				writeFixture(t, dir+"/two", []byte("edited"))
			}
			p := q.Imports(false).Pending[0]
			e := q.RecoverImport(p.Folder, p.Token, true)
			if scenario == "occupied never moved" || scenario == "changed never moved" {
				if e != nil {
					t.Fatal(e)
				}
				checkCount(t, q.catalog, "SELECT count(*) FROM adoption", 0)
				content(t, source, data)
				if scenario == "occupied never moved" {
					content(t, dst+"/two", "unrelated")
					content(t, dir+"/two", data)
				} else {
					content(t, dir+"/two", "edited")
				}
				return
			}
			if !errors.Is(e, ErrRollbackLocation) {
				t.Fatalf("lost location: %v", e)
			}
			checkCount(t, q.catalog, "SELECT count(*) FROM adoption", 1)
			q.Close()
			q = queue(t, q.lib, q.catalog, full)
			pending := q.Imports(false).Pending
			if len(pending) != 1 || !pending[0].RollingBack {
				t.Fatal(pending)
			}
			switch scenario {
			case "foreign destination":
				content(t, dest, "unrelated")
				rename(dest, dest+".other")
			case "foreign source", "replace during rename":
				content(t, source, "unrelated")
				rename(source, source+".other")
			case "replaced parent", "replace parent during rename":
				rename(dir+"/two", dir+".saved/two")
				rename(dir, dir+".other")
				rename(dir+".saved", dir)
			case "missing parent":
				rename(dir+".saved", dir)
			}
			if _, err := os.Stat(dest + ".saved"); err == nil {
				rename(dest+".saved", dest)
			}
			if e = q.RecoverImport(p.Folder, pending[0].Token, true); e != nil {
				t.Fatal(e)
			}
			content(t, source, data)
			checkCount(t, q.catalog, "SELECT count(*) FROM adoption", 0)
		})
	}
}
