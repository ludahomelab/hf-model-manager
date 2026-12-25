// Package hub discovers models and builds commit-pinned file selections.
package hub

import (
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

func (c *Client) get(ctx context.Context, route string, out any) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+route, nil)
	if err != nil {
		return "", err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	client := *c.http
	client.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		repo, pinned, ok := strings.Cut(req.URL.Path, "/resolve/")
		expected := "/api/resolve-cache/models" + repo + "/" + pinned
		if !ok || len(via) > 4 || r.URL.User != nil {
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
			return "", uerr.Err
		}
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return "", &HTTPError{res.StatusCode, res.Header.Get("X-Error-Code") == "GatedRepo", res.Header.Get("Retry-After"), res.Header.Get("RateLimit")}
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxMetadata+1))
	if err != nil {
		return "", err
	}
	if len(data) > maxMetadata {
		return "", errors.New("Hub metadata too large")
	}
	if err = json.Unmarshal(data, out); err != nil {
		return "", err
	}
	match := nextLink.FindStringSubmatch(strings.Join(res.Header.Values("Link"), ","))
	if match == nil {
		return "", nil
	}
	next, err := req.URL.Parse(match[1])
	if err != nil || next.Scheme != req.URL.Scheme || next.Host != req.URL.Host || next.User != nil || next.EscapedPath() != req.URL.EscapedPath() || next.Query().Get("cursor") == "" {
		return "", errors.New("invalid Hub pagination link")
	}
	// Keep our own filters and SHA. Only take the cursor from the server.
	return next.Query().Get("cursor"), nil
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
	var err error
	r.Next, err = c.get(ctx, "/api/models?"+q.Encode(), &r.Models)
	return r, err
}

var repoID = regexp.MustCompile(`^[a-zA-Z0-9_][\w.-]*/[a-zA-Z0-9_][\w.-]*$`)
var sha = regexp.MustCompile(`^[a-f0-9]{40}$`)
var digest = regexp.MustCompile(`^[a-f0-9]{64}$`)

type Ref struct{ Name, Ref, TargetCommit string }
type Refs struct{ Branches, Tags []Ref }

func (c *Client) Refs(ctx context.Context, repo string) (Refs, error) {
	if !repoID.MatchString(repo) {
		return Refs{}, errors.New("expected owner/model")
	}
	var refs Refs
	_, err := c.get(ctx, "/api/models/"+repo+"/refs", &refs)
	return refs, err
}

type Revision struct {
	Repo, Ref, SHA string
	Library        string `json:"library_name"`
	Tags           []string
	Safetensors    struct{ Total int64 }
}

func (c *Client) Resolve(ctx context.Context, repo, ref string) (Revision, error) {
	if !repoID.MatchString(repo) || ref == "" || ref == "." || ref == ".." {
		return Revision{}, errors.New("invalid repository or revision")
	}
	var r Revision
	_, err := c.get(ctx, "/api/models/"+repo+"/revision/"+url.PathEscape(ref), &r)
	if err != nil {
		return Revision{}, err
	}
	if !sha.MatchString(r.SHA) || (sha.MatchString(ref) && ref != r.SHA) {
		return Revision{}, errors.New("invalid or mismatched commit")
	}
	r.Repo, r.Ref = repo, ref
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
	if !repoID.MatchString(r.Repo) || !sha.MatchString(r.SHA) {
		return nil, errors.New("tree requires a pinned revision")
	}
	route := "/api/models/" + r.Repo + "/tree/" + r.SHA + "?recursive=true"
	var files []File
	var total int64
	paths, cursors := map[string]bool{}, map[string]bool{}
	for page := route; ; {
		var entries []struct {
			Type, Path, OID, XetHash string
			Size                     *int64
			LFS                      *struct {
				OID  string
				Size int64
			}
		}
		next, err := c.get(ctx, page, &entries)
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
		if next == "" {
			return files, nil
		}
		if cursors[next] {
			return nil, errors.New("repeated tree cursor")
		}
		cursors[next] = true
		page = route + "&cursor=" + url.QueryEscape(next)
	}
}
