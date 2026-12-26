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
	app := New(download.NewRuntime(t.TempDir(), t.TempDir(), download.Options{}))
	var csrf string
	for _, path := range []string{"/", "/search", "/model", "/downloads", "/library", "/style.css", "/app.js", "/model.js", "/ui.js", "/logo.svg"} {
		r := httptest.NewRequest("GET", path, nil)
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
		{"http://example.com", "text/plain", csrf}, {"http://example.com", "application/json", "no"},
	} {
		r := httptest.NewRequest("POST", "/ui/confirm", strings.NewReader("{}"))
		r.Header.Set("Origin", tc.origin)
		r.Header.Set("Content-Type", tc.kind)
		r.Header.Set("X-HFMM-CSRF", tc.token)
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
