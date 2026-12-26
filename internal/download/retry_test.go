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
)

// Use the real queue, checkpoint store and timers with a virtual clock and
// in-memory HTTP transport. No sleeps or network access outside the bubble.
func TestTwoMinuteOutage(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		l := testLibrary(t)
		start := time.Now()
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
		if err != nil || j.State != Complete || j.Attempts <= 3 || elapsed < 2*time.Minute || elapsed >= 4*time.Minute || !j.RetryUntil.Equal(start.Add(time.Hour)) {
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
