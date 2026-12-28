package download_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ludahomelab/hf-model-manager/internal/download"
	"github.com/ludahomelab/hf-model-manager/internal/web"
)

// Use a virtual clock to exercise expiry and lockouts, with the actual
// password hash, appdata, startup path, browser guard and cookie headers.
func TestPasswordLifecycle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		t.Setenv("RESET_PASSWORD", "")
		data, models := t.TempDir(), t.TempDir()
		var handler http.Handler
		var csrf string
		const password = "long test password"
		var cookie *http.Cookie
		call := func(path string, body any, want int) *httptest.ResponseRecorder {
			t.Helper()
			raw, _ := json.Marshal(body)
			method := "POST"
			if body == nil {
				method = "GET"
			}
			r := httptest.NewRequest(method, "https://localhost"+path, bytes.NewReader(raw))
			if cookie != nil {
				r.AddCookie(cookie)
			}
			r.Header.Set("Origin", "https://localhost")
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-HFMM-CSRF", csrf)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != want || strings.Contains(w.Body.String(), password) {
				t.Fatalf("%s HTTP %d, expected %d", path, w.Code, want)
			}
			return w
		}
		boot := func() (*download.Runtime, string) {
			rt := download.FixtureRuntime(t, data, models)
			var err error
			handler, err = web.New(rt, "")
			if err != nil {
				t.Fatal(err)
			}
			html := call("/settings", nil, 200).Body.String()
			csrf = regexp.MustCompile(`name="csrf" content="([^"]+)"`).FindStringSubmatch(html)[1]
			return rt, html
		}
		rt, _ := boot()
		body := map[string]string{"Password": password}
		call("/ui/password", map[string]string{"Password": "short"}, 400)
		w := call("/ui/password", body, 200)
		cookie = w.Result().Cookies()[0]
		if !cookie.HttpOnly || !cookie.Secure || cookie.SameSite != http.SameSiteStrictMode || cookie.MaxAge <= 0 {
			t.Fatal("cookie flags")
		}
		call("/ui/settings", nil, 200)
		if strings.Contains(call("/", nil, 200).Body.String(), "Unprotected UI") {
			t.Fatal("banner survived password setup")
		}
		change := map[string]string{"Password": "updated test password", "Current": "incorrect"}
		call("/ui/password", change, 401)
		change["Current"] = password
		replacement := call("/ui/password", change, 200).Result().Cookies()[0]
		call("/ui/settings", nil, 401)
		cookie = replacement
		body["Password"] = change["Password"]
		call("/ui/logout", struct{}{}, 200)
		for _, path := range []string{"/ui/settings", "/ui/library", "/ui/state", "/ui/events", "/ui/verification", "/ui/notifications"} {
			call(path, nil, 401)
		}
		call("/ui/confirm", struct{}{}, 401)
		for range 5 {
			call("/ui/login", map[string]string{"Password": "wrong"}, 401)
		}
		call("/ui/login", body, 429)
		time.Sleep(5 * time.Minute)
		cookie = call("/ui/login", body, 200).Result().Cookies()[0]
		call("/ui/settings", nil, 200)
		time.Sleep(13 * time.Hour)
		call("/ui/settings", nil, 401)
		rt.Close()
		rt, html := boot()
		if !strings.Contains(html, `data-locked="true"`) {
			t.Fatal("not locked on restart")
		}
		call("/ui/login", body, 200)
		rt.Close()
		t.Setenv("RESET_PASSWORD", "1")
		rt, html = boot()
		if !strings.Contains(html, "Remove RESET_PASSWORD=1") || !strings.Contains(html, "Set a new password") {
			t.Fatal("no recovery instructions")
		}
		call("/ui/settings", nil, 200)
		call("/ui/password", body, 200)
		rt.Close()
		rt, html = boot()
		if !strings.Contains(html, "Remove RESET_PASSWORD=1") {
			t.Fatal("reset variable reminder missing")
		}
		call("/ui/settings", nil, 401)
		call("/ui/login", body, 200)
		rt.Close()
		t.Setenv("RESET_PASSWORD", "0")
		rt, _ = boot()
		call("/ui/settings", nil, 401)
		rt.Close()
		t.Setenv("RESET_PASSWORD", "1")
		rt, _ = boot()
		call("/ui/settings", nil, 200)
		rt.Close()
	})
}

func TestGatedHubAccessAndTokenPrivacy(t *testing.T) {
	const secret = "hf_fake_private_token_12345"
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	f := new(fixture)
	var reject atomic.Bool
	mockHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secret || reject.Load() {
			w.Header().Set("X-Error-Code", "GatedRepo")
			w.WriteHeader(401)
			fmt.Fprint(w, "do not echo ", secret)
			return
		}
		if r.URL.Path == "/api/models" && r.URL.Query().Get("search") == "echo" {
			fmt.Fprintf(w, `[{"id":"example/%s"}]`, secret)
			return
		}
		if r.URL.Path == "/api/whoami-v2" {
			fmt.Fprintf(w, `{"name":"river","auth":{"accessToken":{"role":"fineGrained","other":%q}}}`, secret)
			return
		}
		f.serve(w, r)
	})
	data, models := t.TempDir(), t.TempDir()
	rt := download.FixtureRuntime(t, data, models)
	b := openUI(t, rt)
	b.initialize()
	call := func(path string, in any, want int, out any) {
		t.Helper()
		res := b.request("/ui/"+path, in)
		defer res.Body.Close()
		raw, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != want || strings.Contains(string(raw)+fmt.Sprint(res.Header), secret) {
			t.Fatalf("%s: status %d or secret disclosure", path, res.StatusCode)
		}
		if out != nil && json.Unmarshal(raw, out) != nil {
			t.Fatal("invalid JSON")
		}
	}
	call("model?repo="+fixtureRepo, nil, 401, nil)
	key := b.createKey("private models", "manage", false)
	checkREST := func(path string, status int) {
		t.Helper()
		var raw json.RawMessage
		b.rest(key, path, nil, status, &raw)
		if bytes.Contains(raw, []byte(secret)) {
			t.Fatal("token in API response")
		}
	}
	checkREST("analyze?repo="+fixtureRepo, 401)
	var account struct{ Name, Role string }
	for _, action := range []string{"test", "save"} {
		call("token", map[string]string{"Action": action, "Token": secret}, 200, &account)
		if account.Name != "river" || account.Role != "fineGrained" {
			t.Fatal("wrong account")
		}
		if action == "test" {
			call("model?repo="+fixtureRepo, nil, 401, nil)
		}
	}
	for path, perm := range map[string]os.FileMode{"secrets": 0700, "secrets/huggingface.json": 0600} {
		if st, err := os.Stat(filepath.Join(data, path)); err != nil || st.Mode().Perm() != perm {
			t.Fatal("secret permissions", err)
		}
	}
	call("settings", map[string]any{"Theme": "dark", "Margin": 32 << 20}, 200, nil)
	rt.Close()
	rt = download.FixtureRuntime(t, data, models)
	b = openUI(t, rt)
	var settings download.Preferences
	call("settings", nil, 200, &settings)
	if !settings.HasToken || settings.Theme != "dark" || settings.Margin != 32<<20 {
		t.Fatal(settings)
	}
	call("token", map[string]string{"Action": "test"}, 200, &account)
	var model modelResponse
	call("model?repo="+fixtureRepo, nil, 200, &model)
	checkREST("analyze?repo="+fixtureRepo, 200)
	checkREST("search?q=echo", 500)
	var plan struct {
		ID     string
		Margin int64
	}
	call("plan", map[string]any{"ID": model.ID, "Choices": []string{weight}}, 200, &plan)
	if plan.Margin != 32<<20 {
		t.Fatal(plan)
	}
	call("download", map[string]string{"ID": plan.ID}, 200, nil)
	res := b.request("/ui/events", nil)
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if strings.Contains(string(raw), secret) || f.transfers.Load() != 1 || !strings.Contains(string(raw), `"complete"`) {
		t.Fatal("gated transfer or event redaction failed")
	}
	call("check", struct{}{}, 200, nil)
	call("updates", nil, 200, nil)
	for _, path := range []string{"jobs", "models", "verify", "updates"} {
		checkREST(path, 200)
	}
	reject.Store(true)
	checkREST("analyze?repo="+fixtureRepo, 401)
	call("token", map[string]string{"Action": "test"}, 400, nil)
	call("token", map[string]string{"Action": "save", "Token": secret}, 400, nil)
	call("model?repo="+fixtureRepo, nil, 401, nil)
	call("token", map[string]string{"Action": "clear"}, 200, nil)
	reject.Store(false)
	call("model?repo="+fixtureRepo, nil, 401, nil)
	rt.Close()
	if strings.Contains(logs.String(), secret) {
		t.Fatal("token logged")
	}
	for _, suffix := range []string{"", "-wal"} {
		raw, _ := os.ReadFile(filepath.Join(data, "catalog.sqlite"+suffix))
		if bytes.Contains(raw, []byte(secret)) {
			t.Fatal("token in catalog")
		}
	}
}
