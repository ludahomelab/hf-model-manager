// Package hub discovers models and builds commit-pinned file selections.
package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
)

const origin = "https://huggingface.co"
const maxMetadata = 8 << 20

type Client struct {
	base  string
	http  *http.Client
	token string
}

func New(token string) *Client {
	return &Client{origin, &http.Client{Timeout: 30 * time.Second}, token}
}

// WithTransport isolates request budgeting from unrelated interactive calls.
func (c *Client) WithTransport(rt http.RoundTripper) *Client {
	clone := *c
	client := *c.http
	client.Transport = rt
	clone.http = &client
	return &clone
}

// HTTPError exposes retry hints without including response bodies or credentials.
type HTTPError struct {
	Status                int
	Gated                 bool
	RetryAfter, RateLimit string
}

func (e *HTTPError) Error() string {
	switch {
	case e.Gated:
		return "gated model: request access in the browser and check your token"
	case e.Status == 401:
		return "check your token and private repository access (401)"
	case e.Status == 403:
		return "access denied: check token scope, terms and approval (403)"
	case e.Status == 429:
		return "Hub rate limit reached (429), retry later"
	}
	return fmt.Sprintf("Hub returned HTTP %d", e.Status)
}

var nextLink = regexp.MustCompile(`<([^>]+)>\s*;\s*rel="?next"?`)

// TrustedDeliveryURL is the shared allowlist for metadata and future payload
// transfers. Signed delivery URLs never need the Hub bearer credential.
func TrustedDeliveryURL(u *url.URL) bool {
	if u.Scheme != "https" || u.User != nil || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	switch host {
	case "cdn-lfs.huggingface.co", "cdn-lfs.hf.co", "cdn-lfs-us-1.hf.co", "cdn-lfs-eu-1.hf.co", "cas-bridge.xethub.hf.co":
		return true
	}
	return strings.HasSuffix(host, ".cdn.hf.co")
}

type pageInfo struct{ Repo, Next string }

func modelRoute(u *url.URL) (string, string) {
	parts := strings.SplitN(strings.TrimPrefix(u.EscapedPath(), "/api/models/"), "/", 3)
	if len(parts) != 3 || !strings.HasPrefix(u.Path, "/api/models/") {
		return "", ""
	}
	name := parts[0] + "/" + parts[1]
	if !repoID.MatchString(name) {
		return "", ""
	}
	return name, parts[2]
}

func (c *Client) get(ctx context.Context, route string, out any) (pageInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+route, nil)
	if err != nil {
		return pageInfo{}, err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	endpoint := req.URL
	repoName, operation := modelRoute(endpoint)
	client := *c.http
	client.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if len(via) > 4 || r.URL.User != nil {
			return errors.New("unexpected metadata redirect")
		}
		if strings.HasPrefix(req.URL.Path, "/api/") {
			// Only the repository name may change. Retain recursion and cursor parameters.
			name, op := modelRoute(r.URL)
			if repoName == "" || name == "" || op != operation || r.URL.Scheme != req.URL.Scheme || r.URL.Host != req.URL.Host {
				return errors.New("unexpected Hub API redirect")
			}
			r.URL.RawQuery = req.URL.RawQuery
			endpoint = r.URL
			repoName = name
			return nil
		}
		repo, pinned, ok := strings.Cut(req.URL.Path, "/resolve/")
		expected := "/api/resolve-cache/models" + repo + "/" + pinned
		if !ok {
			return errors.New("unexpected metadata redirect")
		}
		if TrustedDeliveryURL(r.URL) {
			r.Header.Del("Authorization")
			r.Header.Del("Referer")
			return nil
		}
		if r.URL.Scheme != req.URL.Scheme || r.URL.Host != req.URL.Host || r.URL.Path != expected || via[len(via)-1].URL.Host != req.URL.Host {
			return errors.New("unexpected metadata redirect")
		}
		return nil
	}
	res, err := client.Do(req)
	if err != nil {
		// net/http errors may contain signed redirect query strings.
		var uerr *url.Error
		if errors.As(err, &uerr) {
			return pageInfo{}, uerr.Err
		}
		return pageInfo{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return pageInfo{}, &HTTPError{res.StatusCode, res.Header.Get("X-Error-Code") == "GatedRepo", res.Header.Get("Retry-After"), res.Header.Get("RateLimit")}
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxMetadata+1))
	if err != nil {
		return pageInfo{}, err
	}
	if len(data) > maxMetadata {
		return pageInfo{}, errors.New("Hub metadata too large")
	}
	// Reject accidentally reflected bearer values before exposing model
	// metadata, cards or pagination cursors. Account has its own projection.
	if route != "/api/whoami-v2" && res.Request != nil {
		if token, ok := strings.CutPrefix(res.Request.Header.Get("Authorization"), "Bearer "); ok && token != "" {
			if bytes.Contains(data, []byte(token)) || strings.Contains(strings.Join(res.Header.Values("Link"), ","), token) {
				return pageInfo{}, errors.New("unsafe Hub metadata response")
			}
		}
	}
	if card, ok := out.(*string); ok {
		*card = string(data)
		return pageInfo{}, nil
	}
	if err = json.Unmarshal(data, out); err != nil {
		return pageInfo{}, err
	}
	match := nextLink.FindStringSubmatch(strings.Join(res.Header.Values("Link"), ","))
	if match == nil {
		return pageInfo{Repo: repoName}, nil
	}
	next, err := endpoint.Parse(match[1])
	if err != nil || next.Scheme != req.URL.Scheme || next.Host != req.URL.Host || next.User != nil || next.EscapedPath() != endpoint.EscapedPath() || next.Query().Get("cursor") == "" {
		return pageInfo{}, errors.New("invalid Hub pagination link")
	}
	// Keep our own filters and SHA. Only take the cursor from the server.
	return pageInfo{Repo: repoName, Next: next.Query().Get("cursor")}, nil
}

type Model struct {
	ID               string
	Tags             []string
	Downloads, Likes int64
}
type Results struct {
	Models []Model
	Next   string
}

// Search returns one page. Pass Next as cursor for the same query.
func (c *Client) Search(ctx context.Context, query, format, cursor string) (Results, error) {
	q := url.Values{"search": {query}, "limit": {"50"}}
	switch f := strings.ToLower(format); f {
	case "", "all":
	case "mlx", "gguf", "safetensors":
		q.Set("filter", f)
	default:
		return Results{}, errors.New("unknown format")
	}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	var r Results
	info, err := c.get(ctx, "/api/models?"+q.Encode(), &r.Models)
	r.Next = info.Next
	return r, err
}

var repoID = regexp.MustCompile(`^[a-zA-Z0-9_][\w.-]*/[a-zA-Z0-9_][\w.-]*$`)
var sha = regexp.MustCompile(`^[a-f0-9]{40}$`)
var digest = regexp.MustCompile(`^[a-f0-9]{64}$`)

func ValidRepo(name string) bool { return repoID.MatchString(name) }

type Ref struct{ Name, Ref, TargetCommit string }
type Refs struct {
	Repo           string `json:"-"`
	Branches, Tags []Ref
}

func (c *Client) Refs(ctx context.Context, repo string) (Refs, error) {
	if !repoID.MatchString(repo) {
		return Refs{}, errors.New("expected owner/model")
	}
	var refs Refs
	info, err := c.get(ctx, "/api/models/"+repo+"/refs", &refs)
	refs.Repo = info.Repo
	return refs, err
}

type Revision struct {
	Repo, Ref, SHA string
	RefKind        string `json:",omitempty"`
	Library        string `json:"library_name"`
	Tags           []string
	Safetensors    struct{ Total int64 }
}

func (c *Client) Resolve(ctx context.Context, repo, ref string) (Revision, error) {
	if !repoID.MatchString(repo) || ref == "" || ref == "." || ref == ".." {
		return Revision{}, errors.New("invalid repository or revision")
	}
	var response struct {
		Revision
		ID string
	}
	info, err := c.get(ctx, "/api/models/"+repo+"/revision/"+url.PathEscape(ref), &response)
	r := response.Revision
	if err != nil {
		return Revision{}, err
	}
	if !sha.MatchString(r.SHA) || (sha.MatchString(ref) && ref != r.SHA) {
		return Revision{}, errors.New("invalid or mismatched commit")
	}
	r.Repo, r.Ref = info.Repo, ref
	r.RefKind = ""
	if response.ID != "" {
		if !repoID.MatchString(response.ID) {
			return Revision{}, errors.New("invalid canonical repository ID")
		}
		r.Repo = response.ID
	}
	return r, nil
}

type File struct {
	Path            string
	Size            int64
	Algorithm, Hash string
}

func safeName(p string) bool {
	return p != "" && p != "." && p != ".." && !strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "../") && !strings.ContainsAny(p, "\\\x00") && path.Clean(p) == p
}

func (c *Client) Tree(ctx context.Context, r Revision) ([]File, error) {
	return c.tree(ctx, &r)
}

// A repository can also move between revision resolution and tree listing.
func (c *Client) tree(ctx context.Context, r *Revision) ([]File, error) {
	if !repoID.MatchString(r.Repo) || !sha.MatchString(r.SHA) {
		return nil, errors.New("tree requires a pinned revision")
	}
	route := func() string { return "/api/models/" + r.Repo + "/tree/" + r.SHA + "?recursive=true" }
	var files []File
	var total int64
	paths, cursors := map[string]bool{}, map[string]bool{}
	for page := route(); ; {
		var entries []struct {
			Type, Path, OID, XetHash string
			Size                     *int64
			LFS                      *struct {
				OID  string
				Size int64
			}
		}
		info, err := c.get(ctx, page, &entries)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if e.Type == "directory" {
				continue
			}
			if e.Type != "file" || !safeName(e.Path) || paths[e.Path] || e.Size == nil || *e.Size < 0 {
				return nil, fmt.Errorf("invalid tree entry %q", e.Path)
			}
			// Keep the entire tree and the working-memory allowance within int64.
			if *e.Size > (1<<62)-total {
				return nil, errors.New("invalid aggregate tree size")
			}
			total += *e.Size
			paths[e.Path] = true
			f := File{e.Path, *e.Size, "git-sha1", e.OID}
			if e.LFS != nil {
				if !digest.MatchString(e.LFS.OID) || e.LFS.Size != f.Size {
					return nil, fmt.Errorf("invalid LFS metadata for %s", f.Path)
				}
				f.Algorithm, f.Hash = "sha256", e.LFS.OID
			} else if e.XetHash != "" || !sha.MatchString(e.OID) {
				return nil, fmt.Errorf("missing payload digest for %s", f.Path)
			}
			files = append(files, f)
		}
		r.Repo = info.Repo
		next := info.Next
		if next == "" {
			return files, nil
		}
		if cursors[next] {
			return nil, errors.New("repeated tree cursor")
		}
		cursors[next] = true
		page = route() + "&cursor=" + url.QueryEscape(next)
	}
}

// Card returns bounded, unrendered README text at the analyzed commit.
// Use the metadata client's delivery-host, credential and redirect rules.
func (c *Client) Card(ctx context.Context, r Revision) (string, error) {
	if !repoID.MatchString(r.Repo) || !sha.MatchString(r.SHA) {
		return "", errors.New("card requires a pinned revision")
	}
	var card string
	_, err := c.get(ctx, "/"+r.Repo+"/resolve/"+r.SHA+"/README.md", &card)
	return card, err
}

// History visits newest first and never follows an upstream URL directly.
func (c *Client) History(ctx context.Context, repo, ref string, limit int, visit func(Revision, []File) bool) error {
	if !ValidRepo(repo) || ref == "" || ref == "." || ref == ".." {
		return fmt.Errorf("invalid repository or branch")
	}
	route := "/api/models/" + repo + "/commits/" + url.PathEscape(ref)
	page := route
	for limit > 0 {
		var commits []struct{ ID string }
		p, e := c.get(ctx, page, &commits)
		if e != nil {
			return e
		}
		for _, row := range commits {
			r := Revision{Repo: repo, Ref: ref, SHA: row.ID, RefKind: "branch"}
			tree, e := c.Tree(ctx, r)
			if e != nil {
				return e
			}
			limit--
			if visit(r, tree) || limit == 0 {
				return nil
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(250 * time.Millisecond):
			}
		}
		if p.Next == "" || len(commits) == 0 {
			return nil
		}
		page = route + "?cursor=" + url.QueryEscape(p.Next)
	}
	return nil
}

// Transport allows a request budget to wrap the current metadata transport.
func (c *Client) Transport() http.RoundTripper {
	if c.http.Transport == nil {
		return http.DefaultTransport
	}
	return c.http.Transport
}
