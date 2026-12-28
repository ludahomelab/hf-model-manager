package download

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"time"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"golang.org/x/sys/unix"
)

type credential struct{ Token, Generation string }

var tokenText = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,512}$`)
var ErrToken = errors.New("check the Hugging Face token")

const tokenFile = "huggingface.json"

func (a *Access) secrets() (*os.File, error) {
	root := a.c.dir
	if err := unix.Mkdirat(int(root.Fd()), "secrets", 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	dir, err := openChild(root, "secrets", unix.O_DIRECTORY|unix.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	if st, err := dir.Stat(); err != nil || st.Mode().Perm() != 0700 || root.Sync() != nil {
		dir.Close()
		return nil, ErrStorage
	}
	return dir, nil
}

func (a *Access) loadToken() error {
	dir, err := a.secrets()
	if err != nil {
		return err
	}
	defer dir.Close()
	f, err := openRegular(dir, tokenFile, unix.O_RDONLY)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Mode().Perm() != 0600 || st.Size() > 4096 {
		return ErrStorage
	}
	raw, err := io.ReadAll(io.LimitReader(f, 4097))
	var saved credential
	if err != nil || json.Unmarshal(raw, &saved) != nil || !tokenText.MatchString(saved.Token) || !validID(saved.Generation) {
		return ErrStorage
	}
	a.credential.Store(&saved)
	return nil
}

func (a *Access) saveToken(value string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	dir, err := a.secrets()
	if err != nil {
		return err
	}
	defer dir.Close()
	fd := int(dir.Fd())
	if value == "" {
		if err := unix.Unlinkat(fd, tokenFile, 0); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		a.credential.Store(nil)
		return dir.Sync()
	}
	saved := &credential{value, randomID()}
	temp := ".hf-" + randomID()
	f, err := openChild(dir, temp, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	defer unix.Unlinkat(fd, temp, 0)
	if err = json.NewEncoder(f).Encode(saved); err == nil {
		err = f.Sync()
	}
	if err != nil {
		return err
	}
	if err = unix.Renameat(fd, temp, fd, tokenFile); err != nil {
		return err
	}
	a.credential.Store(saved)
	return dir.Sync()
}

func rejected(err error) bool {
	var status *hub.HTTPError
	return errors.As(err, &status) && (status.Status == 401 || status.Status == 403)
}

// Saving always tests the exact submitted value. An empty Test uses the
// existing credential without returning it to the browser.
func (a *Access) TestToken(ctx context.Context, value string, save bool) (hub.Account, error) {
	current := a.credential.Load()
	if value == "" && !save && current != nil {
		value = current.Token
	}
	if !tokenText.MatchString(value) {
		return hub.Account{}, ErrToken
	}
	account, err := hub.New(value).Account(ctx)
	if rejected(err) {
		if current != nil && current.Token == value {
			a.reject(current)
		} else {
			// Deduplicate repeated manual tests without saving an invalid credential.
			a.c.notifications.publish(fmt.Sprintf("token-test:%x", sha256.Sum256([]byte(value))), "rejected", rejectionEvent())
		}
		return hub.Account{}, ErrToken
	}
	if err == nil && save {
		err = a.saveToken(value)
	}
	return account, err
}

func (a *Access) ClearToken() error { return a.saveToken("") }

func (a *Access) reject(c *credential) {
	if c == a.credential.Load() {
		a.c.notifications.TokenRejected(c.Generation)
	}
}

// Check separately since a gated repository can deny a perfectly valid token.
// One bounded worker coalesces concurrent failures and respects the strict
// whoami rate limit. The downloader never waits for it.
func (a *Access) confirmRejections(ctx context.Context) {
	defer close(a.done)
	var last *credential
	var next time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case c := <-a.check:
			if c != a.credential.Load() || c == last && time.Now().Before(next) {
				continue
			}
			last, next = c, time.Now().Add(time.Minute)
			if _, err := hub.New(c.Token).Account(ctx); rejected(err) {
				a.reject(c)
			}
		}
	}
}

type hubTransport struct {
	runtime *Runtime
	next    http.RoundTripper
}

// Read the current token for each request, including retries after rotation.
// Never attach it to a CDN or a signed delivery URL.
func (h hubTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	a := h.runtime.Access()
	if a == nil || req.URL.Scheme != "https" || req.URL.Host != "huggingface.co" || req.URL.User != nil {
		return h.next.RoundTrip(req)
	}
	c := a.credential.Load()
	if c == nil {
		return h.next.RoundTrip(req)
	}
	r := req.Clone(req.Context())
	r.Header.Set("Authorization", "Bearer "+c.Token)
	resp, err := h.next.RoundTrip(r)
	if err == nil && (resp.StatusCode == 401 || resp.StatusCode == 403) {
		select {
		case a.check <- c:
		default:
		}
	}
	return resp, err
}

func (r *Runtime) Hub() *hub.Client {
	return hub.New("").WithTransport(hubTransport{r, http.DefaultTransport})
}
