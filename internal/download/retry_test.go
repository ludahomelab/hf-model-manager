package download

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"golang.org/x/sys/unix"
)

// Use the real queue, checkpoint store and timers with a virtual clock and
// in-memory HTTP transport. No sleeps or network access outside the bubble.
func TestTwoMinuteOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := testLibrary(t)
		start := time.Now()
		retries := 0
		src := newSource("")
		src.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			res := &http.Response{Request: r, Header: make(http.Header), ContentLength: int64(len(data)), StatusCode: 200}
			if r.Header.Get("Range") == "" {
				if !time.Now().Equal(start) {
					t.Error("lost partial download")
				}
				res.Body = io.NopCloser(strings.NewReader(data[:6]))
				return res, nil
			}
			retries++
			if r.Header.Get("Range") != "bytes=6-" {
				t.Errorf("unexpected range: %s", r.Header.Get("Range"))
			}
			if time.Since(start) < 2*time.Minute {
				return nil, errors.New("offline")
			}
			res.StatusCode = 206
			res.Header.Set("Content-Range", "bytes 6-15/16")
			res.ContentLength = 10
			res.Body = io.NopCloser(strings.NewReader(data[6:]))
			return res, nil
		})
		q, err := newQueue(l, newStore(t, t.TempDir()), Options{}, src)
		if err != nil {
			t.Fatal(err)
		}
		defer q.Close()
		id := enqueue(t, q)
		j, err := q.Wait(t.Context(), id)
		elapsed := time.Since(start)
		if err != nil || j.State != Complete || retries <= 3 || j.Attempts != 0 || elapsed < 2*time.Minute || elapsed >= 4*time.Minute || !j.RetryUntil.IsZero() {
			t.Fatalf("after %v: %+v, %v", elapsed, j, err)
		}
		content(t, final(l), data)
	})
}

func TestRetryDeadlineSurvivesRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := testLibrary(t)
		store := newStore(t, t.TempDir())
		start := time.Now()
		calls := 0
		src := newSource("")
		src.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			calls++
			return &http.Response{Request: r, StatusCode: 503, Header: http.Header{"Retry-After": {"45"}}, Body: http.NoBody}, nil
		})
		opts := Options{RetryWindow: time.Minute}
		q, err := newQueue(l, store, opts, src)
		if err != nil {
			t.Fatal(err)
		}
		id := enqueue(t, q)
		synctest.Wait()
		time.Sleep(20 * time.Second)
		q.Close()
		q, err = newQueue(l, store, opts, src)
		if err != nil {
			t.Fatal(err)
		}
		defer q.Close()
		j, err := q.Wait(t.Context(), id)
		if err != nil || j.State != Failed || !strings.Contains(j.Problem, "expired") || time.Since(start) != time.Minute || calls != 2 {
			t.Fatalf("after %s, calls=%d: %+v, %v", time.Since(start), calls, j, err)
		}
		missing(t, final(l))
	})
}

func TestRetryPolicy(t *testing.T) {
	for _, err := range []error{errNetwork, io.ErrUnexpectedEOF, &hub.HTTPError{Status: 500}, &hub.HTTPError{Status: 429}} {
		for _, attempt := range []int{0, 1, 2, 6, 1000} {
			base := min(time.Second<<min(attempt, 6), time.Minute)
			delay, ok := retryDelay(err, attempt)
			if !ok || delay < base || delay >= 2*base {
				t.Errorf("attempt %d, %v: %v", attempt, err, delay)
			}
		}
	}
	for _, status := range []*hub.HTTPError{
		{Status: 429, RateLimit: "api;r=0;t=300"},
		{Status: 503, RetryAfter: "300"},
	} {
		if delay, ok := retryDelay(status, 100); !ok || delay != 5*time.Minute {
			t.Errorf("%v: %v", status, delay)
		}
	}
}

func TestRateLimitBeyondRetryWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		calls := 0
		src := newSource("")
		src.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			calls++
			return &http.Response{Request: r, StatusCode: 429, Header: http.Header{"Ratelimit": {"api;r=0;t=7200"}}, Body: http.NoBody}, nil
		})
		q, err := newQueue(testLibrary(t), newStore(t, t.TempDir()), Options{}, src)
		if err != nil {
			t.Fatal(err)
		}
		defer q.Close()
		j, err := q.Wait(t.Context(), enqueue(t, q))
		if err != nil || j.State != Failed || time.Since(start) != time.Hour || calls != 1 || !j.RateLimitUntil.Equal(start.Add(2*time.Hour)) {
			t.Fatalf("after %s, calls=%d: %+v, %v", time.Since(start), calls, j, err)
		}
	})
}

func TestDurableProgressRestartsRetryWindow(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		lib := testLibrary(t)
		store := newStore(t, t.TempDir())
		const window = 10 * time.Second
		start := time.Now()
		calls := 0
		src := newSource("")
		src.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
			calls++
			res := &http.Response{Request: r, Header: make(http.Header), ContentLength: int64(len(data)), StatusCode: 200}
			switch calls {
			case 1:
				res.StatusCode = 429
				res.Header.Set("Retry-After", "1")
				res.Body = http.NoBody
			case 2:
				// Checkpoint six bytes, then lose the connection after the original
				// window has expired, but before the stalled-stream timer fires.
				reader, writer := io.Pipe()
				time.AfterFunc(window, func() { writer.CloseWithError(errors.New("second outage")) })
				res.Body = io.NopCloser(io.MultiReader(strings.NewReader(data[:6]), reader))
			case 3:
				if r.Header.Get("Range") != "bytes=6-" {
					t.Errorf("wrong offset: %s", r.Header.Get("Range"))
				}
				res.StatusCode = http.StatusPartialContent
				res.Header.Set("Content-Range", "bytes 6-15/16")
				res.ContentLength = 10
				res.Body = io.NopCloser(strings.NewReader(data[6:]))
			default:
				return nil, errors.New("unexpected request")
			}
			return res, nil
		})
		q, err := newQueue(lib, store, Options{RetryWindow: window}, src)
		if err != nil {
			t.Fatal(err)
		}
		defer q.Close()
		q.interval = 4
		id := enqueue(t, q)
		synctest.Wait()
		time.Sleep(time.Second)
		synctest.Wait()
		saved, err := store.Load()
		if err != nil || len(saved) != 1 {
			t.Fatal(saved, err)
		}
		j := saved[0]
		if j.Items[0].Offset != 6 || j.Attempts != 0 || !j.RetryUntil.IsZero() || !j.RetryAt.IsZero() || !j.RateLimitUntil.IsZero() {
			t.Errorf("recovered checkpoint retained retry state: %+v", j)
		}
		time.Sleep(window)
		synctest.Wait()
		j = q.Jobs()[0].Job
		if j.State != WaitingRetry || j.Attempts != 1 || !j.RetryUntil.Equal(start.Add(time.Second+2*window)) {
			t.Fatalf("second outage did not get a new window: %+v", j)
		}
		j, err = q.Wait(t.Context(), id)
		if err != nil || j.State != Complete || calls != 3 {
			t.Fatal(j, err, calls)
		}
		content(t, final(lib), data)
	})
}

type failCheckpoint struct{ Store }

func (failCheckpoint) Save(Job) error { return errors.New("checkpoint write failed") }

func TestRetryResetRequiresCommittedBytes(t *testing.T) {
	lib := testLibrary(t)
	store := newStore(t, t.TempDir())
	if err := store.pair(lib); err != nil {
		t.Fatal(err)
	}
	q := &Queue{lib: lib, store: store, syncPart: syncEntry}
	f, err := openChild(lib.dir, ".test.part", unix.O_CREAT|unix.O_EXCL|unix.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	owner, err := identity(f)
	if err != nil {
		t.Fatal(err)
	}
	it := Item{File: selection().Files[0], Owner: owner}
	deadline := time.Now().Add(time.Minute)
	e := &entry{Job: Job{ID: randomID(), Library: lib.id, Items: []Item{it}, Attempts: 2, RetryUntil: deadline, RateLimitUntil: deadline}}
	if err = q.checkpoint(e, 0, it, f, lib.dir); err != nil {
		t.Fatal(err)
	}
	if e.Attempts != 2 || e.RetryUntil != deadline {
		t.Fatal("empty part reset retry window")
	}
	if _, err = f.WriteString(data[:6]); err != nil {
		t.Fatal(err)
	}
	it.Offset = 6
	q.store = failCheckpoint{store}
	if err = q.checkpoint(e, 0, it, f, lib.dir); err == nil || e.Items[0].Offset != 0 || e.Attempts != 2 || e.RetryUntil != deadline {
		t.Fatal("failed save changed offset or retry state", e.Job, err)
	}
	q.store = store
	if err = q.checkpoint(e, 0, it, f, lib.dir); err != nil {
		t.Fatal(err)
	}
	saved, err := store.Load()
	if err != nil || len(saved) != 1 {
		t.Fatal(saved, err)
	}
	if saved[0].Attempts != 0 || !saved[0].RetryUntil.IsZero() || !saved[0].RateLimitUntil.Equal(deadline) {
		t.Fatal("active rate limit must survive retry reset", saved[0])
	}
}
