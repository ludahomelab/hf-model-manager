package download

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTokenRejectionRequiresWhoamiAndDeduplicates(t *testing.T) {
	c := newStore(t, t.TempDir())
	var alerts atomic.Int32
	n := deliveryFixture(t, c, func(r *http.Request) int {
		var e Event
		if json.NewDecoder(r.Body).Decode(&e) != nil || e.Type != "token_rejected" {
			t.Error("unexpected event")
		}
		alerts.Add(1)
		return 200
	})
	if err := n.Configure(Destinations{Webhook: true, URL: testWebhook}, false); err != nil {
		t.Fatal(err)
	}
	var reject atomic.Bool
	var tests atomic.Int32
	prev := http.DefaultTransport
	http.DefaultTransport = transport(func(r *http.Request) (*http.Response, error) {
		status := 401
		if r.URL.Path == "/api/whoami-v2" {
			if !reject.Load() {
				status = 200
			}
			tests.Add(1)
		}
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"name":"sample","auth":{"accessToken":{"role":"read"}}}`)), Request: r}, nil
	})
	defer func() { http.DefaultTransport = prev }()
	a, err := openAccess(c, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { a.stop(); <-a.done }()
	var r Runtime
	r.access.Store(a)
	ctx := context.Background()
	if _, err := a.TestToken(ctx, "first-test-token", true); err != nil {
		t.Fatal(err)
	}
	r.Hub().Search(ctx, "", "all", "")
	eventually(t, func() bool { return tests.Load() == 2 })
	if alerts.Load() != 0 {
		t.Fatal("denied model was treated as a rejected token")
	}
	if _, err := a.TestToken(ctx, "second-test-token", true); err != nil {
		t.Fatal(err)
	}
	reject.Store(true)
	for range 3 {
		r.Hub().Search(ctx, "", "all", "")
	}
	eventually(t, func() bool { return alerts.Load() == 1 })
	for range 2 {
		if _, err := a.TestToken(ctx, "", false); err != ErrToken {
			t.Fatal(err)
		}
	}
	a.stop()
	<-a.done
	n.close()
	checkCount(t, c, "SELECT count(*) FROM outbox", 0)
	if alerts.Load() != 1 {
		t.Fatal("repeated token rejection")
	}
}
