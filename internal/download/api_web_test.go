package download_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ludahomelab/hf-model-manager/internal/download"
)

func (b *browser) createKey(name, scope string, swaps bool) string {
	b.t.Helper()
	var k struct{ Key string }
	b.call("keys", map[string]any{"Action": "create", "Scope": scope, "Name": name, "Swaps": swaps}, &k, 200)
	if k.Key == "" {
		b.t.Fatal("empty key")
	}
	return k.Key
}

func (b *browser) rest(key, path string, body any, status int, dst any, headers ...string) {
	b.t.Helper()
	method := "GET"
	if body != nil {
		method = "POST"
	}
	raw, _ := json.Marshal(body)
	req, err := http.NewRequest(method, b.server.URL+"/api/v1/"+path, bytes.NewReader(raw))
	if err != nil {
		b.t.Fatal(err)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	req.Header.Set("Content-Type", "application/json")
	for i := 0; i < len(headers); i += 2 {
		if headers[i] == "Host" {
			req.Host = headers[i+1]
		} else {
			req.Header.Set(headers[i], headers[i+1])
		}
	}
	res, err := b.server.Client().Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err = io.ReadAll(res.Body)
	if err != nil || res.StatusCode != status || res.Header.Get("Content-Type") != "application/json" || res.Header.Get("Access-Control-Allow-Origin") != "" || !json.Valid(raw) || key != "" && bytes.Contains(raw, []byte(key)) {
		b.t.Fatalf("%s returned %d, expected %d or invalid API response", path, res.StatusCode, status)
	}
	if status >= 400 {
		var e struct {
			Error struct{ Code, Message string }
		}
		if json.Unmarshal(raw, &e) != nil || e.Error.Code == "" || e.Error.Message == "" {
			b.t.Fatal("missing API error")
		}
	}
	if dst != nil && json.Unmarshal(raw, dst) != nil {
		b.t.Fatal("unexpected response", path)
	}
}

func TestKeyScopesAndRevocation(t *testing.T) {
	data, root := t.TempDir(), t.TempDir()
	rt := download.FixtureRuntime(t, data, root)
	b := openUI(t, rt)
	b.initialize()
	read := b.createKey("reports", "read", false)
	manage := b.createKey("Library agent", "manage", false)
	b.call("keys", map[string]any{"Action": "create", "Name": "bad", "Scope": "read", "Swaps": true}, nil, 400)
	b.rest("", "models", nil, 401, nil)
	b.rest("unknown", "models", nil, 401, nil)
	b.rest(read, "models", nil, 403, nil, "Host", "bad.example")
	b.rest(read, "models", nil, 403, nil, "Origin", "https://other.example")
	b.rest(read, "models", nil, 403, nil, "Cookie", "hfmm_session=anything")
	for _, path := range []string{"models", "jobs", "updates", "verify"} {
		b.rest(read, path, nil, 200, nil)
	}
	for _, path := range []string{"plans", "downloads", "jobs/control", "updates/check", "verify/start", "updates/stage", "updates/swap"} {
		b.rest(read, path, struct{}{}, 403, nil)
	}
	b.rest(read, "search", nil, 403, nil)
	b.rest(read, "analyze", nil, 403, nil)
	b.rest(manage, "updates/swap", map[string]any{"ID": "ready", "ClientsClosed": true}, 403, nil)
	b.rest(manage, "updates/check", struct{}{}, 415, nil, "Content-Type", "text/plain")
	b.rest(manage, "analyze", nil, 400, nil)
	b.rest(manage, "verify/start", json.RawMessage("null"), 400, nil)
	b.rest(manage, "updates/check", map[string]bool{"extra": true}, 400, nil)
	b.rest(manage, "verify/start", struct{}{}, 200, nil)
	b.rest(manage, "models", struct{}{}, 405, nil)
	for _, path := range []string{"restore", "confirm", "updates/discard", "settings", "keys", "token", "update", "swap", "repair"} {
		b.rest(manage, path, struct{}{}, 404, nil)
	}
	// Credentials are shown only on creation. Revocation and usage survive restart.
	rt.Close()
	rt = download.FixtureRuntime(t, data, root)
	b = openUI(t, rt)
	res := b.request("/ui/settings", nil)
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	var prefs struct{ Keys []download.APIKey }
	if strings.Contains(string(raw), read) || strings.Contains(string(raw), manage) || json.Unmarshal(raw, &prefs) != nil || len(prefs.Keys) != 2 || prefs.Keys[0].LastUsed == nil || prefs.Keys[0].Name != "reports" {
		t.Fatal("invalid key metadata")
	}
	b.call("keys", map[string]string{"Action": "revoke", "ID": prefs.Keys[0].ID}, nil, 200)
	b.rest(read, "jobs", nil, 401, nil)
	b.rest(manage, "jobs", nil, 200, nil)
	rt.Close()
	raw, _ = os.ReadFile(filepath.Join(data, "catalog.sqlite"))
	if bytes.Contains(raw, []byte(read)) || bytes.Contains(raw, []byte(manage)) {
		t.Fatal("raw key persisted")
	}
}

func TestAgentWorkflow(t *testing.T) {
	const updated = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	f := new(fixture)
	var advance atomic.Bool
	mockHub(t, func(w http.ResponseWriter, r *http.Request) {
		if advance.Load() {
			switch r.URL.Path {
			case "/api/models/" + fixtureRepo + "/revision/main":
				fmt.Fprintf(w, `{"sha":%q}`, updated)
				return
			case "/api/models/" + fixtureRepo + "/tree/" + updated:
				json.NewEncoder(w).Encode([]any{treeFile(weight, []byte("new"))})
				return
			case "/" + fixtureRepo + "/resolve/" + updated + "/" + weight:
				fmt.Fprint(w, "new")
				return
			}
		}
		f.serve(w, r)
	})
	root := t.TempDir()
	b := openUI(t, download.FixtureRuntime(t, t.TempDir(), root))
	b.initialize()
	manage := b.createKey("Library agent", "manage", false)
	swap := b.createKey("maintenance", "manage", true)
	read := b.createKey("status", "read", false)
	idle := func() {
		res := b.request("/ui/events", nil)
		defer res.Body.Close()
		if _, err := io.Copy(io.Discard, res.Body); err != nil {
			t.Fatal(err)
		}
	}
	b.rest(manage, "search?q=Orchid&format=gguf", nil, 200, nil)
	var model modelResponse
	b.rest(manage, "analyze?repo="+fixtureRepo, nil, 200, &model)
	var plan, job struct{ ID string }
	b.rest(manage, "plans", map[string]any{"ID": model.ID, "Choices": []string{weight}}, 200, &plan)
	b.rest(read, "downloads", plan, 403, nil)
	b.rest(manage, "downloads", plan, 200, &job)
	b.rest(manage, "downloads", plan, 409, nil)
	idle()
	advance.Store(true)
	b.rest(manage, "updates/check", struct{}{}, 200, nil)
	var updates struct{ Models []download.UpdateRow }
	b.rest(read, "updates", nil, 200, &updates)
	if len(updates.Models) != 1 || updates.Models[0].Candidate == nil {
		t.Fatal("missing candidate")
	}
	b.rest(manage, "updates/stage", map[string]string{"Folder": fixtureRepo, "Candidate": updates.Models[0].Candidate.ID}, 200, &job)
	idle()
	b.rest(read, "updates", nil, 200, &updates)
	if updates.Models[0].State != download.Staged {
		t.Fatal("not staged")
	}
	b.rest(manage, "jobs/control", map[string]string{"ID": job.ID, "Action": "cancel"}, 409, nil)
	confirm := map[string]any{"ID": job.ID, "ClientsClosed": true}
	b.rest(manage, "updates/swap", confirm, 403, nil)
	b.rest(swap, "updates/swap", job, 400, nil)
	b.rest(swap, "updates/discard", job, 404, nil)
	b.rest(swap, "updates/swap", confirm, 200, nil)
	b.rest(swap, "updates/swap", confirm, 409, nil)
	if raw, err := os.ReadFile(filepath.Join(root, fixtureRepo, weight)); err != nil || string(raw) != "new" {
		t.Fatal("confirmed swap failed")
	}

	folder := map[string]string{"Folder": fixtureRepo}
	var preview struct {
		Token string
		download.DeletePlan
	}
	for _, k := range []string{read, manage, swap} {
		b.rest(k, "models/delete/preview", folder, 403, nil)
	}
	var del struct{ Key string }
	b.call("keys", map[string]any{"Name": "delete", "Action": "create", "Scope": "manage", "Deletes": true}, &del, 200)
	b.rest(del.Key, "updates/swap", confirm, 403, nil)
	b.rest(del.Key, "models/delete/preview", folder, 200, &preview)
	if preview.Token == "" || preview.Bytes <= 3 || len(preview.Files) != 2 || preview.SHA != updated {
		t.Fatal("incomplete delete review")
	}
	remove := map[string]any{"Token": preview.Token, "ClientsClosed": true}
	b.rest(read, "models/delete", remove, 403, nil)
	b.rest(manage, "models/delete", remove, 403, nil)
	b.rest(swap, "models/delete", remove, 403, nil)
	b.rest(del.Key, "models/delete", map[string]string{"Token": preview.Token}, 400, nil)
	b.call("delete/preview", folder, &preview, 200)
	b.call("delete", map[string]any{"Token": preview.Token, "ClientsClosed": false}, nil, 400)
	b.rest(del.Key, "models/delete", map[string]any{"Token": preview.Token, "ClientsClosed": true}, 409, nil)
	b.rest(del.Key, "models/delete", remove, 200, nil)
	b.rest(del.Key, "models/delete", remove, 409, nil)
	if _, err := os.Stat(filepath.Join(root, fixtureRepo)); !os.IsNotExist(err) {
		t.Fatal("model folder not removed")
	}
}

func TestRESTRecoveryPreview(t *testing.T) {
	mockHub(t, new(fixture).serve)
	root := t.TempDir()
	rt := download.FixtureRuntime(t, t.TempDir(), root)
	b := openUI(t, rt)
	b.initialize()
	var k struct{ Key string }
	b.call("keys", map[string]any{"Name": "recovery", "Action": "create", "Scope": "manage", "Deletes": true}, &k, 200)
	var model modelResponse
	b.call("model?repo="+fixtureRepo, nil, &model, 200)
	var plan struct{ ID string }
	b.call("plan", map[string]any{"ID": model.ID, "Choices": []string{weight}}, &plan, 200)
	b.call("download", map[string]string{"ID": plan.ID}, nil, 200)
	res := b.request("/ui/events", nil)
	defer res.Body.Close()
	if _, err := io.Copy(io.Discard, res.Body); err != nil {
		t.Fatal(err)
	}
	download.FixtureStopQuarantine(t, rt)
	folder := map[string]string{"Folder": fixtureRepo}
	var p struct {
		Token string
		download.DeletePlan
	}
	b.rest(k.Key, "models/delete/preview", folder, 200, &p)
	b.rest(k.Key, "models/delete", map[string]any{"Token": p.Token, "ClientsClosed": true}, 409, nil)
	original := filepath.Join(root, p.Files[0].Path)
	hits, err := filepath.Glob(filepath.Join(filepath.Dir(original), ".hfmm-*.remove"))
	if err != nil || len(hits) != 1 {
		t.Fatal(hits, err)
	}
	hidden := hits[0]
	if err = os.WriteFile(hidden, []byte("client edit"), 0600); err != nil {
		t.Fatal(err)
	}
	before := download.FixtureDeletionSnapshot(t, rt)
	check := func() {
		t.Helper()
		if before != download.FixtureDeletionSnapshot(t, rt) {
			t.Fatal("journal changed")
		}
		if _, err := os.Stat(original); !os.IsNotExist(err) {
			t.Fatal("original changed", err)
		}
		if raw, err := os.ReadFile(hidden); err != nil || string(raw) != "client edit" {
			t.Fatal("hidden changed", err)
		}
	}
	for _, mode := range []string{"no shutdown", "wrong action", "confirmed"} {
		p.DeletePlan = download.DeletePlan{}
		b.rest(k.Key, "models/delete/preview", folder, 200, &p)
		check()
		if p.Recovery == nil || filepath.Join(root, p.Recovery.Hidden) != hidden || filepath.Join(root, p.Recovery.Original) != original || len(p.Files) > 0 {
			t.Fatal("missing restore-only plan")
		}
		request := map[string]any{"Token": p.Token, "ClientsClosed": mode != "no shutdown", "RestoreOnly": mode != "wrong action"}
		if mode != "confirmed" {
			b.rest(k.Key, "models/delete", request, 400, nil)
			check()
			continue
		}
		var result struct{ Restored string }
		b.rest(k.Key, "models/delete", request, 200, &result)
		b.rest(k.Key, "models/delete", request, 409, nil)
		if result.Restored != p.Recovery.Original || before != download.FixtureDeletionSnapshot(t, rt) {
			t.Fatal("unexpected recovery result")
		}
		if raw, err := os.ReadFile(original); err != nil || string(raw) != "client edit" {
			t.Fatal("restore failed", err)
		}
		if _, err := os.Stat(hidden); !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
}

func TestImportPermissions(t *testing.T) {
	root := t.TempDir()
	b := openUI(t, download.FixtureRuntime(t, t.TempDir(), root))
	b.initialize()
	reader := b.createKey("read", "read", false)
	manager := b.createKey("manage", "manage", true)
	var key struct{ Key string }
	b.call("keys", map[string]any{"Action": "create", "Name": "imports", "Scope": "manage", "Imports": true}, &key, 200)
	if e := os.WriteFile(filepath.Join(root, "_import", "fixture.gguf"), []byte("fixture"), 0644); e != nil {
		t.Fatal(e)
	}
	b.rest(reader, "imports/scan", struct{}{}, 403, nil)
	b.rest(manager, "imports/scan", struct{}{}, 200, nil)
	var result download.ImportResult
	b.rest(manager, "imports/identify", map[string]any{"Name": "fixture.gguf", "Repo": "org/model", "Local": true}, 200, &result)
	var list download.ImportList
	b.rest(reader, "imports", nil, 200, &list)
	if list.Results[result.Name].Name != result.Name || list.Results[result.Name].Token != "" || result.Token == "" {
		t.Fatal(list)
	}
	body := map[string]any{"Token": result.Token, "Name": result.Name, "Local": true, "ClientsClosed": true}
	b.rest(manager, "imports/adopt", body, 403, nil)
	body["ClientsClosed"] = false
	b.rest(key.Key, "imports/adopt", body, 400, nil)
	body["ClientsClosed"] = true
	b.rest(manager, "models/local", struct{}{}, 403, nil)
	b.rest(key.Key, "imports/adopt", body, 200, nil)
	b.rest(key.Key, "imports/adopt", body, 409, nil)
	b.rest(key.Key, "models/delete/preview", struct{}{}, 403, nil)
	b.rest(key.Key, "updates/swap", struct{}{}, 403, nil)
}
