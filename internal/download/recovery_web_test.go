package download_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ludahomelab/hf-model-manager/internal/download"
	"github.com/ludahomelab/hf-model-manager/internal/hub"
)

func initPool(t *testing.T, root string) (*download.Runtime, string) {
	t.Helper()
	rt := download.FixtureRuntime(t, t.TempDir(), root)
	s, _, _, err := rt.Session()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = rt.Confirm(s.Action, s.Confirmation, false); err != nil {
		t.Fatal(err)
	}
	s, _, _, err = rt.Session()
	if err != nil {
		t.Fatal(err)
	}
	return rt, s.LibraryID
}

func TestWebReplacementRestoreAndVerify(t *testing.T) {
	const missingRepo = "example/unavailable"
	const second = "example/second"
	var f fixture
	mockHub(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/models/") {
			if !strings.HasSuffix(r.URL.Path, "/revision/"+pinned) {
				t.Errorf("unexpected lookup %s", r.URL.Path)
			}
			if strings.Contains(r.URL.Path, missingRepo) {
				http.NotFound(w, r)
				return
			}
			fmt.Fprintf(w, `{"sha":%q}`, pinned)
			return
		}
		f.serve(w, r)
	})
	// Seed the original catalog from real on-disk manifests, then lose every file.
	data, root := t.TempDir(), t.TempDir()
	initial, id := initPool(t, root)
	initial.Close()
	body := bytes.Repeat([]byte("test"), 128<<10)
	for _, repo := range []string{fixtureRepo, missingRepo, second} {
		folder := filepath.Join(root, repo)
		file := hub.File{Path: weight, Size: int64(len(body)), Algorithm: "sha256", Hash: fmt.Sprintf("%x", sha256.Sum256(body))}
		m := download.Manifest{Version: 1, Folder: repo, Library: id, Revision: hub.Revision{Repo: repo, Ref: "main", SHA: pinned}, ChoiceIDs: []string{weight}, Files: []download.Mapping{{File: file, Destination: repo + "/" + weight}}}
		raw, _ := json.Marshal(m)
		if err := os.MkdirAll(folder, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, weight), body, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, ".hfmm.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	rt := download.FixtureRuntime(t, data, root)
	s, _, _, err := rt.Session()
	if err != nil {
		t.Fatal(err)
	}
	report, err := rt.Confirm("adopt", s.Confirmation, true)
	if err != nil || report.Models != 3 {
		t.Fatal(report, err)
	}
	rt.Close()
	empty := t.TempDir()
	b := openUI(t, download.FixtureRuntime(t, data, empty))
	b.call("state", nil, &s, 200)
	if s.Action != "replace" || s.LibraryID != id {
		t.Fatal(s)
	}
	b.call("confirm", map[string]string{"Action": "initialize", "Confirmation": s.Confirmation}, nil, 409)
	if entries, _ := os.ReadDir(empty); len(entries) != 0 {
		t.Fatal(entries)
	}
	var fresh download.Setup
	b.call("state", nil, &fresh, 200)
	b.call("confirm", map[string]string{"Action": "replace", "Confirmation": fresh.Confirmation}, nil, 200)
	b.call("state", nil, &fresh, 200)
	if fresh.LibraryID == id {
		t.Fatal("old claims on replacement")
	}
	var p struct {
		Token string
		download.RestorePreview
	}
	b.call("restore", nil, &p, 200)
	if len(p.Entries) != 3 || p.Entries[1].Problem == "" || p.Entries[2].Bytes != uint64(len(body)) {
		t.Fatal(p)
	}
	pick := map[string]any{"Token": p.Token, "Folders": []string{fixtureRepo}}
	b.call("restore", pick, nil, 200)
	b.call("restore", pick, nil, 409)
	res := b.request("/ui/events", nil)
	io.Copy(io.Discard, res.Body)
	res.Body.Close()
	var lib struct{ Models []download.Manifest }
	b.call("library", nil, &lib, 200)
	if len(lib.Models) != 1 || lib.Models[0].Revision.SHA != pinned || f.transfers.Load() != 1 {
		t.Fatal(lib)
	}
	b.call("verify", map[string]string{"Action": "start"}, nil, 200)
	res = b.request("/ui/verification", nil)
	io.Copy(io.Discard, res.Body)
	res.Body.Close()
	var health struct {
		Results []download.Report
		Pending int
	}
	b.call("recovery", nil, &health, 200)
	if len(health.Results) != 1 || health.Pending != 2 || len(health.Results[0].Bad) != 0 {
		t.Fatal(health)
	}
}

func TestNotificationSettingsWriteOnly(t *testing.T) {
	b := openUI(t, download.FixtureRuntime(t, t.TempDir(), t.TempDir()))
	cfg := map[string]any{"Action": "save", "Settings": download.Destinations{Ntfy: true, Server: "https://ntfy.example", Topic: "sensitive", Token: "private-key", Webhook: true, URL: "https://webhook.example/event/secret"}}
	for _, in := range []any{cfg, nil} {
		resp := b.request("/ui/notifications", in)
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || strings.Contains(string(raw), "private-key") || strings.Contains(string(raw), "secret") || strings.Contains(string(raw), "sensitive") || !strings.Contains(string(raw), `"HasToken":true`) {
			t.Fatal("notification settings response was not redacted")
		}
	}
}

func TestReplacementRechecksEmptyMount(t *testing.T) {
	data, root := t.TempDir(), t.TempDir()
	rt := download.FixtureRuntime(t, data, root)
	s, _, _, err := rt.Session()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = rt.Confirm("initialize", s.Confirmation, false); err != nil {
		t.Fatal(err)
	}
	rt.Close()
	empty := t.TempDir()
	rt = download.FixtureRuntime(t, data, empty)
	s, _, _, err = rt.Session()
	if err != nil || s.Action != "replace" {
		t.Fatal(s, err)
	}
	if err = os.WriteFile(filepath.Join(empty, "existing.txt"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = rt.Confirm("replace", s.Confirmation, false); err == nil {
		t.Fatal("paired a populated mount")
	}
	if _, _, _, err = rt.Session(); err == nil {
		t.Fatal("offered replacement on a populated mount")
	}
	if entries, err := os.ReadDir(empty); err != nil || len(entries) != 1 || entries[0].Name() != "existing.txt" {
		t.Fatal(entries, err)
	}
}

func TestImportRecoveryAndLostLocal(t *testing.T) {
	root, data := t.TempDir(), t.TempDir()
	rt := download.FixtureRuntime(t, data, root)
	b := openUI(t, rt)
	b.initialize()
	download.FixtureInterruptedImport(t, rt, root)
	var list download.ImportList
	b.call("imports", nil, &list, 200)
	if len(list.Pending) != 1 {
		t.Fatal(list)
	}
	p := list.Pending[0]
	reader := b.createKey("import reports", "read", false)
	var public download.ImportList
	b.rest(reader, "imports", nil, 200, &public)
	if len(public.Pending) != 1 || public.Pending[0].Token != "" || p.Token == "" {
		t.Fatal("recovery token exposure or missing browser approval")
	}
	body := map[string]any{"Action": "resume", "Folder": p.Folder, "Token": p.Token, "ClientsClosed": false}
	b.call("imports/recover", body, nil, 400)
	body["ClientsClosed"] = true
	b.call("imports/recover", body, nil, 200)
	b.call("imports/recover", body, nil, 409)
	rt.Close()
	b = openUI(t, download.FixtureRuntime(t, data, t.TempDir()))
	var s download.Setup
	b.call("state", nil, &s, 200)
	b.call("confirm", map[string]string{"Action": "replace", "Confirmation": s.Confirmation}, nil, 200)
	var health struct {
		Pending          int
		UnavailableLocal []string
	}
	b.call("recovery", nil, &health, 200)
	if health.Pending != 0 || len(health.UnavailableLocal) != 1 || health.UnavailableLocal[0] != p.Folder {
		t.Fatal(health)
	}
}
