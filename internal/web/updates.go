package web

import (
	"net/http"
	"slices"
	"time"

	"github.com/ludahomelab/hf-model-manager/internal/download"
)

type approval struct {
	queue   *download.Queue
	ids     []string
	reverse bool
}

func (s *server) updates(r *http.Request) (any, error) {
	q, err := s.runtime.UpdateQueue()
	if err != nil {
		return nil, err
	}
	t, err := s.runtime.Tracker()
	if err != nil {
		return nil, err
	}
	status := t.Status()
	rows, err := q.Updates()
	if err != nil {
		return nil, err
	}
	d, err := q.Dashboard(status.ReminderDays)
	return struct {
		Status    download.CheckStatus
		Checking  bool
		Models    []download.UpdateRow
		Dashboard download.Dashboard
	}{status, status.Checking, rows, d}, err
}

func (s *server) schedule(r *http.Request) (any, error) {
	var cfg download.Schedule
	if err := read(r, &cfg); err != nil {
		return nil, err
	}
	t, err := s.runtime.Tracker()
	if err != nil {
		return nil, err
	}
	if err = t.Configure(cfg); err != nil {
		return nil, err
	}
	return t.Status(), nil
}
func (s *server) check(r *http.Request) (any, error) {
	t, err := s.runtime.Tracker()
	if err != nil {
		return nil, err
	}
	if t.Status().Cooldown.After(time.Now()) {
		return t.Status(), nil
	}
	if err = t.Check(r.Context()); err != nil {
		return nil, err
	}
	return t.Status(), nil
}
func (s *server) updateAction(r *http.Request) (any, error) {
	var in struct {
		Action, Folder, Installed, SHA, Candidate string
		IDs                                       []string
	}
	if err := read(r, &in); err != nil {
		return nil, err
	}
	q, _, err := s.active()
	if err != nil {
		return nil, err
	}
	switch in.Action {
	case "stage":
		return q.Stage(in.Folder, in.Candidate)
	case "ignore", "track", "pin":
		return nil, q.Policy(in.Folder, in.Installed, in.Action, in.SHA)
	case "discard":
		for _, id := range in.IDs {
			if err := q.Discard(id); err != nil {
				return nil, err
			}
		}
		return nil, nil
	case "swap", "resume", "rollback", "cleanup":
		if len(in.IDs) == 0 || in.Action != "swap" && len(in.IDs) != 1 {
			return nil, errInput
		}
		if !s.swapMu.TryLock() {
			return nil, errExpired
		}
		defer s.swapMu.Unlock()
		models, err := q.Updates()
		if err != nil {
			return nil, err
		}
		var review []download.UpdateRow
		for _, m := range models {
			if m.JobID == "" || !slices.Contains(in.IDs, m.JobID) {
				continue
			}
			if !(m.State == download.Staged && in.Action == "swap" ||
				m.State == download.Swapping && (in.Action == "rollback" || in.Action == "resume" && !m.Reversing) ||
				m.State == download.Cleaning && in.Action == "cleanup") {
				return nil, errExpired
			}
			review = append(review, m)
		}
		if len(review) != len(in.IDs) {
			return nil, errExpired
		}
		token := s.swaps.put(approval{q, in.IDs, in.Action == "rollback"})
		return struct {
			Token  string
			Models []download.UpdateRow
		}{token, review}, nil
	}
	return nil, errInput
}

func (s *server) swap(r *http.Request) (any, error) {
	var in struct {
		Token         string
		ClientsClosed bool
	}
	if err := read(r, &in); err != nil || !in.ClientsClosed {
		return nil, errInput
	}
	// A second open tab must not be able to use an old approval to
	// resume an interruption, even if the job ID is unchanged.
	if !s.swapMu.TryLock() {
		return nil, errExpired
	}
	defer s.swapMu.Unlock()
	a, err := s.swaps.get(in.Token, true)
	if err != nil {
		return nil, err
	}
	q, _, err := s.active()
	if err != nil {
		return nil, err
	}
	if q != a.queue {
		return nil, errExpired
	}
	s.invalidateSwaps()
	return q.Swap(a.ids, a.reverse), nil
}

func (s *server) invalidateSwaps() {
	s.swaps.mu.Lock()
	s.swaps.entries = nil
	s.swaps.mu.Unlock()
}
