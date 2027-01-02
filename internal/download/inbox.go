package download

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"golang.org/x/sys/unix"
)

type ImportItem struct {
	Name, Repo string
	Snapshots  []string
}
type ImportResult struct {
	cleanup                           *cacheReview
	Token                             string `json:",omitempty"`
	Name, Repo, Ref, Snapshot, Commit string
	Matched, Unmatched, Extra         []string
	Files                             []hub.File
	sources                           []sourceFile
	tree                              map[string]hub.File
}
type sourceFile struct {
	Source, Git, Link string
	Parent            Identity
	ID                Identity
	Stamp             fileStamp
}
type ImportList struct {
	Pending []ImportRecovery
	Items   []ImportItem
	Results map[string]ImportResult
	At      string
	Depth   int
	Problem string
}
type inbox struct {
	adopt   sync.Mutex
	pending map[string]ImportRecovery
	sync.Mutex
	list    ImportList
	timer   *time.Timer
	stopped bool
	search  sync.Mutex
	budget  checkBudget
}

func (q *Queue) startInbox() {
	b := &q.inbox
	b.list.Results = map[string]ImportResult{}
	if e := q.catalog.db.QueryRow("SELECT at_time,depth FROM import_config").Scan(&b.list.At, &b.list.Depth); e == nil {
		q.armScan()
	}
}
func (q *Queue) stopInbox() {
	b := &q.inbox
	b.Lock()
	defer b.Unlock()
	b.stopped = true
	if b.timer != nil {
		b.timer.Stop()
	}
}
func (q *Queue) armScan() {
	b := &q.inbox
	if b.timer != nil {
		b.timer.Stop()
	}
	if b.list.At == "" || b.stopped {
		return
	}
	next := Schedule{At: b.list.At, Days: 1, Enabled: true}.next(time.Now(), false)
	b.timer = time.AfterFunc(time.Until(next), func() {
		b.Lock()
		defer b.Unlock()
		if !b.stopped && b.list.At != "" {
			q.scanLocked()
			q.armScan()
		}
	})
}
func (q *Queue) ConfigureImports(at string, depth int) error {
	if _, e := time.Parse("15:04", at); at != "" && (e != nil || len(at) != 5) || depth < 1 || depth > 200 {
		return ErrState
	}
	b := &q.inbox
	b.Lock()
	defer b.Unlock()
	if _, e := q.catalog.db.Exec("UPDATE import_config SET at_time=?,depth=?", at, depth); e != nil {
		return e
	}
	b.list.At = at
	b.list.Depth = depth
	q.armScan()
	return nil
}
func (q *Queue) Imports(scan bool) ImportList {
	b := &q.inbox
	b.Lock()
	defer b.Unlock()
	if scan {
		q.scanLocked()
	}
	l := b.list
	for _, v := range b.pending {
		l.Pending = append(l.Pending, v)
	}
	l.Results = map[string]ImportResult{}
	for k, v := range b.list.Results {
		l.Results[k] = v
	}
	return l
}
func (q *Queue) scanLocked() {
	l := &q.inbox.list
	l.Items = nil
	l.Problem = ""
	d, e := q.lib.parent("_import/item", true)
	if e != nil {
		l.Problem = e.Error()
		return
	}
	defer d.Close()
	names, e := d.Readdirnames(-1)
	if e != nil {
		l.Problem = e.Error()
		return
	}
	sort.Strings(names)
	for _, n := range names {
		if !safePath(n) {
			continue
		}
		item := ImportItem{Name: n}
		base := "_import/" + n
		if strings.HasPrefix(n, "models--") {
			snaps, e := openChild(d, n+"/snapshots", unix.O_DIRECTORY|unix.O_RDONLY, 0)
			if e == nil {
				ns, _ := snaps.Readdirnames(-1)
				snaps.Close()
				for _, s := range ns {
					if isHash(s, 40) {
						item.Snapshots = append(item.Snapshots, s)
					}
				}
				sort.Strings(item.Snapshots)
			}
		}
		guess := strings.Replace(strings.TrimPrefix(n, "models--"), "--", "/", 1)
		if hub.ValidRepo(guess) && strings.Contains(guess, "/") {
			item.Repo = guess
		} else {
			for _, file := range []string{"config.json", "model_index.json", "README.md", "README"} {
				f, e := openRegular(d, n+"/"+file, unix.O_RDONLY)
				if e != nil {
					continue
				}
				raw, _ := io.ReadAll(io.LimitReader(f, 65536))
				f.Close()
				if m := repoHint.FindSubmatch(raw); len(m) > 1 && hub.ValidRepo(string(m[1])) {
					item.Repo = string(m[1])
					break
				}
			}
		}
		if item.Repo == "" {
			child, e := openChild(q.lib.dir, base, unix.O_DIRECTORY|unix.O_RDONLY, 0)
			if e == nil {
				dirs, _ := child.Readdirnames(-1)
				child.Close()
				for _, part := range dirs {
					if repo := n + "/" + part; hub.ValidRepo(repo) && safePath(repo) {
						sub, e := openChild(d, repo, unix.O_DIRECTORY|unix.O_RDONLY, 0)
						if e == nil {
							sub.Close()
							l.Items = append(l.Items, ImportItem{Name: repo, Repo: repo})
						}
					}
				}
			}
		}
		l.Items = append(l.Items, item)
	}
}

var repoHint = regexp.MustCompile(`(?i)(?:_name_or_path|repo_id|model_id|base_model|huggingface[.]co/)["' :\t]*([a-z0-9_.-]+/[a-z0-9_.-]+)`)

func (q *Queue) fingerprint(src string) (sourceFile, hub.File, error) {
	var s sourceFile
	var file hub.File
	d, e := q.lib.parent(src, false)
	if e != nil {
		return s, file, e
	}
	defer d.Close()
	f, e := openRegular(d, path.Base(src), unix.O_RDONLY)
	if e != nil {
		return s, file, e
	}
	defer f.Close()
	parent, e := reviewedEntry(d)
	if e != nil {
		return s, file, e
	}
	s.Parent = parent.ID
	s.Source = src
	s.ID, e = identity(f)
	if e != nil {
		return s, file, e
	}
	s.Stamp, e = stamp(f)
	if e != nil {
		return s, file, e
	}
	git, sum := sha1.New(), sha256.New()
	fmt.Fprintf(git, "blob %d\x00", s.Stamp.Size)
	n, e := io.Copy(io.MultiWriter(git, sum), f)
	if e != nil || uint64(n) != s.Stamp.Size || checkName(d, path.Base(src), s.ID, s.Stamp) != nil {
		return s, file, ErrConflict
	}
	s.Git = fmt.Sprintf("%x", git.Sum(nil))
	return s, hub.File{Algorithm: "sha256", Hash: fmt.Sprintf("%x", sum.Sum(nil)), Size: n}, nil
}

func (q *Queue) collect(ctx context.Context, r *ImportResult, base, rel string) error {
	if len(r.Files) >= 100000 || len(base)+len(rel) > 4094 {
		return ErrConflict
	}
	if e := ctx.Err(); e != nil {
		return e
	}
	src := path.Join(base, rel)
	d, e := openChild(q.lib.dir, src, unix.O_DIRECTORY|unix.O_RDONLY, 0)
	if e == nil {
		names, e := d.Readdirnames(-1)
		d.Close()
		if e != nil {
			return e
		}
		sort.Strings(names)
		for _, n := range names {
			child := path.Join(rel, n)
			if !safePath(child) {
				return ErrConflict
			}
			if e = q.collect(ctx, r, base, child); e != nil {
				return e
			}
		}
		return nil
	}
	if !errors.Is(e, unix.ENOTDIR) && !errors.Is(e, unix.ELOOP) {
		return e
	}
	link := ""
	if r.Snapshot != "" {
		link = src
		target, e := q.readLink(src)
		if e != nil {
			return e
		}
		blob := path.Base(target)
		if !(isHash(blob, 40) || isHash(blob, 64)) || target != strings.Repeat("../", 2+strings.Count(rel, "/"))+"blobs/"+blob {
			return ErrConflict
		}
		src = "_import/" + r.Name + "/blobs/" + blob
	}
	s, f, e := q.fingerprint(src)
	if e != nil {
		return e
	}
	s.Link = link
	f.Path = rel
	if rel == "" {
		f.Path = path.Base(src)
	}
	r.Files = append(r.Files, f)
	r.sources = append(r.sources, s)
	return nil
}
func (q *Queue) readLink(src string) (string, error) {
	d, e := q.lib.parent(src, false)
	if e != nil {
		return "", e
	}
	defer d.Close()
	buf := make([]byte, 4096)
	n, e := unix.Readlinkat(int(d.Fd()), path.Base(src), buf)
	if e != nil {
		return "", e
	}
	return string(buf[:n]), nil
}

func (r *ImportResult) match(rev hub.Revision, tree []hub.File) bool {
	byName := map[string]hub.File{}
	for _, f := range tree {
		byName[f.Path] = f
	}
	var yes, no, extra []string
	for i, f := range r.Files {
		remote, ok := byName[f.Path]
		delete(byName, f.Path)
		if ok && remote.Size == f.Size && (remote.Algorithm == "sha256" && remote.Hash == f.Hash || remote.Algorithm == "git-sha1" && remote.Hash == r.sources[i].Git) {
			yes = append(yes, f.Path)
		} else {
			no = append(no, f.Path)
		}
	}
	if len(yes) < len(r.Matched) {
		return false
	}
	for p := range byName {
		extra = append(extra, p)
	}
	sort.Strings(extra)
	r.Matched = yes
	r.Unmatched = no
	r.Extra = extra
	if len(no) > 0 {
		return false
	}
	r.Commit = rev.SHA
	r.tree = byName
	for _, f := range tree {
		byName[f.Path] = f
	}
	for i, f := range r.Files {
		r.Files[i] = byName[f.Path]
	}
	return true
}

func (q *Queue) Identify(ctx context.Context, c *hub.Client, name, repo, ref, snapshot string, local bool) (ImportResult, error) {
	if ref == "" {
		ref = "main"
	}
	r := ImportResult{Name: name, Repo: repo, Ref: ref, Snapshot: snapshot, Token: randomID()}
	if strings.Count(name, "/") > 1 || !safePath(name) || !safePath(repo) || !hub.ValidRepo(repo) || strings.Count(repo, "/") != 1 || !safePath(ref) || snapshot != "" && (!isHash(snapshot, 40) || !strings.HasPrefix(name, "models--")) {
		return r, ErrConflict
	}
	b := &q.inbox
	if !b.search.TryLock() {
		return r, ErrState
	}
	defer b.search.Unlock()
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return r, ErrState
	}
	q.planners.Add(1)
	q.mu.Unlock()
	defer q.planners.Done()
	if !local && time.Now().Before(b.budget.until) {
		return r, &hub.HTTPError{Status: 429}
	}
	if q.sourceBusy(name) {
		return r, ErrAdoptionPending
	}
	base := "_import/" + name
	if snapshot != "" {
		base += "/snapshots/" + snapshot
	}
	if e := q.lib.check(); e != nil {
		return r, e
	}
	if strings.HasPrefix(name, "models--") && snapshot == "" {
		return r, ErrConflict
	}
	if e := q.collect(ctx, &r, base, ""); e != nil {
		return r, e
	}
	if snapshot != "" {
		var err error
		r.cleanup, err = q.reviewCache(r)
		if err != nil {
			return r, err
		}
	}
	if len(r.Files) == 0 {
		return r, ErrConflict
	}
	for _, f := range r.Files {
		r.Unmatched = append(r.Unmatched, f.Path)
	}
	b.Lock()
	limit := b.list.Depth
	b.Unlock()
	if !local {
		if c == nil {
			return r, ErrState
		}
		b.budget.transport = c.Transport()
		e := c.WithTransport(&b.budget).History(ctx, repo, ref, limit, r.match)
		if errors.Is(e, errExhausted) {
			return r, &hub.HTTPError{Status: 429}
		}
		var status *hub.HTTPError
		if errors.As(e, &status) && status.Status == 429 {
			delay, _ := retryDelay(e, 0)
			if delay < time.Second {
				delay = time.Minute
			}
			b.budget.until = time.Now().Add(delay)
		}
		if e != nil && !(errors.As(e, &status) && status.Status == 404) {
			return r, e
		}
	}
	b.Lock()
	defer b.Unlock()
	if len(b.list.Results) >= 100 {
		clear(b.list.Results)
	}
	b.list.Results[name] = r
	return r, nil
}
