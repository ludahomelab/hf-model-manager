package download_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ludahomelab/hf-model-manager/internal/download"
	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"github.com/ludahomelab/hf-model-manager/internal/web"
)

const pinned = "71034c5d8bde858ff824298bdedc65515b97d2b9"
const fixtureRepo = "studio/Orchid-7B-GGUF"
const weight = "Orchid-7B-Q4_K_M.gguf"
const cardText = "# Orchid\n<img src='https://remote.invalid/track'><script>alert(1)</script>"

// Route only the expected public host to a loopback TLS server. Clone the
// transport so production redirect checks, HTTPS paths and range logic run.
func mockHub(t *testing.T, h http.HandlerFunc) {
	t.Helper()
	server := httptest.NewTLSServer(h)
	t.Cleanup(server.Close)
	transport := server.Client().Transport.(*http.Transport).Clone()
	transport.TLSClientConfig.ServerName = "example.com"
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr != "huggingface.co:443" {
			return nil, fmt.Errorf("unexpected destination %s", addr)
		}
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	previous := http.DefaultTransport
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = previous; transport.CloseIdleConnections() })
}

type browser struct {
	t      *testing.T
	server *httptest.Server
	token  string
}

func openUI(t *testing.T, r *download.Runtime) *browser {
	t.Helper()
	handler, err := web.New(r, "")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(handler)
	srv.Client().Timeout = 10 * time.Second
	t.Cleanup(srv.Close)
	b := &browser{t: t, server: srv}
	resp := b.request("/", nil)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	match := regexp.MustCompile(`name="csrf" content="([^"]+)"`).FindSubmatch(body)
	if len(match) != 2 || !bytes.Contains(body, []byte("Unprotected UI")) || !strings.Contains(resp.Header.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Fatal("missing UI security controls", string(body))
	}
	b.token = string(match[1])
	return b
}
func (b *browser) request(path string, body any) *http.Response {
	b.t.Helper()
	method := http.MethodGet
	var buf bytes.Buffer
	if body != nil {
		method = http.MethodPost
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			b.t.Fatal(err)
		}
	}
	req, err := http.NewRequest(method, b.server.URL+path, &buf)
	if err != nil {
		b.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Origin", b.server.URL)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-HFMM-CSRF", b.token)
	}
	res, err := b.server.Client().Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	return res
}
func (b *browser) call(path string, in, out any, want int) {
	b.t.Helper()
	resp := b.request("/ui/"+path, in)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != want {
		b.t.Fatalf("%s: got %d want %d, %.500s %v", path, resp.StatusCode, want, raw, err)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			b.t.Fatal(path, err)
		}
	}
}
func (b *browser) initialize() {
	b.t.Helper()
	var s download.Setup
	b.call("state", nil, &s, 200)
	if s.Action != "initialize" || s.Mount.Capacity == 0 || s.Confirmation == "" {
		b.t.Fatal(s)
	}
	b.call("confirm", map[string]string{"Action": s.Action, "Confirmation": s.Confirmation}, nil, 200)
}

type fixture struct {
	resolutions, transfers atomic.Int32
	block                  atomic.Bool
}

func treeFile(name string, payload []byte) any {
	return map[string]any{"type": "file", "path": name, "size": len(payload), "lfs": map[string]any{"oid": fmt.Sprintf("%x", sha256.Sum256(payload)), "size": len(payload)}}
}
func (f *fixture) serve(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	const base = "/api/models/" + fixtureRepo
	payload := bytes.Repeat([]byte("test"), 128<<10)
	switch r.URL.Path {
	case "/api/models":
		if q.Get("search") == "blocked" {
			w.WriteHeader(429)
			return
		}
		if q.Get("filter") != "gguf" || q.Get("search") != "Orchid" {
			http.Error(w, "bad filters", 400)
			return
		}
		if q.Get("cursor") == "" {
			w.Header().Set("Link", `<https://huggingface.co/api/models?cursor=next>; rel="next"`)
		}
		fmt.Fprintf(w, `[{"id":%q,"tags":["gguf"]}]`, fixtureRepo)
	case "/api/models/private/repo/refs":
		w.WriteHeader(403)
	case base + "/refs":
		fmt.Fprint(w, `{"branches":[{"name":"main"},{"name":"dev"}]}`)
	case base + "/revision/large":
		fmt.Fprintf(w, `{"sha":%q}`, strings.Repeat("a", 40))
	case base + "/tree/" + strings.Repeat("a", 40):
		fmt.Fprintf(w, `[{"type":"file","path":"huge.gguf","size":%d,"lfs":{"oid":%q,"size":%d}}]`, 1<<60, strings.Repeat("1", 64), 1<<60)
	case base + "/revision/main":
		f.resolutions.Add(1)
		fmt.Fprintf(w, `{"sha":%q}`, pinned)
	case base + "/tree/" + pinned:
		json.NewEncoder(w).Encode([]any{treeFile(weight, payload), treeFile("Orchid-Q8_0-00001-of-00002.gguf", payload), treeFile("README.md", []byte(cardText))})
	case "/" + fixtureRepo + "/resolve/" + pinned + "/README.md":
		fmt.Fprint(w, cardText)
	case "/" + fixtureRepo + "/resolve/" + pinned + "/" + weight:
		f.transfers.Add(1)
		if f.block.Load() {
			w.Header().Set("Content-Length", fmt.Sprint(len(payload)))
			w.Write(payload[:256<<10])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		w.Write(payload)
	default:
		http.NotFound(w, r)
	}
}

type modelResponse struct {
	ID        string
	Analysis  hub.Analysis
	Refs      hub.Refs
	Installed *download.Manifest
}

func TestWebSearchThroughDownload(t *testing.T) {
	f := new(fixture)
	mockHub(t, f.serve)
	models := t.TempDir()
	b := openUI(t, download.FixtureRuntime(t, t.TempDir(), models))
	b.initialize()
	var results hub.Results
	b.call("search?q=Orchid&format=gguf", nil, &results, 200)
	if len(results.Models) != 1 || results.Next != "next" {
		t.Fatal(results)
	}
	b.call("search?q=Orchid&format=gguf&cursor="+results.Next, nil, &results, 200)
	if results.Next != "" {
		t.Fatal(results)
	}
	b.call("search?q=blocked", nil, nil, 429)
	b.call("model?repo=private/repo", nil, nil, 403)
	var model modelResponse
	b.call("model?repo="+results.Models[0].ID, nil, &model, 200)
	if len(model.Refs.Branches) != 2 || len(model.Analysis.Choices) != 2 || model.Analysis.Choices[1].UnavailableReason == "" {
		t.Fatal(model)
	}
	var card string
	b.call("card?id="+model.ID, nil, &card, 200)
	if card != cardText {
		t.Fatal(card)
	}
	b.call("plan", map[string]any{"ID": model.ID, "Choices": []string{model.Analysis.Choices[1].ID}}, nil, 400)
	var plan struct {
		ID   string
		Fits bool
		download.Space
	}
	b.call("plan", map[string]any{"ID": model.ID, "Choices": []string{weight}}, &plan, 200)
	if !plan.Fits || plan.Remaining != 512<<10 || len(plan.Items) != 1 || plan.Items[0].Destination != fixtureRepo+"/"+weight || plan.Margin == 0 {
		t.Fatal(plan)
	}
	names, err := os.ReadDir(models)
	if err != nil || len(names) != 2 || names[1].Name() != "_import" || names[0].Name() != ".hfmm-root" || f.transfers.Load() != 0 {
		t.Fatal("dry run wrote files or used payloads", names, err)
	}
	var job struct{ ID string }
	b.call("download", map[string]string{"ID": plan.ID}, &job, 200)
	b.call("download", map[string]string{"ID": plan.ID}, nil, 409)
	// A subscriber arriving after completion must also get a final snapshot
	// followed by EOF. No reconnect loop or heartbeat when idle.
	resp := b.request("/ui/events", nil)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil || resp.Header.Get("Content-Type") != "text/event-stream" || !bytes.Contains(raw, []byte(`"Active":false`)) || !bytes.Contains(raw, []byte(`"State":"complete"`)) {
		t.Fatal(string(raw), err)
	}
	var library struct{ Models []download.Manifest }
	b.call("library", nil, &library, 200)
	if len(library.Models) != 1 || library.Models[0].Revision.SHA != pinned || f.transfers.Load() != 1 {
		t.Fatal(library)
	}
	if _, err := os.Stat(filepath.Join(models, fixtureRepo, weight)); err != nil {
		t.Fatal(err)
	}
	var addition modelResponse
	b.call("model?folder="+fixtureRepo+"&ref=dev", nil, &addition, 200)
	if addition.Installed == nil || addition.Analysis.Revision.SHA != pinned || f.resolutions.Load() != 1 {
		t.Fatal("add resolved the branch again")
	}
	b.call("plan", map[string]any{"ID": addition.ID, "Files": []string{"README.md"}}, &plan, 200)
	if len(plan.Items) != 2 || !plan.Items[0].Reused || plan.Remaining != uint64(len(cardText)) {
		t.Fatal(plan)
	}
	// A retained file disappears after review. Do not silently change the transfer.
	if err := os.Remove(filepath.Join(models, fixtureRepo, weight)); err != nil {
		t.Fatal(err)
	}
	b.call("download", map[string]string{"ID": plan.ID}, nil, 409)
}

func TestWebLiveControl(t *testing.T) {
	t.Run("UI", func(t *testing.T) { liveControl(t, false) })
	t.Run("REST", func(t *testing.T) { liveControl(t, true) })
}

func liveControl(t *testing.T, rest bool) {
	f := new(fixture)
	f.block.Store(true)
	mockHub(t, f.serve)
	b := openUI(t, download.FixtureRuntime(t, t.TempDir(), t.TempDir()))
	b.initialize()
	var m modelResponse
	b.call("model?repo="+fixtureRepo, nil, &m, 200)
	var plan, job struct{ ID string }
	b.call("plan", map[string]any{"ID": m.ID, "Choices": []string{weight}}, &plan, 200)
	b.call("download", plan, &job, 200)
	stream := b.request("/ui/events", nil)
	defer stream.Body.Close()
	scan := bufio.NewScanner(stream.Body)
	for scan.Scan() {
		if strings.Contains(scan.Text(), `"Received":262144`) {
			break
		}
	}
	if scan.Err() != nil || !strings.Contains(scan.Text(), `"Active":true`) {
		t.Fatal(scan.Err(), scan.Text())
	}
	var key string
	if rest {
		key = b.createKey("control downloads", "manage", false)
	}
	for _, action := range []string{"pause", "resume", "cancel"} {
		var res struct{ Jobs []download.Progress }
		body := map[string]string{"ID": job.ID, "Action": action}
		if rest {
			b.rest(key, "jobs/control", body, 200, &res)
		} else {
			b.call("control", body, &res, 200)
		}
		if len(res.Jobs) != 1 {
			t.Fatal(res)
		}
		j := res.Jobs[0]
		if action == "pause" && j.State != download.Paused || action == "cancel" && j.State != download.Canceled {
			t.Fatal(action, j)
		}
	}
}

func TestWebSetupConfirmation(t *testing.T) {
	models := t.TempDir()
	rt := download.FixtureRuntime(t, t.TempDir(), models)
	b := openUI(t, rt)
	var s download.Setup
	b.call("state", nil, &s, 200)
	b.call("confirm", map[string]string{"Action": "initialize", "Confirmation": "wrong"}, nil, 409)
	token := b.token
	b.token = ""
	b.call("confirm", map[string]string{"Action": "initialize", "Confirmation": s.Confirmation}, nil, 403)
	b.token = token
	if names, err := os.ReadDir(models); err != nil || len(names) != 0 {
		t.Fatal(names, err)
	}
	b.initialize()
	if err := rt.Close(); err != nil {
		t.Fatal(err)
	}
	broken := filepath.Join(models, "org", "damaged")
	if err := os.MkdirAll(broken, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(broken, ".hfmm.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	b = openUI(t, download.FixtureRuntime(t, t.TempDir(), models))
	b.call("state", nil, &s, 200)
	if s.Action != "adopt" || s.LibraryID == "" {
		t.Fatal(s)
	}
	body := map[string]string{"Action": s.Action, "Confirmation": s.Confirmation}
	if err := os.WriteFile(filepath.Join(models, ".hfmm-root"), []byte(strings.Repeat("a", 32)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	b.call("confirm", body, nil, 503)
	b.call("state", nil, &s, 200)
	body["Confirmation"] = s.Confirmation
	var report download.RebuildReport
	b.call("confirm", body, &report, 200)
	if len(report.Skipped) != 1 || report.Skipped[0].Folder != "org/damaged" {
		t.Fatal(report)
	}
}

func TestWebTooLargeToFit(t *testing.T) {
	mockHub(t, new(fixture).serve)
	b := openUI(t, download.FixtureRuntime(t, t.TempDir(), t.TempDir()))
	b.initialize()
	var m modelResponse
	b.call("model?repo="+fixtureRepo+"&ref=large", nil, &m, 200)
	var plan struct {
		ID   string
		Fits bool
		download.Space
	}
	b.call("plan", map[string]any{"ID": m.ID, "Files": []string{"huge.gguf"}}, &plan, 200)
	if plan.Fits || plan.ID != "" || plan.Remaining != 1<<60 || plan.Available == 0 || len(plan.Items) != 1 {
		t.Fatal(plan)
	}
	b.call("download", map[string]string{"ID": plan.ID}, nil, 409)
}

func TestWebStagedUpdateNeedsFreshConfirmation(t *testing.T) {
	const next = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	f := new(fixture)
	var advance atomic.Bool
	mockHub(t, func(w http.ResponseWriter, r *http.Request) {
		if advance.Load() {
			switch r.URL.Path {
			case "/api/models/" + fixtureRepo + "/revision/main":
				fmt.Fprintf(w, `{"sha":%q}`, next)
				return
			case "/api/models/" + fixtureRepo + "/tree/" + next:
				json.NewEncoder(w).Encode([]any{treeFile(weight, []byte("new")), treeFile("extra.gguf", []byte("excluded"))})
				return
			case "/" + fixtureRepo + "/resolve/" + next + "/" + weight:
				fmt.Fprint(w, "new")
				return
			}
		}
		f.serve(w, r)
	})
	root := t.TempDir()
	b := openUI(t, download.FixtureRuntime(t, t.TempDir(), root))
	b.initialize()
	var model modelResponse
	b.call("model?repo="+fixtureRepo, nil, &model, 200)
	var plan struct{ ID string }
	b.call("plan", map[string]any{"ID": model.ID, "Choices": []string{weight}}, &plan, 200)
	b.call("download", map[string]string{"ID": plan.ID}, nil, 200)
	waitIdle := func() {
		t.Helper()
		res := b.request("/ui/events", nil)
		defer res.Body.Close()
		if _, err := io.Copy(io.Discard, res.Body); err != nil {
			t.Fatal(err)
		}
	}
	waitIdle()
	advance.Store(true)
	cfg := download.Schedule{Days: 2, ReminderDays: 3, At: "10:20"}
	b.call("schedule", cfg, nil, 200)

	// Even a manual check followed by fetching the results must work while
	// the share is unavailable. A marker probe would latch the session off.
	if err := os.Rename(root, root+".away"); err != nil {
		t.Fatal(err)
	}
	b.call("check", struct{}{}, nil, 200)
	var data struct {
		Models    []download.UpdateRow
		Status    download.CheckStatus
		Dashboard download.Dashboard
	}
	b.call("updates", nil, &data, 200)
	if data.Status.Schedule != cfg || len(data.Models) != 1 || data.Models[0].Candidate == nil || data.Models[0].Candidate.Bytes != 3 {
		t.Fatal(data)
	}
	if err := os.Rename(root+".away", root); err != nil {
		t.Fatal(err)
	}
	var id string
	b.call("update", map[string]string{"Action": "stage", "Folder": fixtureRepo, "Candidate": data.Models[0].Candidate.ID}, &id, 200)
	waitIdle()
	b.call("updates", nil, &data, 200)
	row := data.Models[0]
	if row.State != download.Staged || data.Dashboard.StagedBytes != 3 || !data.Dashboard.ReminderAt.Equal(row.StagedAt.AddDate(0, 0, 3)) {
		t.Fatal(data)
	}
	preview := map[string]any{"Action": "swap", "IDs": []string{id}}
	var approval, stale struct {
		Token  string
		Models []download.UpdateRow
	}
	b.call("update", preview, &stale, 200)
	b.call("update", preview, &approval, 200)
	if approval.Token == "" || len(approval.Models) != 1 || approval.Models[0].Candidate.SHA != next {
		t.Fatal(approval)
	}
	b.call("swap", map[string]any{"Token": approval.Token, "ClientsClosed": false}, nil, 400)
	dest := filepath.Join(root, fixtureRepo, weight)
	if info, err := os.Stat(dest); err != nil || info.Size() != 512<<10 {
		t.Fatal(info, err)
	}
	confirm := map[string]any{"Token": approval.Token, "ClientsClosed": true}
	var done []download.SwapResult
	b.call("swap", confirm, &done, 200)
	if len(done) != 1 || done[0].Problem != "" {
		t.Fatal(done)
	}
	b.call("swap", confirm, nil, 409)
	confirm["Token"] = stale.Token
	b.call("swap", confirm, nil, 409)
	if raw, err := os.ReadFile(dest); err != nil || string(raw) != "new" {
		t.Fatal(err, string(raw))
	}
}
