package download

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
)

type Schedule struct {
	Enabled            bool
	Days, ReminderDays int
	At                 string
}
type CheckStatus struct {
	Schedule
	Next, Last, Cooldown      time.Time
	Zone, Problem, ResumeFrom string
	Checking                  bool `json:"-"`
}

// The last permitted response is usable. Stop before the next request,
// even if that would be the next page of the same tree. Only the single
// active check uses this transport.
var exhausted = regexp.MustCompile(`(?:^|;)\s*r=0(?:;|$)`)
var errExhausted = errors.New("Hub request budget exhausted")

type checkBudget struct {
	until     time.Time
	transport http.RoundTripper
}

func (b *checkBudget) RoundTrip(req *http.Request) (*http.Response, error) {
	if time.Now().Before(b.until) {
		return nil, errExhausted
	}
	rt := b.transport
	if rt == nil {
		rt = http.DefaultTransport
	}
	resp, err := rt.RoundTrip(req)
	if err == nil && resp.StatusCode == http.StatusOK {
		for _, limit := range resp.Header.Values("RateLimit") {
			if !exhausted.MatchString(limit) {
				continue
			}
			delay := time.Minute
			if m := resetSeconds.FindStringSubmatch(limit); m != nil {
				if n, err := strconv.ParseUint(m[1], 10, 32); err == nil && n > 0 {
					delay = time.Duration(n) * time.Second
				}
			}
			b.until = time.Now().Add(delay)
		}
	}
	return resp, err
}

type Tracker struct {
	budget  checkBudget
	catalog *Catalog
	client  *hub.Client
	mu      sync.Mutex
	status  CheckStatus
	wake    chan struct{}
	cancel  context.CancelFunc
	done    chan struct{}
	spacing time.Duration
}

func newTracker(c *Catalog, token string) (*Tracker, error) {
	t := &Tracker{catalog: c, wake: make(chan struct{}, 1), done: make(chan struct{}), spacing: time.Second}
	t.client = hub.New(token).WithTransport(&t.budget)
	t.status.Schedule = Schedule{Days: 1, At: "03:00", ReminderDays: 7}
	var raw []byte
	err := c.db.QueryRow("SELECT settings FROM update_settings WHERE id=1").Scan(&raw)
	if err == nil {
		err = json.Unmarshal(raw, &t.status)
	} else if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	if err != nil {
		return nil, err
	}
	return t, nil
}

func (t *Tracker) start() {
	ctx, cancel := context.WithCancel(context.Background())
	t.cancel = cancel
	go func() {
		defer close(t.done)
		// A missed run gets a short startup grace period, regardless of how many
		// intervals elapsed. Sleep indefinitely while disabled.
		earliest := time.Now().Add(10 * time.Second)
		for {
			s := t.Status()
			var timer <-chan time.Time
			if s.Enabled && !s.Checking {
				due := s.Next
				if due.Before(s.Cooldown) {
					due = s.Cooldown
				}
				if due.Before(earliest) {
					due = earliest
				}
				timer = time.After(time.Until(due))
			}
			select {
			case <-ctx.Done():
				return
			case <-t.wake:
			case <-timer:
				if err := t.check(ctx, true); err != nil {
					earliest = time.Now().Add(time.Minute)
				}
			}
		}
	}()
}

func (t *Tracker) Status() CheckStatus {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.status
	s.Zone = time.Local.String()
	return s
}

func (t *Tracker) signal() {
	select {
	case t.wake <- struct{}{}:
	default:
	}
}
func (t *Tracker) save(s CheckStatus) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if _, err = t.catalog.db.Exec("INSERT OR REPLACE INTO update_settings VALUES(1,?)", raw); err != nil {
		return err
	}
	t.status = s
	t.signal()
	return nil
}

// Use calendar days in the server's time zone, including across DST.
func (s Schedule) next(now time.Time, afterRun bool) time.Time {
	if !s.Enabled {
		return time.Time{}
	}
	clock, _ := time.Parse("15:04", s.At)
	due := time.Date(now.Year(), now.Month(), now.Day(), clock.Hour(), clock.Minute(), 0, 0, now.Location())
	if afterRun {
		return due.AddDate(0, 0, s.Days)
	}
	if !due.After(now) {
		return due.AddDate(0, 0, 1)
	}
	return due
}

func (t *Tracker) Configure(cfg Schedule) error {
	clock, err := time.Parse("15:04", cfg.At)
	if err != nil || clock.Format("15:04") != cfg.At || cfg.Days < 1 || cfg.Days > 365 || cfg.ReminderDays < 1 || cfg.ReminderDays > 365 {
		return ErrState
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.status
	if cfg.At != s.At || cfg.Days != s.Days || cfg.Enabled != s.Enabled {
		s.Next = cfg.next(time.Now(), false)
		s.ResumeFrom = ""
	}
	s.Schedule = cfg
	err = t.save(s)
	t.catalog.notifications.reschedule()
	return err
}

func (t *Tracker) Check(ctx context.Context) error { return t.check(ctx, false) }

func (t *Tracker) check(ctx context.Context, scheduled bool) error {
	t.mu.Lock()
	s := t.status
	if s.Checking || time.Now().Before(s.Cooldown) || scheduled && (!s.Enabled || time.Now().Before(s.Next)) {
		t.mu.Unlock()
		return ErrState
	}
	t.status.Checking = true
	t.mu.Unlock()
	defer func() {
		t.mu.Lock()
		t.status.Checking = false
		t.signal()
		t.mu.Unlock()
	}()
	models, err := t.catalog.Tracked()
	if err != nil {
		return err
	}
	var cooldown time.Time
	var problem, resume string
	contacted := false
	for _, v := range models {
		if v.Pinned || v.Fixed || v.Installed.Folder < s.ResumeFrom {
			continue
		}
		if contacted {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(t.spacing):
			}
		}
		contacted = true
		candidate, err := t.inspect(ctx, &v)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			var status *hub.HTTPError
			if errors.Is(err, errExhausted) {
				cooldown, resume = t.budget.until, v.Installed.Folder
				break
			}
			if errors.As(err, &status) && status.Status == http.StatusTooManyRequests {
				delay, _ := retryDelay(err, 0)
				if status.RetryAfter == "" && status.RateLimit == "" {
					delay = time.Minute
				}
				cooldown = time.Now().Add(delay)
				resume = v.Installed.Folder
				break
			}
			candidate = &Candidate{Problem: "The update check failed. Check the branch and your connection, then try again.", Detail: err.Error()}
		}
		if err := t.catalog.record(v, candidate); err != nil {
			return err
		}
	}
	if t.budget.until.After(cooldown) && t.budget.until.After(time.Now()) {
		cooldown = t.budget.until
	}
	if !cooldown.IsZero() {
		problem = "Hugging Face is limiting checks."
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	current := t.status
	current.Last = time.Now()
	current.Problem, current.Cooldown, current.ResumeFrom = problem, cooldown, resume
	if current.Enabled && resume != "" {
		current.Next = cooldown
	} else if scheduled || !current.Next.After(current.Last) {
		current.Next = current.Schedule.next(current.Last, true)
	}
	return t.save(current)
}
