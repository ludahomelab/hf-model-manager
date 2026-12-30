package web

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/ludahomelab/hf-model-manager/internal/download"
)

func TestBrowserBoundary(t *testing.T) {
	app, err := New(download.NewRuntime(t.TempDir(), t.TempDir(), download.Options{}), "")
	if err != nil {
		t.Fatal(err)
	}
	var csrf string
	for _, path := range []string{"/", "/search", "/model", "/downloads", "/library", "/updates", "/recovery", "/restore", "/notifications", "/settings", "/settings.js", "/delete.js", "/recovery.js", "/theme.js", "/updates.js", "/style.css", "/app.js", "/model.js", "/ui.js", "/logo.svg"} {
		r := httptest.NewRequest("GET", path, nil)
		r.Host = "localhost"
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		policy := w.Header().Get("Content-Security-Policy")
		if w.Code != 200 || w.Body.Len() == 0 || strings.Contains(policy, "unsafe-") || !strings.Contains(policy, "frame-ancestors 'none'") || !strings.Contains(policy, "connect-src 'self'") {
			t.Fatal(path, w.Code, policy)
		}
		if path == "/" {
			csrf = regexp.MustCompile(`name="csrf" content="([^"]+)"`).FindStringSubmatch(w.Body.String())[1]
		}
	}
	for _, tc := range []struct{ origin, kind, token string }{
		{"http://other.example", "application/json", csrf}, {"", "application/json", csrf},
		{"http://localhost", "text/plain", csrf}, {"http://localhost", "application/json", "no"},
	} {
		r := httptest.NewRequest("POST", "/ui/confirm", strings.NewReader("{}"))
		r.Header.Set("Origin", tc.origin)
		r.Header.Set("Content-Type", tc.kind)
		r.Header.Set("X-HFMM-CSRF", tc.token)
		r.Host = "localhost"
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatal(tc, w.Code)
		}
	}
}

func TestReviewExpiryAndBounds(t *testing.T) {
	var c cache[int]
	old := c.put(1)
	for n := range 12 {
		c.put(n)
	}
	if _, err := c.get(old, true); err == nil {
		t.Fatal("unbounded review history")
	}
	id := c.put(99)
	c.entries[len(c.entries)-1].until = time.Now().Add(-time.Minute)
	if _, err := c.get(id, true); err == nil {
		t.Fatal("expired review approved")
	}
}

func TestBridgeHost(t *testing.T) {
	app, err := New(download.NewRuntime(t.TempDir(), t.TempDir(), download.Options{}), "")
	if err != nil {
		t.Fatal(err)
	}
	// Docker forwards the published port but preserves the Unraid LAN Host.
	// The browser also supplies a matching Origin for a rebound hostname.
	for _, tc := range []struct {
		host string
		want int
	}{
		{"192.168.50.20:18473", http.StatusOK},
		{"192.0.2.1", http.StatusOK},
		{"[2001:db8::1]:18473", http.StatusOK},
		{"[fd00::20]", http.StatusOK},
		{"attacker.example:18473", http.StatusForbidden},
		{"192.168.50.20.attacker.example:18473", http.StatusForbidden},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Host = tc.host
		r.Header.Set("Origin", "http://"+tc.host)
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Errorf("Host %q returned %d, want %d", tc.host, w.Code, tc.want)
		}
	}
}

func TestHostGuard(t *testing.T) {
	app, err := New(download.NewRuntime(t.TempDir(), t.TempDir(), download.Options{}), "tower.local, My-NAS")
	if err != nil {
		t.Fatal(err)
	}
	var csrf string
	request := func(method, path, host string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader("{}"))
		r.Host = host
		r.Header.Set("Origin", "http://"+host)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-HFMM-CSRF", csrf)
		r.Header.Set("X-Forwarded-Host", "localhost")
		w := httptest.NewRecorder()
		app.ServeHTTP(w, r)
		return w
	}
	for _, host := range []string{"127.0.0.1:18473", "localhost", "tower.local", "TOWER.local.:18473", "my-nas"} {
		w := request("GET", "/", host)
		match := regexp.MustCompile(`name="csrf" content="([^"]+)"`).FindStringSubmatch(w.Body.String())
		if w.Code != 200 || len(match) != 2 {
			t.Fatal(host, w.Code)
		}
		csrf = match[1]
	}
	// The POST has a valid token and an Origin matching the hostile Host.
	// The same plain denial must also cover the shell, static files and SSE.
	for _, route := range []string{"GET /", "GET /app.js", "GET /ui/state", "GET /ui/events", "POST /ui/confirm", "GET /unknown", "OPTIONS *"} {
		method, path, _ := strings.Cut(route, " ")
		w := request(method, path, "attacker.example:18473")
		if w.Code != http.StatusForbidden || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") ||
			!strings.Contains(w.Body.String(), "localhost") || strings.Contains(w.Body.String(), csrf) {
			t.Fatal(route, w.Code, w.Body.String())
		}
	}
	for _, host := range []string{
		"", "localhost.attacker.example", "sub.tower.local", "tower.local:bad", "localhost:65536", "[localhost]", "localhost@attacker.example",
		"192.168.1.256", "192.168.01.1", "[192.168.1.1]:18473", "192.168.1.1:0", "192.168.1.1:bad",
		"2001:db8::1", "[2001:db8::1", "[2001:db8::1]:65536", "[fe80::1%eth0]", "[fe80::1%25eth0]:18473",
	} {
		if w := request("GET", "/", host); w.Code != http.StatusForbidden {
			t.Errorf("accepted %q", host)
		}
	}
}

func TestHostConfiguration(t *testing.T) {
	for _, list := range []string{"*", "*.local", ".local", "tower,,nas", "tower:8080", "http://tower", "192.0.2.1", "[::1]", "my server"} {
		if _, err := New(nil, list); err == nil {
			t.Errorf("accepted %q", list)
		}
	}
}
