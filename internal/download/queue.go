package download

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"golang.org/x/sys/unix"
)

const DefaultMargin = 1 << 30
const DefaultRetryWindow = time.Hour
const checkpointInterval = 64 << 20

var (
	ErrPublishing   = errors.New("publication has begun and cannot be canceled")
	ErrState        = errors.New("invalid job transition")
	errPause        = errors.New("pause requested")
	errCancel       = errors.New("cancel requested")
	errShutdown     = errors.New("queue closed")
	errRetryExpired = errors.New("automatic retry window expired")
)

type Options struct {
	Token       string
	Margin      int64         // zero selects DefaultMargin
	RetryWindow time.Duration // zero selects DefaultRetryWindow
}

type Space struct {
	Available uint64
	Reserved  uint64
	Remaining uint64
	Margin    uint64
}

type entry struct {
	Job
	stop     context.CancelCauseFunc
	done     chan struct{}
	progress []int64
}

// Queue serializes checkpoint and reservation changes, never network reads.
// A single queue owns a library. Close it before closing the library or store.
type Queue struct {
	mu          sync.Mutex
	jobs        map[string]*entry
	lib         *Library
	store       Store
	margin      uint64
	closed      bool
	slots       chan struct{}
	source      source
	interval    int64
	free        func() (uint64, error)
	rename      func(int, string, int, string, uint) error
	syncPart    func(*os.File, *os.File) error
	cooldown    time.Time
	retryWindow time.Duration
}

// NewQueue restores interrupted transfers. Failed, paused and blocked jobs
// need explicit Resume. A publishing intent always recovers forward.
func NewQueue(lib *Library, store Store, options Options) (*Queue, error) {
	if files, ok := store.(*FileStore); ok {
		// Never put checkpoints on the library or container root mount.
		data, err := describe(files.dir)
		if err != nil {
			return nil, err
		}
		var root unix.Statx_t
		if err = unix.Statx(unix.AT_FDCWD, "/", 0, unix.STATX_MNT_ID, &root); err != nil {
			return nil, err
		}
		if data.ID == root.Mnt_id || data.ID == lib.mount.ID || data.Device == lib.mount.Device {
			return nil, errors.New("checkpoints require a separate appdata mount")
		}
	}
	return newQueue(lib, store, options, newSource(options.Token))
}

func newQueue(lib *Library, store Store, options Options, src source) (*Queue, error) {
	if options.RetryWindow < 0 {
		return nil, errors.New("negative retry window")
	}
	if options.RetryWindow == 0 {
		options.RetryWindow = DefaultRetryWindow
	}
	if options.Margin < 0 {
		return nil, errors.New("negative margin")
	}
	if options.Margin == 0 {
		options.Margin = DefaultMargin
	}
	if err := lib.check(); err != nil {
		return nil, err
	}
	q := &Queue{
		lib: lib, store: store, margin: uint64(options.Margin), jobs: map[string]*entry{},
		slots: make(chan struct{}, 2), source: src, interval: checkpointInterval,
		rename: unix.Renameat2, syncPart: syncEntry, retryWindow: options.RetryWindow,
	}
	q.free = func() (uint64, error) {
		m, err := describe(lib.dir)
		return m.Available, err
	}
	jobs, err := store.Load()
	if err != nil {
		return nil, err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, j := range jobs {
		if err := validateJob(j, lib.id); err != nil {
			return nil, err
		}
		if q.jobs[j.ID] != nil {
			return nil, ErrConflict
		}
		e := &entry{Job: j}
		if err := q.unique(e); err != nil {
			return nil, err
		}
		q.jobs[j.ID] = e
		if j.RateLimitUntil.After(q.cooldown) {
			q.cooldown = j.RateLimitUntil
		}
	}
	for _, e := range q.jobs {
		switch e.State {
		case Queued, Transferring, WaitingRetry:
			if _, err := q.space(e); err != nil {
				e.State = blocked(err)
				e.Problem = err.Error()
				if err = q.store.Save(e.Job); err != nil {
					return nil, err
				}
			}
		}
	}
	for _, e := range q.jobs {
		switch e.State {
		case Queued, Transferring, WaitingRetry, Publishing, Canceling:
			q.start(e)
		}
	}
	return q, nil
}

func validateJob(j Job, library string) error {
	if !validID(j.ID) || j.Library != library {
		return ErrStorage
	}
	switch j.State {
	case Queued, Transferring, WaitingRetry, Paused, WaitingStorage, WaitingSpace, Failed, Publishing, Recovery, Canceling, Canceled, Complete:
	default:
		return ErrState
	}
	s := hub.Selection{Revision: j.Revision}
	for _, it := range j.Items {
		s.Files = append(s.Files, it.File)
	}
	items, err := plan(s)
	if err != nil {
		return err
	}
	for i, it := range j.Items {
		if it.Destination != items[i].Destination || it.Offset < 0 || it.Offset > it.File.Size ||
			(it.Offset > 0 && it.Owner.Inode == 0) || it.Published && it.Offset != it.File.Size {
			return ErrConflict
		}
	}
	return nil
}

func (q *Queue) unique(e *entry) error {
	if e.State == Complete || e.State == Canceled {
		return nil
	}
	for _, other := range q.jobs {
		if other.State != Complete && other.State != Canceled && folded(modelDir(e.Revision)) == folded(modelDir(other.Revision)) {
			return fmt.Errorf("%w: another job owns this model folder", ErrConflict)
		}
	}
	return nil
}

func remaining(e *entry) uint64 {
	var n uint64
	for _, it := range e.Items {
		n += uint64(it.File.Size - it.Offset)
	}
	return n
}

// space is called under q.mu. Until the next durable checkpoint the accounting
// deliberately over-reserves buffered writes already reflected in statfs.
func (q *Queue) space(e *entry) (Space, error) {
	s := Space{Margin: q.margin, Remaining: remaining(e)}
	if err := q.lib.check(); err != nil {
		return s, err
	}
	var err error
	if s.Available, err = q.free(); err != nil {
		return s, err
	}
	for _, other := range q.jobs {
		if other == e {
			continue
		}
		switch other.State {
		case Queued, Transferring, WaitingRetry:
			n := remaining(other)
			if n > ^uint64(0)-s.Reserved {
				return s, unix.ENOSPC
			}
			s.Reserved += n
		}
	}
	if s.Available < s.Margin || s.Available-s.Margin < s.Reserved || s.Available-s.Margin-s.Reserved < s.Remaining {
		return s, unix.ENOSPC
	}
	return s, nil
}

func (q *Queue) Preflight(selection hub.Selection) (Space, error) {
	items, err := plan(selection)
	if err != nil {
		return Space{}, err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	e := &entry{Job: Job{Items: items, Revision: selection.Revision}}
	if err = q.unique(e); err != nil {
		return Space{}, err
	}
	return q.space(e)
}

func (q *Queue) Enqueue(selection hub.Selection) (string, error) {
	items, err := plan(selection)
	if err != nil {
		return "", err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return "", errShutdown
	}
	selection.Revision.Tags = slices.Clone(selection.Revision.Tags)
	e := &entry{Job: Job{ID: randomID(), Library: q.lib.id, Revision: selection.Revision, Items: items, State: Queued}}
	if err = q.unique(e); err != nil {
		return "", err
	}
	if _, err = q.space(e); err != nil {
		return "", err
	}
	if err = q.store.Save(e.Job); err != nil {
		return "", err
	}
	q.jobs[e.ID] = e
	q.start(e)
	return e.ID, nil
}

// Jobs returns detached checkpoints and live received byte counts, including
// the current unsynced batch. Only Item.Offset is a restart point.
type Status struct {
	Job
	Received int64
}

func (q *Queue) Jobs() []Status {
	q.mu.Lock()
	defer q.mu.Unlock()
	var result []Status
	for _, e := range q.jobs {
		s := Status{Job: e.Job}
		s.Items = slices.Clone(e.Items)
		s.Revision.Tags = slices.Clone(e.Revision.Tags)
		for i, it := range e.Items {
			if e.progress != nil {
				s.Received += e.progress[i]
			} else {
				s.Received += it.Offset
			}
		}
		result = append(result, s)
	}
	return result
}

func (q *Queue) Wait(ctx context.Context, id string) (Job, error) {
	q.mu.Lock()
	e := q.jobs[id]
	if e == nil {
		q.mu.Unlock()
		return Job{}, ErrState
	}
	done := e.done
	q.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return Job{}, ctx.Err()
		}
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	j := e.Job
	j.Items = slices.Clone(j.Items)
	j.Revision.Tags = slices.Clone(j.Revision.Tags)
	return j, nil
}

func (q *Queue) Resume(id string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	e := q.jobs[id]
	if q.closed || e == nil || e.stop != nil || e.State == Canceled || e.State == Complete {
		return ErrState
	}
	if err := q.lib.check(); err != nil {
		return err
	}
	next := Queued
	switch e.State {
	case Recovery, Publishing:
		next = Publishing
	case Canceling:
		next = Canceling
	default:
		if _, err := q.space(e); err != nil {
			return err
		}
	}
	e.Attempts = 0
	e.RetryAt = time.Time{}
	e.RetryUntil = time.Time{}
	if err := q.transition(e, next, nil); err != nil {
		return err
	}
	q.start(e)
	return nil
}

func (q *Queue) Pause(id string) error  { return q.interrupt(id, errPause) }
func (q *Queue) Cancel(id string) error { return q.interrupt(id, errCancel) }

func (q *Queue) interrupt(id string, cause error) error {
	q.mu.Lock()
	e := q.jobs[id]
	if q.closed || e == nil || e.State == Complete || e.State == Canceled {
		q.mu.Unlock()
		return ErrState
	}
	if e.State == Publishing || e.State == Recovery {
		q.mu.Unlock()
		return ErrPublishing
	}
	want := Paused
	if cause == errCancel {
		want = Canceling
	}
	if e.State == Canceling && want == Paused {
		q.mu.Unlock()
		return ErrState
	}
	// Persist intent before interrupting a response body. Checkpoints written
	// as the workers stop retain that intent across a process crash.
	if err := q.transition(e, want, nil); err != nil {
		q.mu.Unlock()
		return err
	}
	if e.stop != nil {
		e.stop(cause)
	} else if want == Canceling {
		q.start(e)
	}
	done := e.done
	q.mu.Unlock()
	if done != nil {
		<-done
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if e.Problem != "" {
		return errors.New(e.Problem)
	}
	return nil
}

func (q *Queue) Close() {
	q.mu.Lock()
	q.closed = true
	var wait []chan struct{}
	for _, e := range q.jobs {
		if e.stop != nil {
			if e.State != Publishing {
				e.stop(errShutdown)
			}
			wait = append(wait, e.done)
		}
	}
	q.mu.Unlock()
	for _, done := range wait {
		<-done
	}
}

func (q *Queue) transition(e *entry, state State, problem error) error {
	j := e.Job
	j.State, j.Problem = state, ""
	if problem != nil {
		j.Problem = problem.Error()
	}
	if err := q.store.Save(j); err != nil {
		return err
	}
	e.State, e.Problem = j.State, j.Problem
	return nil
}

func (q *Queue) start(e *entry) {
	ctx, stop := context.WithCancelCause(context.Background())
	e.stop, e.done = stop, make(chan struct{})
	e.progress = make([]int64, len(e.Items))
	for i, it := range e.Items {
		e.progress[i] = it.Offset
	}
	go q.run(ctx, e)
}

func blocked(err error) State {
	switch {
	case errors.Is(err, ErrStorage):
		return WaitingStorage
	case errors.Is(err, unix.ENOSPC), errors.Is(err, unix.EDQUOT):
		return WaitingSpace
	case errors.Is(err, ErrRange):
		return Paused
	}
	return Failed
}

func (q *Queue) run(ctx context.Context, e *entry) {
	err := q.execute(ctx, e)
	q.mu.Lock()
	defer q.mu.Unlock()
	defer close(e.done)
	e.stop(nil)
	e.stop = nil
	e.progress = nil
	state := Complete
	switch e.State {
	case Canceling:
		err = q.cleanup(e)
		state = Canceled
		if err != nil {
			state = Canceling
		}
	case Paused:
		state = Paused
		if errors.Is(err, context.Canceled) || errors.Is(err, errPause) {
			err = nil
		}
	case Publishing:
		if err != nil {
			state = Recovery
		}
	default:
		if errors.Is(context.Cause(ctx), errShutdown) {
			state, err = Queued, nil
			if time.Until(e.RetryAt) > 0 {
				state = WaitingRetry
			}
		} else if err != nil {
			state = blocked(err)
		}
	}
	if saveErr := q.transition(e, state, err); saveErr != nil {
		if state == Complete || state == Recovery {
			state = Recovery
		} else if e.State != Canceling {
			state = Failed
		} else {
			state = Canceling
		}
		e.State, e.Problem = state, saveErr.Error()
	}
}

// The budget limits scheduling, not the duration of a healthy transfer.
// If the server asks us to wait past the deadline, expire without retrying early.
func waitForRetry(ctx context.Context, next, until time.Time) error {
	if !until.IsZero() && next.After(until) {
		next = until
	}
	if delay := time.Until(next); delay > 0 {
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(delay):
		}
	}
	if !until.IsZero() && !time.Now().Before(until) {
		return errRetryExpired
	}
	return nil
}

// Called with q.mu held. Retain the original deadline across every retry.
func (q *Queue) scheduleRetry(e *entry, failure error) error {
	delay, retry := retryDelay(failure, e.Attempts)
	if !retry {
		return failure
	}
	now := time.Now()
	if e.RetryUntil.IsZero() {
		e.RetryUntil = now.Add(q.retryWindow)
	}
	next := now.Add(delay)
	var status *hub.HTTPError
	if errors.As(failure, &status) && status.Status == 429 && next.After(q.cooldown) {
		e.RateLimitUntil = next
		q.cooldown = next
	}
	if !now.Before(e.RetryUntil) {
		return fmt.Errorf("%w: %v", errRetryExpired, failure)
	}
	e.Attempts++
	e.RetryAt = next
	return q.transition(e, WaitingRetry, failure)
}

func (q *Queue) execute(ctx context.Context, e *entry) error {
	for {
		q.mu.Lock()
		state, next, until, reason := e.State, e.RetryAt, e.RetryUntil, e.Problem
		q.mu.Unlock()
		if state == Canceling || state == Paused {
			return nil
		}
		if state == Publishing {
			return q.publish(e)
		}
		if err := waitForRetry(ctx, next, until); err != nil {
			if errors.Is(err, errRetryExpired) && reason != "" {
				return fmt.Errorf("%w: %s", err, reason)
			}
			return err
		}
		q.mu.Lock()
		if ctx.Err() != nil {
			q.mu.Unlock()
			return ctx.Err()
		}
		err := q.transition(e, Transferring, nil)
		q.mu.Unlock()
		if err != nil {
			return err
		}
		err = q.transfer(ctx, e)
		q.mu.Lock()
		if ctx.Err() != nil {
			q.mu.Unlock()
			return err
		}
		if err == nil {
			err = q.transition(e, Publishing, nil)
			q.mu.Unlock()
			if err != nil {
				return err
			}
			return q.publish(e)
		}
		err = q.scheduleRetry(e, err)
		q.mu.Unlock()
		if err != nil {
			return err
		}
	}
}

// Files within a model stage together. All jobs share two stream slots.
func (q *Queue) transfer(ctx context.Context, e *entry) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	var wg sync.WaitGroup
	for i := range e.Items {
		select {
		case <-ctx.Done():
			wg.Wait()
			return context.Cause(ctx)
		case q.slots <- struct{}{}:
		}
		wg.Go(func() {
			defer func() { <-q.slots }()
			if err := q.file(ctx, e, i); err != nil {
				stop(err)
			}
		})
	}
	wg.Wait()
	return context.Cause(ctx)
}

func (q *Queue) cleanup(e *entry) error {
	for i, it := range e.Items {
		if it.Published || it.Owner.Inode == 0 {
			continue
		}
		if err := q.remove(e.ID, i, it); err != nil {
			return err
		}
	}
	return nil
}

func (q *Queue) remove(id string, i int, it Item) error {
	dir, err := q.lib.parent(it.Destination, false)
	if err != nil {
		return err
	}
	defer dir.Close()
	name := partName(id, i)
	f, err := owned(dir, name, it.Owner, unix.O_PATH)
	if errors.Is(err, os.ErrNotExist) {
		return dir.Sync()
	}
	if err != nil {
		return err
	}
	defer f.Close()
	if err = q.lib.check(); err != nil {
		return err
	}
	if err = unix.Unlinkat(int(dir.Fd()), name, 0); err != nil {
		return err
	}
	return dir.Sync()
}
