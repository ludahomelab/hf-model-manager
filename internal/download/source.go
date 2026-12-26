package download

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
)

var (
	ErrRange    = errors.New("resume range rejected; retain the part for reconciliation or cancel and restart")
	ErrDigest   = errors.New("file hash mismatch; cancel and retry the pinned download")
	ErrMetadata = errors.New("response contradicts pinned Hub metadata")
)

type source struct {
	client http.Client
	token  string
}

func newSource(token string) source {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = time.Minute
	transport.DisableCompression = true
	return source{client: http.Client{Transport: transport}, token: token}
}

const hubOrigin = "https://huggingface.co"

func headers(h http.Header, r hub.Revision, f hub.File) error {
	if v := h.Get("X-Repo-Commit"); v != "" && v != r.SHA {
		return ErrMetadata
	}
	if v := h.Get("X-Linked-Size"); v != "" && v != strconv.FormatInt(f.Size, 10) {
		return ErrMetadata
	}
	for _, key := range []string{"X-Linked-Etag", "ETag"} {
		v := strings.Trim(h.Get(key), `"`)
		if (isHash(v, 40) || isHash(v, 64)) && v != f.Hash {
			return ErrMetadata
		}
	}
	return nil
}

// stream resolves a fresh signed URL on each attempt. Only a pinned Hub
// resolve-cache path and the Hub package's delivery hosts can receive redirects.
func (s source) stream(ctx context.Context, r hub.Revision, f hub.File, offset int64) (io.ReadCloser, error) {
	pinned := r.Repo + "/" + r.SHA + "/" + f.Path
	route := r.Repo + "/resolve/" + r.SHA + "/" + f.Path
	endpoint := hubOrigin + "/" + (&url.URL{Path: route}).EscapedPath()
	client := s.client
	client.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		if len(via) > 5 || next.URL.User != nil {
			return ErrMetadata
		}
		if via[len(via)-1].URL.Host == "huggingface.co" {
			if err := headers(next.Response.Header, r, f); err != nil {
				return err
			}
			if next.URL.Scheme == "https" && next.URL.Host == "huggingface.co" && next.URL.Path == "/api/resolve-cache/models/"+pinned {
				return nil
			}
		}
		if !hub.TrustedDeliveryURL(next.URL) {
			return ErrMetadata
		}
		next.Header.Del("Authorization")
		next.Header.Del("Referer")
		return nil
	}
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept-Encoding", "identity")
		if s.token != "" {
			req.Header.Set("Authorization", "Bearer "+s.token)
		}
		if offset > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
		}
		res, err := client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, context.Cause(ctx)
			}
			if errors.Is(err, ErrMetadata) {
				return nil, ErrMetadata
			}
			// net/http wraps errors with URLs which may contain signed credentials.
			return nil, errNetwork
		}
		onHub := res.Request.URL.Host == "huggingface.co"
		if !onHub && res.StatusCode == 403 && attempt == 0 {
			res.Body.Close()
			continue
		}
		if res.StatusCode == 416 || offset > 0 && res.StatusCode == 200 {
			res.Body.Close()
			return nil, fmt.Errorf("%w (HTTP %d)", ErrRange, res.StatusCode)
		}
		if res.StatusCode != 200 && res.StatusCode != 206 {
			res.Body.Close()
			return nil, &hub.HTTPError{Status: res.StatusCode, Gated: res.Header.Get("X-Error-Code") == "GatedRepo", RetryAfter: res.Header.Get("Retry-After"), RateLimit: res.Header.Get("RateLimit")}
		}
		if res.StatusCode == 206 && res.Header.Get("Content-Range") != fmt.Sprintf("bytes %d-%d/%d", offset, f.Size-1, f.Size) {
			res.Body.Close()
			return nil, ErrRange
		}
		encoding := res.Header.Get("Content-Encoding")
		if onHub && headers(res.Header, r, f) != nil || res.ContentLength >= 0 && res.ContentLength != f.Size-offset || encoding != "" && encoding != "identity" {
			res.Body.Close()
			return nil, ErrMetadata
		}
		return res.Body, nil
	}
}

var errNetwork = errors.New("Hub transport failed")
var resetSeconds = regexp.MustCompile(`(?:^|;)\s*t=([0-9]+)`)

func retryDelay(err error, attempt int) (time.Duration, bool) {
	var status *hub.HTTPError
	if errors.As(err, &status) {
		if status.Status != 429 && (status.Status < 500 || status.Status > 599) {
			return 0, false
		}
		value := status.RetryAfter
		if when, err := http.ParseTime(value); err == nil && time.Until(when) > 0 {
			return time.Until(when), true
		}
		if seconds, err := strconv.ParseUint(value, 10, 32); err == nil && seconds > 0 {
			return time.Duration(seconds) * time.Second, true
		}
		if match := resetSeconds.FindStringSubmatch(status.RateLimit); match != nil {
			if seconds, err := strconv.ParseUint(match[1], 10, 32); err == nil && seconds > 0 {
				return time.Duration(seconds) * time.Second, true
			}
		}
	} else if !errors.Is(err, errNetwork) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return 0, false
	}
	// Clamp before shifting, even for long outages. Jitter the delay in
	// [base, 2*base), with a two-minute ceiling for client-chosen waits.
	base := min(time.Second<<min(max(attempt, 0), 6), time.Minute)
	return base + rand.N(base), true
}
