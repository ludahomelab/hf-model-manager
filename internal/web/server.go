// Package web serves the embedded browser UI. Its same-origin JSON handlers
// are private to the UI, independent of the authenticated REST API.
package web

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ludahomelab/hf-model-manager/internal/download"
	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"golang.org/x/sys/unix"
)

//go:embed assets/*
var assets embed.FS

var shell = template.Must(template.ParseFS(assets, "assets/index.html"))

type server struct {
	auth     *browserAuth
	startup  startup
	runtime  *download.Runtime
	hub      *hub.Client
	csrf     string
	analyses cache[hub.Analysis]
	plans    cache[review]
	swaps    cache[approval]
	deletes  cache[deleteTicket]
	restores cache[restoreTicket]
	swapMu   sync.Mutex
}

// Keep immutable, short-lived approvals in memory. Dry runs never write
// to either pool. Evict on insert instead of running a cleanup timer.
type ticket[T any] struct {
	id    string
	until time.Time
	value T
}
type cache[T any] struct {
	mu      sync.Mutex
	entries []ticket[T]
}

func (c *cache[T]) put(v T) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	for len(c.entries) >= 12 || len(c.entries) > 0 && time.Now().After(c.entries[0].until) {
		c.entries[0] = ticket[T]{}
		c.entries = c.entries[1:]
	}
	id := rand.Text()
	c.entries = append(c.entries, ticket[T]{id, time.Now().Add(30 * time.Minute), v})
	return id
}
func (c *cache[T]) get(id string, consume bool) (T, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, t := range c.entries {
		if t.id == id && time.Now().Before(t.until) {
			if consume {
				c.entries[i] = ticket[T]{}
			}
			return t.value, nil
		}
	}
	var zero T
	return zero, errExpired
}

var (
	errSwap     = errors.New("swap interrupted")
	errSettings = errors.New("invalid settings")
	errExpired  = errors.New("review expired")
	errInput    = errors.New("invalid request")
)

func New(runtime *download.Runtime, allowedHosts string) (http.Handler, error) {
	return NewServer(runtime, allowedHosts, "", 18473)
}

func NewServer(runtime *download.Runtime, allowedHosts, bind string, port int) (http.Handler, error) {
	names, err := parseHosts(allowedHosts)
	if err != nil {
		return nil, err
	}
	s := &server{runtime: runtime, hub: runtime.Hub(), auth: newBrowserAuth(), startup: startupInfo(runtime, allowedHosts, bind, port), csrf: rand.Text()}
	mux := http.NewServeMux()
	static, _ := fs.Sub(assets, "assets")
	files := http.FileServerFS(static)
	for _, name := range []string{"imports.js", "app.js", "delete.js", "settings.js", "recovery.js", "theme.js", "updates.js", "model.js", "ui.js", "style.css", "logo.svg"} {
		mux.Handle("GET /"+name, files)
	}
	for _, path := range []string{"/{$}", "/search", "/model", "/downloads", "/imports", "/library", "/updates", "/recovery", "/restore", "/notifications", "/settings"} {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			a := s.runtime.Access()
			prefs := download.Preferences{Theme: "auto"}
			if a != nil {
				prefs = a.Preferences()
			}
			_ = shell.Execute(w, struct {
				download.Preferences
				CSRF   string
				Locked bool
			}{prefs, s.csrf, prefs.PasswordSet && s.auth.current(r, a) == nil})
		})
	}
	mux.HandleFunc("POST /ui/login", s.password)
	mux.HandleFunc("POST /ui/logout", s.logout)
	mux.HandleFunc("POST /ui/password", s.password)
	mux.HandleFunc("GET /ui/settings", respond(s.settings))
	mux.HandleFunc("POST /ui/settings", respond(s.settings))
	mux.HandleFunc("POST /ui/token", respond(s.token))
	mux.HandleFunc("POST /ui/keys", respond(s.keys))
	mux.HandleFunc("GET /ui/recovery", respond(s.recovery))
	mux.HandleFunc("POST /ui/verify", respond(s.verify))
	mux.HandleFunc("GET /ui/verification", s.verifyEvents)
	mux.HandleFunc("POST /ui/repair", respond(s.repair))
	mux.HandleFunc("GET /ui/restore", respond(s.restorePreview))
	mux.HandleFunc("POST /ui/restore", respond(s.restore))
	mux.HandleFunc("GET /ui/notifications", respond(s.notifications))
	mux.HandleFunc("POST /ui/notifications", respond(s.notifications))
	mux.HandleFunc("GET /ui/updates", respond(s.updates))
	mux.HandleFunc("POST /ui/schedule", respond(s.schedule))
	mux.HandleFunc("POST /ui/check", respond(s.check))
	mux.HandleFunc("POST /ui/update", respond(s.updateAction))
	mux.HandleFunc("POST /ui/delete/preview", respond(s.previewDelete))
	mux.HandleFunc("POST /ui/delete", respond(s.deleteModel))
	mux.HandleFunc("POST /ui/swap", respond(s.swap))
	mux.HandleFunc("GET /ui/state", respond(s.state))
	mux.HandleFunc("POST /ui/connect", respond(s.connect))
	mux.HandleFunc("POST /ui/confirm", respond(s.confirm))
	mux.HandleFunc("GET /ui/search", respond(s.search))
	mux.HandleFunc("GET /ui/model", respond(s.model))
	mux.HandleFunc("GET /ui/card", respond(s.card))
	mux.HandleFunc("POST /ui/plan", respond(s.plan))
	mux.HandleFunc("POST /ui/download", respond(s.enqueue))
	mux.HandleFunc("GET /ui/library", respond(s.library))
	mux.HandleFunc("GET /ui/imports", respond(s.imports))
	mux.HandleFunc("POST /ui/imports/scan", respond(s.scanImports))
	mux.HandleFunc("POST /ui/imports/identify", respond(s.identify))
	mux.HandleFunc("POST /ui/imports/adopt", respond(s.adoptImport))
	mux.HandleFunc("POST /ui/imports/recover", respond(s.recoverImport))
	mux.HandleFunc("POST /ui/imports/configure", respond(s.configureImports))
	mux.HandleFunc("POST /ui/models/local", respond(s.acceptLocal))
	mux.HandleFunc("GET /ui/jobs", respond(s.jobs))
	mux.HandleFunc("POST /ui/control", respond(s.control))
	mux.HandleFunc("GET /ui/events", s.events)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'self'; object-src 'none'")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "no-store")
		api := strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/api"
		if !names.allows(r.Host) {
			const message = "This address is not allowed. Open HF Model Manager using localhost, a server IP address or a hostname listed in -allowed-hosts."
			if api {
				apiWriter{w}.problem(http.StatusForbidden, message)
			} else {
				http.Error(w, message, http.StatusForbidden)
			}
			return
		}
		if api {
			s.rest(w, r)
			return
		}
		if r.Method == http.MethodPost {
			origin := r.Header.Get("Origin")
			kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if (origin != "http://"+r.Host && origin != "https://"+r.Host) || r.Header.Get("X-HFMM-CSRF") != s.csrf || kind != "application/json" || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
				problem(w, 403, "This request did not come from this page. Reload the page and try again.")
				return
			}
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		}
		if strings.HasPrefix(r.URL.Path, "/ui/") {
			if r.Header.Get("Authorization") != "" {
				problem(w, 403, "Sign in through the browser.")
				return
			}
			access := s.runtime.Access()
			if access == nil && r.URL.Path != "/ui/connect" {
				failure(w, download.ErrStorage)
				return
			}
			if access != nil && r.URL.Path != "/ui/login" {
				session := s.auth.current(r, access)
				if session == nil {
					w.Header().Set("X-HFMM-Login", "required")
					problem(w, 401, "Sign in to continue.")
					return
				}
				if r.URL.Path == "/ui/events" || r.URL.Path == "/ui/verification" {
					ctx, cancel := context.WithCancel(r.Context())
					stop := context.AfterFunc(session, cancel)
					defer stop()
					defer cancel()
					r = r.WithContext(ctx)
				}
			}
		}
		mux.ServeHTTP(w, r)
	}), nil
}

func read[T any](r *http.Request, v *T) error {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(&v) != nil || v == nil || d.Decode(new(any)) != io.EOF {
		return errInput
	}
	return nil
}

func respond(f func(*http.Request) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := f(r)
		if err != nil {
			failure(w, err)
			return
		}
		writeJSON(w, v)
	}
}

func problem(w http.ResponseWriter, status int, msg string) {
	if api, ok := w.(apiWriter); ok {
		api.problem(status, msg)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}

func failure(w http.ResponseWriter, err error) {
	var upstream *hub.HTTPError
	switch {
	case errors.Is(err, download.ErrStorage):
		problem(w, 503, "Storage is unavailable. Check that /models and /data are separate mounts on different devices and that the library marker is intact. Then retry storage.")
	case errors.Is(err, download.ErrRollbackLocation):
		problem(w, 409, "Rollback paused. Keep clients closed. Check both listed paths and restore the original upload directory and file inode. Move unrelated files aside without deleting them, then retry rollback.")
	case errors.Is(err, download.ErrAdoptionPending):
		problem(w, 409, "Import interrupted. Open Library → Scan imports to review the reserved paths. Keep clients closed.")
	case errors.Is(err, download.ErrUploadOwner):
		problem(w, 409, "Map SMB uploads to the manager account, then identify again. The manager cannot take ownership of this file.")
	case errors.Is(err, download.ErrQuarantineConflict):
		problem(w, 409, "Cleanup stopped. Keep clients closed. Inspect the original path and hidden .hfmm-*.remove file on the server. Back up both before resolving the conflict.")
	case errors.Is(err, download.ErrQuarantineRestored):
		problem(w, 409, "A changed file was restored to its original path. Keep clients closed and back up the file before checking it against the installed model.")
	case errors.Is(err, download.ErrDeleteChanged):
		problem(w, 409, "The model or its files changed. Refresh Library and check the files and manifest before trying again.")
	case errors.Is(err, download.ErrDeleteInterrupted):
		problem(w, 409, "Deletion was interrupted. Keep clients closed, check storage and resume deletion in Library.")
	case errors.Is(err, download.ErrDeleteJob):
		problem(w, 409, "Cancel the unfinished job in Downloads or let it finish before deleting this model.")
	case errors.Is(err, download.ErrDeleteStage):
		problem(w, 409, "Discard the staged files or finish the swap in Updates first.")
	case errors.Is(err, download.ErrDeleteSwap):
		problem(w, 409, "Finish or roll back the interrupted swap in Updates first.")
	case errors.Is(err, download.ErrDeleteBusy):
		problem(w, 409, "Wait for verification, publication or other work on this model to finish, then try again.")
	case errors.Is(err, errSwap):
		problem(w, 409, "Swap interrupted. Keep clients closed and review Updates in the web UI.")
	case errors.Is(err, download.ErrToken):
		problem(w, 400, "Hugging Face could not verify this token. Check it in your account and try again.")
	case errors.Is(err, errSettings):
		problem(w, 400, "Check the settings and try again. Keys need a name and only Manage keys can allow swaps or deletion.")
	case errors.Is(err, download.ErrDestination):
		problem(w, 400, "Check the server, topic and webhook URL. Use HTTPS for public destinations. HTTP requires a private or link-local IP address or a name ending in .local, .lan or .home.arpa.")
	case errors.Is(err, download.ErrDelivery):
		problem(w, 502, "Delivery failed. Check the address and permissions. For HTTP, make sure the name resolves to a LAN address. For HTTPS, check the certificate. Then try again.")
	case errors.Is(err, unix.EXDEV):
		problem(w, 409, "Imports must be on the models filesystem. Cross-device moves are disabled.")
	case errors.Is(err, download.ErrImportChanged):
		problem(w, 409, "The import changed. Close all writers and identify the files again.")
	case errors.Is(err, download.ErrConflict):
		problem(w, 409, "This plan conflicts with existing files or a download. To extend an installed model, open Library and choose Add files. Otherwise check Downloads and review again.")
	case errors.Is(err, download.ErrPublishing):
		problem(w, 409, "Publication has started. Wait for it to finish before changing this model.")
	case errors.Is(err, download.ErrState), errors.Is(err, errExpired):
		problem(w, 409, "This page is out of date. Refresh it and review your selection again.")
	case errors.Is(err, unix.ENOSPC), errors.Is(err, unix.EDQUOT):
		problem(w, 507, "There is not enough free space. Free up storage or choose fewer files and review again.")
	case errors.Is(err, errInput):
		problem(w, 400, "Check the model name, revision and file choices. Select at least one available file.")
	case errors.As(err, &upstream):
		switch upstream.Status {
		case 401, 403:
			problem(w, upstream.Status, "This model requires access. Test your token in Settings and check the access terms on Hugging Face.")
		case 404:
			problem(w, 404, "The model, revision or card was not found. Check its name or try another revision.")
		case 429:
			problem(w, 429, "Hugging Face is limiting requests. Wait a few minutes before trying again.")
		default:
			problem(w, 502, "Hugging Face is unavailable. Check your connection and try again.")
		}
	default:
		problem(w, 500, "The request could not finish. Check your connection and storage permissions, then try again.")
	}
}

func (s *server) state(*http.Request) (any, error) {
	info, q, _, err := s.runtime.Session()
	if err != nil {
		return nil, download.ErrStorage
	}
	if q == nil {
		return info, nil
	}
	t, err := s.runtime.Tracker()
	if err != nil {
		return nil, err
	}
	d, err := q.Dashboard(t.Status().ReminderDays)
	return struct {
		download.Setup
		Dashboard download.Dashboard
	}{info, d}, err
}
func (s *server) connect(r *http.Request) (any, error) {
	if err := s.runtime.Connect(); err != nil {
		return nil, download.ErrStorage
	}
	return nil, nil
}
func (s *server) confirm(r *http.Request) (any, error) {
	var in struct {
		Action, Confirmation string
		Verify               bool
	}
	if err := read(r, &in); err != nil {
		return nil, err
	}
	return s.runtime.Confirm(in.Action, in.Confirmation, in.Verify)
}
func (s *server) active() (*download.Queue, *download.Catalog, error) {
	_, q, c, err := s.runtime.Session()
	if err != nil || q == nil {
		return nil, nil, download.ErrStorage
	}
	return q, c, nil
}
func (s *server) library(*http.Request) (any, error) {
	info, q, c, err := s.runtime.Session()
	if err != nil || q == nil {
		return nil, download.ErrStorage
	}
	models, err := c.Models()
	models = slices.DeleteFunc(models, func(m download.Manifest) bool { return m.Library != info.LibraryID })
	return struct {
		Models   []download.Manifest
		Mount    download.Mount
		Deleting []string
	}{models, info.Mount, q.Deleting()}, err
}

func (s *server) search(r *http.Request) (any, error) {
	q := r.URL.Query()
	format := q.Get("format")
	switch format {
	case "", "all", "gguf", "mlx", "safetensors":
	default:
		return nil, errInput
	}
	name := strings.TrimSpace(q.Get("q"))
	if len(name) > 512 || len(q.Get("cursor")) > 8192 {
		return nil, errInput
	}
	return s.hub.Search(r.Context(), name, format, q.Get("cursor"))
}

type modelPage struct {
	ID              string
	Analysis        hub.Analysis
	Refs            hub.Refs
	Installed       *download.Manifest
	InstalledFolder string
	Parameters      int64
	Targets         []string
}

func (s *server) model(r *http.Request) (any, error) {
	queue, c, err := s.active()
	if err != nil {
		return nil, err
	}
	q := r.URL.Query()
	var page modelPage
	var rev hub.Revision
	if folder := q.Get("folder"); folder != "" {
		page.Installed, err = c.Installed(folder)
		if err != nil {
			return nil, err
		}
		if page.Installed == nil {
			return nil, errExpired
		}
		// Keep both the original ref (folder identity) and installed SHA.
		// In particular, never resolve the current branch head for an add.
		rev = page.Installed.Revision
	} else {
		ref := q.Get("ref")
		if ref == "" {
			ref = "main"
		}
		if len(ref) > 512 || ref == "." || ref == ".." || len(q.Get("repo")) > 512 || !hub.ValidRepo(q.Get("repo")) {
			return nil, errInput
		}
		page.Refs, err = s.hub.Refs(r.Context(), q.Get("repo"))
		if err != nil {
			return nil, err
		}
		rev, err = s.hub.Resolve(r.Context(), page.Refs.Repo, ref)
		if err != nil {
			return nil, err
		}
		if len(ref) >= 7 && strings.HasPrefix(rev.SHA, strings.ToLower(ref)) {
			rev.RefKind = "commit"
		}
		for _, branch := range page.Refs.Branches {
			if branch.Name == ref {
				rev.RefKind = "branch"
			}
		}
		for _, tag := range page.Refs.Tags {
			if tag.Name == ref {
				rev.RefKind = "tag"
			}
		}
	}
	page.InstalledFolder, err = queue.InstalledFolder(rev)
	if err != nil {
		return nil, err
	}
	a, err := s.hub.Analyze(r.Context(), rev)
	if err != nil {
		return nil, err
	}
	if a.Transformer != nil {
		page.Parameters = a.Transformer.Parameters
	}
	if a.LoRA != nil {
		page.Targets = a.LoRA.Targets
	}
	page.ID = s.analyses.put(a)
	page.Analysis = a
	return page, nil
}

func (s *server) card(r *http.Request) (any, error) {
	a, err := s.analyses.get(r.URL.Query().Get("id"), false)
	if err != nil {
		return nil, err
	}
	return s.hub.Card(r.Context(), a.Revision)
}

type review struct {
	queue     *download.Queue
	selection hub.Selection
	items     []download.Item
}

func (s *server) plan(r *http.Request) (any, error) {
	var in struct {
		ID             string
		Choices, Files []string
	}
	if err := read(r, &in); err != nil {
		return nil, err
	}
	a, err := s.analyses.get(in.ID, false)
	if err != nil {
		return nil, err
	}
	if len(in.Choices) > len(a.Choices) || len(in.Files) > len(a.Files) {
		return nil, errInput
	}
	selection, err := a.Select(in.Choices, in.Files)
	if err != nil {
		return nil, errInput
	}
	q, _, err := s.active()
	if err != nil {
		return nil, err
	}
	space, err := q.Preflight(selection)
	if err != nil && !errors.Is(err, unix.ENOSPC) {
		return nil, err
	}
	id := ""
	if err == nil {
		id = s.plans.put(review{q, selection, space.Items})
	}
	return struct {
		ID   string
		Fits bool
		download.Space
	}{id, err == nil, space}, nil
}

func (s *server) enqueue(r *http.Request) (any, error) {
	var in struct{ ID string }
	if err := read(r, &in); err != nil {
		return nil, err
	}
	v, err := s.plans.get(in.ID, true)
	if err != nil {
		return nil, err
	}
	q, _, err := s.active()
	if err != nil {
		return nil, err
	}
	if v.queue != q {
		return nil, errExpired
	}
	id, err := q.EnqueueReviewed(v.selection, v.items)
	return map[string]string{"ID": id}, err
}

type snapshot struct {
	Jobs   []download.Progress
	Active bool
}

func observe(q *download.Queue) (snapshot, <-chan struct{}) {
	jobs, next := q.Observe()
	v := snapshot{Jobs: jobs}
	for _, j := range jobs {
		if j.Running {
			v.Active = true
			break
		}
	}
	return v, next
}
func (s *server) jobs(*http.Request) (any, error) {
	q, _, err := s.active()
	if err != nil {
		return nil, err
	}
	v, _ := observe(q)
	return v, nil
}
func (s *server) control(r *http.Request) (any, error) {
	var in struct{ Action, ID string }
	if err := read(r, &in); err != nil {
		return nil, err
	}
	q, _, err := s.active()
	if err != nil {
		return nil, err
	}
	switch in.Action {
	case "pause":
		err = q.Pause(in.ID)
	case "resume":
		err = q.Resume(in.ID)
	case "cancel":
		err = q.Cancel(in.ID)
	default:
		return nil, errInput
	}
	if err != nil {
		return nil, err
	}
	v, _ := observe(q)
	return v, nil
}

func (s *server) events(w http.ResponseWriter, r *http.Request) {
	q, _, err := s.active()
	if err != nil {
		failure(w, err)
		return
	}
	stream(w, r, func() (any, bool, <-chan struct{}) {
		v, changed := observe(q)
		return v, v.Active, changed
	})
}

func stream(w http.ResponseWriter, r *http.Request, snapshot func() (any, bool, <-chan struct{})) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	for {
		v, active, next := snapshot()
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		_ = rc.SetWriteDeadline(time.Now().Add(15 * time.Second))
		if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil || rc.Flush() != nil {
			return
		}
		_ = rc.SetWriteDeadline(time.Time{})
		if !active {
			return
		}
		// Coalesce notifications to at most four snapshots a second.
		// There is no periodic wake-up while a transfer is stalled.
		select {
		case <-r.Context().Done():
			return
		case <-next:
		}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
}
