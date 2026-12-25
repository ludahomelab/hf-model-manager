package hub

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	repo    = "org/model"
	commit  = "0123456789abcdef0123456789abcdef01234567"
	api     = "/api/models/" + repo
	tree    = api + "/tree/" + commit
	resolve = "/" + repo + "/resolve/" + commit + "/"
)

func mock(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(h)
	t.Cleanup(server.Close)
	c := New("mock")
	c.base = server.URL
	return c
}

func TestSearch(t *testing.T) {
	for _, format := range []string{"all", "GGUF", "MLX", "safetensors"} {
		t.Run(format, func(t *testing.T) {
			c := mock(t, func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if r.URL.Path != "/api/models" || q.Get("search") != "a + b" || q.Get("cursor") != "c/d" || r.Header.Get("Authorization") != "Bearer mock" {
					t.Error(r.URL)
				}
				if format == "all" && q.Has("filter") || format != "all" && q.Get("filter") != strings.ToLower(format) {
					t.Error(q)
				}
				w.Header().Set("Link", `</api/models?cursor=abc%2B>; rel="next"`)
				fmt.Fprint(w, `[{"id":"org/model","tags":["mlx"],"likes":9}]`)
			})
			result, err := c.Search(t.Context(), "a + b", format, "c/d")
			if err != nil || result.Next != "abc+" || len(result.Models) != 1 || result.Models[0].ID != repo || result.Models[0].Likes != 9 {
				t.Fatal(result, err)
			}
		})
	}
	if _, err := New("").Search(t.Context(), "", "bad", ""); err == nil {
		t.Fatal("invalid format")
	}
}

func TestBranchPinning(t *testing.T) {
	hash := strings.Repeat("a", 64)
	c := mock(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.EscapedPath() {
		case api + "/refs":
			fmt.Fprintf(w, `{"branches":[{"name":"dev/4bit","targetCommit":"%s"}],"tags":[{"name":"v1"}]}`, commit)
		case api + "/revision/dev%2F4bit":
			fmt.Fprintf(w, `{"sha":"%s","library_name":"mlx","safetensors":{"total":420}}`, commit)
		case tree:
			q := r.URL.Query()
			if q.Get("recursive") != "true" {
				t.Error(q)
			}
			if q.Get("cursor") == "" {
				w.Header().Set("Link", `<`+tree+`?cursor=two>; rel="next"`)
				fmt.Fprintf(w, `[{"type":"directory","path":"sub"},{"type":"file","size":5,"path":"config.json","oid":"%s"}]`, commit)
			} else {
				if q.Get("cursor") != "two" {
					t.Error(q)
				}
				fmt.Fprintf(w, `[{"type":"file","size":42,"path":"sub/model.safetensors","oid":"%s","lfs":{"oid":"%s","size":42},"xetHash":"different"}]`, commit, hash)
			}
		case resolve + "config.json":
			fmt.Fprint(w, `{"model_type":"bert","quantization":{"bits":4,"group_size":64}}`)
		default:
			t.Error(r.URL)
			http.NotFound(w, r)
		}
	})
	ctx := t.Context()
	refs, err := c.Refs(ctx, repo)
	if err != nil || len(refs.Branches) != 1 || refs.Branches[0].TargetCommit != commit || refs.Tags[0].Name != "v1" {
		t.Fatal(refs, err)
	}
	rev, err := c.Resolve(ctx, repo, refs.Branches[0].Name)
	if err != nil || rev.SHA != commit || rev.Ref != "dev/4bit" {
		t.Fatal(rev, err)
	}
	a, err := c.Analyze(ctx, rev)
	if err != nil || len(a.Files) != 2 || a.Files[0].Algorithm != "git-sha1" || a.Files[1].Hash != hash || a.Files[1].Algorithm != "sha256" || a.Transformer.Parameters != 420 || a.Transformer.Quantization.Bits != 4 || a.Choices[0].Family != "MLX" {
		t.Fatal(a, err)
	}
	s, err := a.Select([]string{"sub/model.safetensors"}, nil)
	if err != nil || s.Revision.SHA != commit || s.Bytes != 42 || len(s.Files) != 1 || s.Files[0].Path != "sub/model.safetensors" {
		t.Fatal(s, err)
	}
}

func TestHTTPErrors(t *testing.T) {
	for _, tc := range []struct {
		code    int
		gated   bool
		message string
	}{
		{401, true, "request access"}, {403, true, "request access"}, {401, false, "token"}, {403, false, "scope"}, {429, false, "rate limit"},
	} {
		c := mock(t, func(w http.ResponseWriter, r *http.Request) {
			if tc.gated {
				w.Header().Set("X-Error-Code", "GatedRepo")
			}
			if tc.code == 429 {
				w.Header().Set("Retry-After", "30")
				w.Header().Set("RateLimit", "api;r=0;t=30")
			}
			http.Error(w, "private error detail", tc.code)
		})
		_, err := c.Resolve(t.Context(), repo, "main")
		var e *HTTPError
		if !errors.As(err, &e) || e.Status != tc.code || e.Gated != tc.gated || !strings.Contains(err.Error(), tc.message) || strings.Contains(err.Error(), "private error detail") {
			t.Fatal(err)
		}
		if tc.code == 429 && (e.RetryAfter != "30" || e.RateLimit != "api;r=0;t=30") {
			t.Fatal(e)
		}
	}
}

func TestRejectUnpinnedOrUnsafeTree(t *testing.T) {
	for _, tc := range []struct{ link, body string }{
		{"https://example.org" + tree + "?cursor=x", "[]"},
		{api + "/tree/main?cursor=x", "[]"},
		{tree + "?cursor=loop", "[]"},
		{"", `[{"type":"file","path":"../bad","size":1,"oid":"` + commit + `"}]`},
		{"", `[{"type":"file","path":"x","size":1,"oid":"` + commit + `","xetHash":"wrong"}]`},
	} {
		c := mock(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == api+"/revision/main" {
				fmt.Fprint(w, `{"sha":"abcdef"}`)
				return
			}
			if r.URL.Path != tree {
				t.Error(r.URL)
				http.NotFound(w, r)
				return
			}
			if tc.link != "" {
				w.Header().Set("Link", "<"+tc.link+">; rel=next")
			}
			fmt.Fprint(w, tc.body)
		})
		if _, err := c.Resolve(t.Context(), repo, "main"); err == nil {
			t.Fatal("short commit")
		}
		if _, err := c.Tree(t.Context(), Revision{Repo: repo, SHA: "main"}); err == nil {
			t.Fatal("mutable ref")
		}
		if _, err := c.Tree(t.Context(), Revision{Repo: repo, SHA: commit}); err == nil {
			t.Fatal(tc)
		}
	}
}

// Each fixture file costs ten bytes. Any attempted weight request fails the test.
func analyze(t *testing.T, configs map[string]string, weights ...string) (Analysis, error) {
	t.Helper()
	return analyzeSized(t, configs, nil, weights...)
}

func analyzeSized(t *testing.T, configs map[string]string, sizes map[string]int64, weights ...string) (Analysis, error) {
	t.Helper()
	c := mock(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == tree {
			var entries []map[string]any
			for _, name := range append(sortedKeys(configs), weights...) {
				size, ok := sizes[name]
				if !ok {
					size = 10
				}
				entries = append(entries, map[string]any{"type": "file", "path": name, "oid": commit, "size": size})
			}
			json.NewEncoder(w).Encode(entries)
			return
		}
		if body, ok := configs[strings.TrimPrefix(r.URL.Path, resolve)]; ok && strings.HasPrefix(r.URL.Path, resolve) {
			fmt.Fprint(w, body)
			return
		}
		t.Error("unexpected request", r.URL)
		http.NotFound(w, r)
	})
	return c.Analyze(t.Context(), Revision{Repo: repo, Ref: "main", SHA: commit})
}

func TestPinnedConfigRedirect(t *testing.T) {
	for _, target := range []string{commit, "main"} {
		cache := "/api/resolve-cache/models/" + repo + "/" + target + "/config.json"
		c := mock(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case resolve + "config.json":
				http.Redirect(w, r, cache, 307)
			case cache:
				if target != commit {
					t.Error("followed mutable redirect")
				}
				fmt.Fprint(w, "{}")
			default:
				t.Error(r.URL)
			}
		})
		var cfg Transformer
		_, err := c.get(t.Context(), resolve+"config.json", &cfg)
		if (err == nil) != (target == commit) {
			t.Fatal(target, err)
		}
	}
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestMetadataDeliveryRedirects(t *testing.T) {
	for _, tc := range []struct {
		target            string
		allowed, oversize bool
	}{
		{"https://cdn-lfs.huggingface.co/config", true, false},
		{"https://cas-bridge.xethub.hf.co/config", true, false},
		{"https://us.aws.cdn.hf.co/config", true, false},
		{"https://cdn-lfs.hf.co/config", true, true},
		{"http://cdn-lfs.hf.co/config", false, false},
		{"https://cdn-lfs.hf.co.bad.example/config", false, false},
		{"https://cdn-lfs.hf.co:8443/config", false, false},
	} {
		t.Run(tc.target, func(t *testing.T) {
			c := New("mock")
			delivered := false
			c.http.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
				res := &http.Response{StatusCode: 302, Header: make(http.Header), Body: http.NoBody, Request: r}
				if r.URL.Host == "huggingface.co" {
					if r.Header.Get("Authorization") != "Bearer mock" {
						t.Fatal("missing hub credentials")
					}
					res.Header.Set("Location", tc.target)
					return res, nil
				}
				delivered = true
				if r.Header.Get("Authorization") != "" {
					t.Fatal("leaked bearer")
				}
				body := `{"model_type":"bert"}`
				if tc.oversize {
					body += strings.Repeat(" ", maxMetadata)
				}
				res.StatusCode = 200
				res.Body = io.NopCloser(strings.NewReader(body))
				return res, nil
			})
			var cfg Transformer
			_, err := c.get(t.Context(), resolve+"config.json", &cfg)
			if delivered != tc.allowed {
				t.Fatal("unexpected redirect behavior", err)
			}
			if tc.oversize {
				if err == nil || !strings.Contains(err.Error(), "too large") {
					t.Fatal(err)
				}
			} else if tc.allowed {
				if err != nil || cfg.ModelType != "bert" {
					t.Fatal(cfg, err)
				}
			} else if err == nil {
				t.Fatal("untrusted destination accepted")
			}
		})
	}
}

func TestRenamedRepo(t *testing.T) {
	const current = "new-owner/current"
	const newAPI = "/api/models/" + current
	const newTree = newAPI + "/tree/" + commit
	c := mock(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case api + "/refs", api + "/revision/main", tree:
			http.Redirect(w, r, newAPI+strings.TrimPrefix(r.URL.Path, api), http.StatusMovedPermanently)
		case newAPI + "/refs":
			fmt.Fprint(w, `{"branches":[{"name":"main"}]}`)
		case newAPI + "/revision/main":
			fmt.Fprintf(w, `{"sha":"%s","id":"%s"}`, commit, current)
		case newTree:
			if r.URL.Query().Get("recursive") != "true" {
				t.Error("lost recursion")
			}
			switch r.URL.Query().Get("cursor") {
			case "":
				w.Header().Set("Link", "<"+newTree+"?cursor=two>; rel=next")
				fmt.Fprintf(w, `[{"type":"file","size":2,"path":"config.json","oid":"%s"}]`, commit)
			case "two":
				fmt.Fprintf(w, `[{"type":"file","size":42,"path":"model.safetensors","oid":"%s"}]`, commit)
			default:
				t.Error(r.URL)
			}
		case "/" + current + "/resolve/" + commit + "/config.json":
			fmt.Fprint(w, "{}")
		default:
			t.Error(r.URL)
			http.NotFound(w, r)
		}
	})
	ctx := t.Context()
	refs, err := c.Refs(ctx, repo)
	if err != nil || refs.Repo != current || len(refs.Branches) != 1 {
		t.Fatal(refs, err)
	}
	rev, err := c.Resolve(ctx, repo, "main")
	if err != nil || rev.Repo != current || rev.SHA != commit {
		t.Fatal(rev, err)
	}
	// Also exercise a tree listing started from an older catalog entry.
	for _, name := range []string{current, repo} {
		rev.Repo = name
		a, err := c.Analyze(ctx, rev)
		if err != nil {
			t.Fatal(err)
		}
		s, err := a.Select([]string{"model.safetensors"}, nil)
		if err != nil || s.Revision.Repo != current || s.Revision.SHA != commit || s.Bytes != 44 {
			t.Fatal(s, err)
		}
	}
}

func TestRejectUnsafeAPIRedirects(t *testing.T) {
	for _, target := range []string{"https://cdn-lfs.hf.co" + api + "/revision/main", api + "/revision/other", api + "/revision/main"} {
		t.Run(target, func(t *testing.T) {
			c := mock(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != api+"/revision/main" {
					t.Errorf("followed changed operation: %s", r.URL)
				}
				http.Redirect(w, r, target, http.StatusTemporaryRedirect)
			})
			if _, err := c.Resolve(t.Context(), repo, "main"); err == nil || !strings.Contains(err.Error(), "redirect") {
				t.Fatal(err)
			}
		})
	}
}
