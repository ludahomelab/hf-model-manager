package download

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func deliveryFixture(t *testing.T, c *Catalog, fn func(*http.Request) int) *Notifier {
	t.Helper()
	n := newNotifier(c)
	n.retry = 5 * time.Millisecond
	n.client.Transport = transport(func(r *http.Request) (*http.Response, error) {
		status := fn(r)
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: http.NoBody, Request: r}, nil
	})
	c.notifications = n
	n.start()
	t.Cleanup(n.close)
	return n
}

const testWebhook = "https://webhook.example/events/private-key"

func TestNotificationSecretsAndNtfy(t *testing.T) {
	c := newStore(t, t.TempDir())
	var posts atomic.Int32
	n := deliveryFixture(t, c, func(r *http.Request) int {
		body, _ := io.ReadAll(r.Body)
		if r.Method != "POST" || r.Header.Get("Idempotency-Key") == "" {
			t.Error("invalid post")
		}
		switch r.URL.Hostname() {
		case "alerts.example":
			if r.URL.Path != "/testtopic" || r.Header.Get("Authorization") != "Bearer private-token" || string(body) != "Test from HF Model Manager." {
				t.Error("wrong ntfy headers or body")
			}
		case "webhook.example":
			var e Event
			if json.Unmarshal(body, &e) != nil || e.Type != "test" || e.ID == "" || strings.Contains(string(body), "private") || r.Header.Get("Authorization") != "" {
				t.Error("invalid webhook or leaked credential")
			}
		default:
			t.Error("unexpected request")
		}
		posts.Add(1)
		return 200
	})
	d := Destinations{Ntfy: true, Server: "https://alerts.example", Topic: "testtopic", Token: "private-token", Webhook: true, URL: testWebhook}
	if err := n.Configure(d, false); err != nil {
		t.Fatal(err)
	}
	if err := n.Configure(Destinations{Ntfy: true, Webhook: true}, false); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(n.Status())
	if strings.Contains(string(raw), "private") || strings.Contains(string(raw), "example") || !n.Status().HasToken {
		t.Fatal("settings response")
	}
	if stat, err := os.Stat(filepath.Join(c.dir.Name(), notifyFile)); err != nil || stat.Mode().Perm() != 0600 {
		t.Fatal(stat, err)
	}
	if err := n.Test(t.Context()); err != nil || posts.Load() != 2 {
		t.Fatal(err, posts.Load())
	}
	d.Server = "https://another.example"
	d.Token = ""
	if err := n.Configure(d, false); err != nil || n.Status().HasToken {
		t.Fatal("old token followed server change")
	}
	for _, url := range []string{"http://example.com", "https://user@host", "https://127.0.0.1", "https://[::1]", "https://169.254.169.254"} {
		if n.Configure(Destinations{Webhook: true, URL: url}, false) == nil {
			t.Fatal("unsafe destination", url)
		}
	}
}

func TestNotificationsOnceAndRestart(t *testing.T) {
	c := newStore(t, t.TempDir())
	sent := make(chan Event, 32)
	deliver := func(r *http.Request) int {
		var e Event
		if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
			t.Error(err)
		}
		sent <- e
		return 200
	}
	n := deliveryFixture(t, c, deliver)
	if err := n.Configure(Destinations{Webhook: true, URL: testWebhook}, false); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		n.publish("update:a:"+commit, "sent", Event{Type: "update_found", Commit: commit})
		n.storage(true)
		n.TokenRejected("generation-1")
		c.reportEvent(Report{Folder: "a", SHA: commit, Problem: "blocked"})
	}
	n.storage(false)
	n.storage(true)
	n.publish("update:a:"+updatedSHA, "sent", Event{Type: "update_found", Commit: updatedSHA})
	eventually(t, func() bool { return len(sent) == 6 })
	n.close()
	n = deliveryFixture(t, c, deliver)
	n.publish("update:a:"+commit, "sent", Event{Type: "update_found", Commit: commit})
	n.storage(true)
	n.TokenRejected("generation-1")
	n.publish("sentinel", "1", Event{Type: "done"})
	got := map[string]int{}
	for {
		select {
		case e := <-sent:
			if e.Type == "done" {
				if len(got) != 4 || got["storage_missing"] != 2 || got["update_found"] != 2 || got["token_rejected"] != 1 || got["verify_failed"] != 1 {
					t.Fatal(got)
				}
				return
			}
			got[e.Type]++
		case <-time.After(4 * time.Second):
			t.Fatal(got)
		}
	}
}

func TestDeadWebhookIndependentOfDownload(t *testing.T) {
	c := newStore(t, t.TempDir())
	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	n := deliveryFixture(t, c, func(r *http.Request) int {
		if calls.Add(1) == 1 {
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}
		return 503
	})
	if err := n.Configure(Destinations{Webhook: true, URL: testWebhook}, false); err != nil {
		t.Fatal(err)
	}
	n.storage(true)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("webhook not called")
	}
	q := queue(t, testLibrary(t), c, full)
	installSelection(t, q, selection())
	close(release)
	eventually(t, func() bool { return n.Status().Dropped == 2 })
	if calls.Load() != 6 {
		t.Fatal(calls.Load())
	}
	checkCount(t, c, "SELECT count(*) FROM outbox", 0)
}

func TestStagedReminderAndInterruptedSwap(t *testing.T) {
	s := stageSetup(t)
	id := s.stage(t, "org/model")
	j := wait(t, s.q, id, Staged)
	j.StagedAt = time.Now().AddDate(0, 0, -8)
	if err := s.c.Save(j); err != nil {
		t.Fatal(err)
	}
	var reminders, interrupts atomic.Int32
	n := deliveryFixture(t, s.c, func(r *http.Request) int {
		var e Event
		json.NewDecoder(r.Body).Decode(&e)
		switch e.Type {
		case "staged_reminder":
			reminders.Add(1)
		case "swap_interrupted":
			interrupts.Add(1)
		}
		return 200
	})
	if err := n.Configure(Destinations{Webhook: true, URL: testWebhook}, false); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool { return reminders.Load() == 1 })
	n.reschedule()
	s.q.rename = func(int, string, int, string, uint) error { return errors.New("interrupted") }
	for range 2 {
		s.q.Swap([]string{id}, false)
	}
	eventually(t, func() bool { return interrupts.Load() == 1 })
	if reminders.Load() != 1 {
		t.Fatal("duplicate reminder")
	}
}

func TestNoDeliveryRedirect(t *testing.T) {
	var redirected atomic.Bool
	dest := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected.Store(true) }))
	defer dest.Close()
	src := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, dest.URL, 307) }))
	defer src.Close()
	n := newNotifier(nil)
	defer n.close()
	n.client.Transport = src.Client().Transport
	if n.send(context.Background(), &Destinations{URL: src.URL}, "webhook", Event{Type: "test"}) || redirected.Load() {
		t.Fatal("followed redirect")
	}
}

func TestNotificationQueueBounds(t *testing.T) {
	c := newStore(t, t.TempDir())
	// Hold both workers back to simulate appdata and network stalls.
	n := newNotifier(c)
	defer n.close()
	if err := n.Configure(Destinations{Webhook: true, URL: testWebhook}, false); err != nil {
		t.Fatal(err)
	}
	for range maxPending + 1 {
		n.publish(randomID(), "new", Event{Type: "download_finished"})
	}
	if got := n.Status().Dropped; got != 1 {
		t.Fatal(got)
	}
	for range maxPending {
		if err := n.record(<-n.inbox); err != nil {
			t.Fatal(err)
		}
	}
	n.storage(true)
	if err := n.record(<-n.inbox); err != nil {
		t.Fatal(err)
	}
	checkCount(t, c, "SELECT count(*) FROM outbox", maxPending)
	if got := n.Status().Dropped; got != 2 {
		t.Fatal(got)
	}
}

func TestRestartAlertsOnInterruptedJournal(t *testing.T) {
	s := stageSetup(t)
	id := s.stage(t, "org/model")
	var alerts atomic.Int32
	n := deliveryFixture(t, s.c, func(r *http.Request) int {
		var e Event
		if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
			t.Error(err)
		} else if e.Type == "swap_interrupted" {
			alerts.Add(1)
		}
		return 200
	})
	if err := n.Configure(Destinations{Webhook: true, URL: testWebhook}, false); err != nil {
		t.Fatal(err)
	}
	// Bypass the live Swap error handler, as a process crash would.
	s.q.rename = func(int, string, int, string, uint) error { return errors.New("interrupted") }
	if _, err := s.q.swap(id, false); err == nil {
		t.Fatal("expected interruption")
	}
	s.q.Close()
	q := queue(t, s.l, s.c, offline(t))
	eventually(t, func() bool { return alerts.Load() == 1 })
	q.Close()
	queue(t, s.l, s.c, offline(t))
	n.close()
	if alerts.Load() != 1 {
		t.Fatal(alerts.Load())
	}
	checkCount(t, s.c, "SELECT count(*) FROM outbox", 0)
}

func TestDownloadFailureAndRecoveryNotify(t *testing.T) {
	c := newStore(t, t.TempDir())
	sent := make(chan Event, 4)
	n := deliveryFixture(t, c, func(r *http.Request) int {
		var e Event
		if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
			t.Error(err)
		}
		sent <- e
		return 200
	})
	if err := n.Configure(Destinations{Webhook: true, URL: testWebhook}, false); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	q := queue(t, testLibrary(t), c, func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		full(w, r)
	})
	id, err := q.Enqueue(selection())
	if err != nil {
		t.Fatal(err)
	}
	wait(t, q, id, Failed)
	if err := q.Resume(id); err != nil {
		t.Fatal(err)
	}
	wait(t, q, id, Complete)
	for _, typ := range []string{"download_failed", "download_finished"} {
		select {
		case e := <-sent:
			if e.Type != typ || e.Model != "org/model" || e.Commit != commit {
				t.Fatal(e)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("missing", typ)
		}
	}
}
