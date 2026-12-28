package download

import (
	"database/sql"
	"errors"
	"io"
	"os"
	"sync"
	"sync/atomic"

	"golang.org/x/sys/unix"
)

// Runtime owns one appdata catalog and a replaceable, guarded library
// session. A missing mount never causes creation of a fallback directory.
type Runtime struct {
	access       atomic.Pointer[Access]
	mu           sync.Mutex
	data, models string
	options      Options
	probe        inspector
	catalog      *Catalog
	tracker      *Tracker
	lib          *Library
	queue        *Queue
	preview      Setup
}

type Setup struct {
	Mount                           Mount
	LibraryID, Action, Confirmation string
	stamp                           markerStamp
}

func NewRuntime(data, models string, options Options) *Runtime {
	return &Runtime{data: data, models: models, options: options, probe: inspect}
}

// Connect runs on startup and explicit storage retries. Only a persisted
// pairing permits automatic opening. An unpaired marker needs adoption.
func (r *Runtime) Connect() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lib != nil {
		if r.lib.check() == nil {
			return nil
		}
		r.disconnect()
	}
	r.preview = Setup{}
	if r.catalog == nil {
		c, err := openCatalog(r.data, r.probe)
		if err != nil {
			return err
		}
		t, err := newTracker(c, r.options.Token)
		if err != nil {
			c.Close()
			return err
		}
		c.notifications = newNotifier(c)
		a, err := openAccess(c, r.options.Margin)
		if err != nil {
			c.notifications.close()
			c.Close()
			return err
		}
		r.access.Store(a)
		r.options.Margin = a.Preferences().Margin
		t.client = t.client.WithTransport(hubTransport{r, &t.budget})
		c.notifications.start()
		r.catalog, r.tracker = c, t
		t.start()
	}
	p, err := r.catalog.Pairing()
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	l, err := openLibrary(r.models, p.Library, r.probe)
	if err != nil {
		r.catalog.notifications.storage(true)
		if preview, previewErr := r.inspectSetup(); previewErr == nil && preview.Action == "replace" {
			return nil // wait for explicit confirmation of the new mount
		}
		return err
	}
	return r.start(l)
}

func (r *Runtime) start(l *Library) error {
	n := r.catalog.notifications
	l.onLost = func() { n.storage(true) }
	if err := r.catalog.separate(l.mount); err != nil {
		l.Close()
		return err
	}
	src := newSource(r.options.Token)
	src.client.Transport = hubTransport{r, src.client.Transport}
	q, err := newQueue(l, r.catalog, r.options, src)
	if err != nil {
		l.Close()
		return err
	}
	if err := q.startVerifier(); err != nil {
		q.Close()
		l.Close()
		return err
	}
	r.queue, r.lib = q, l
	r.catalog.notifications.storage(false)
	r.catalog.notifications.reschedule()
	return nil
}

func (r *Runtime) disconnect() {
	if r.queue != nil {
		r.queue.Close()
		r.lib.Close()
		r.queue, r.lib = nil, nil
	}
}

func (r *Runtime) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.disconnect()
	if r.catalog != nil {
		r.tracker.cancel()
		<-r.tracker.done
		r.tracker = nil
		a := r.access.Swap(nil)
		a.stop()
		<-a.done
		r.catalog.notifications.close()
		err := r.catalog.Close()
		r.catalog = nil
		return err
	}
	return nil
}

// Session returns either an active queue and live capacity, or a preview.
// The confirmation ID refers to server-held mount and marker identities.
func (r *Runtime) Session() (Setup, *Queue, *Catalog, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.catalog == nil {
		return Setup{}, nil, nil, ErrStorage
	}
	if r.lib != nil {
		if err := r.lib.check(); err != nil {
			return Setup{}, nil, nil, err
		}
		m, err := describe(r.lib.dir)
		if err != nil {
			return Setup{}, nil, nil, err
		}
		live := r.lib.mount
		live.Available, live.Capacity = m.Available, m.Capacity
		return Setup{Mount: live, LibraryID: r.lib.id}, r.queue, r.catalog, nil
	}
	s, err := r.inspectSetup()
	if err != nil {
		r.preview = Setup{}
		return Setup{}, nil, nil, err
	}
	if s.matches(r.preview) {
		s.Confirmation = r.preview.Confirmation
	} else {
		s.Confirmation = randomID()
	}
	r.preview = s
	return s, nil, nil, nil
}

func (s Setup) matches(other Setup) bool {
	return s.Action == other.Action && s.LibraryID == other.LibraryID && s.stamp == other.stamp && s.Mount.same(other.Mount)
}

func (r *Runtime) inspectSetup() (Setup, error) {
	dir, err := openDir(r.models)
	if err != nil {
		return Setup{}, err
	}
	defer dir.Close()
	m, err := r.probe(dir)
	if err != nil || r.catalog.separate(m) != nil {
		return Setup{}, ErrStorage
	}
	s := Setup{Mount: m, Action: "initialize"}
	pairing, pairErr := r.catalog.Pairing()
	if pairErr != nil && !errors.Is(pairErr, sql.ErrNoRows) {
		return Setup{}, pairErr
	}
	f, err := openRegular(dir, marker, unix.O_RDONLY)
	if errors.Is(err, os.ErrNotExist) {
		if pairErr == nil {
			// A missing marker in a populated folder is not a replacement.
			if _, err = dir.Readdirnames(1); !errors.Is(err, io.EOF) {
				return Setup{}, ErrStorage
			}
			s.Action, s.LibraryID = "replace", pairing.Library
		}
		return s, nil
	}
	if pairErr == nil {
		if f != nil {
			f.Close()
		}
		return Setup{}, ErrStorage
	}
	if err != nil {
		return Setup{}, ErrStorage
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 34))
	if err != nil || len(raw) != 33 || raw[32] != '\n' || !validID(string(raw[:32])) {
		return Setup{}, ErrStorage
	}
	s.Action, s.LibraryID = "adopt", string(raw[:32])
	s.stamp, err = validateRoot(r.models, m, r.probe, s.LibraryID)
	return s, err
}

func (r *Runtime) Confirm(action, confirmation string, verify bool) (RebuildReport, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var report RebuildReport
	old := r.preview
	if r.queue != nil || confirmation == "" || old.Confirmation != confirmation || old.Action != action {
		return report, ErrState
	}
	r.preview = Setup{}
	s, err := r.inspectSetup()
	if err != nil || !s.matches(old) {
		return report, ErrStorage
	}
	id := s.LibraryID
	if action == "replace" {
		id, err = r.catalog.replace(r.models, old.Mount, old.LibraryID, r.probe)
		if err != nil {
			return report, err
		}
	} else if action == "initialize" {
		id, err = r.catalog.initialize(r.models, old.Mount, r.probe)
		if err != nil {
			return report, err
		}
	}
	l, err := openLibrary(r.models, id, r.probe)
	if err != nil {
		return report, err
	}
	if !l.mount.same(old.Mount) || action == "adopt" && l.stamp != old.stamp {
		l.Close()
		return report, ErrStorage
	}
	if action == "adopt" {
		// Imported milestone 3 checkpoints already have a trusted library
		// ID and are reconciled by the queue, never by a manifest scan.
		jobs, err := r.catalog.Load()
		if err == nil && len(jobs) == 0 {
			report, err = r.catalog.Rebuild(l, verify)
		}
		if err != nil {
			l.Close()
			return report, err
		}
	}
	return report, r.start(l)
}

// UpdateQueue returns only in-memory state for the catalog-only Updates
// read path. Mutations still require a validated live Session.
func (r *Runtime) UpdateQueue() (*Queue, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.queue == nil {
		return nil, ErrStorage
	}
	return r.queue, nil
}

// Tracker is deliberately independent of Session. Even a manual check must
// not touch the mount, marker or filesystem statistics.
func (r *Runtime) Tracker() (*Tracker, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tracker == nil {
		return nil, ErrStorage
	}
	return r.tracker, nil
}

func (r *Runtime) Notifications() (*Notifier, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.catalog == nil {
		return nil, ErrStorage
	}
	return r.catalog.notifications, nil
}
