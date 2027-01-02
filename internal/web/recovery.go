package web

import (
	"net/http"

	"github.com/ludahomelab/hf-model-manager/internal/download"
)

type restoreTicket struct {
	queue   *download.Queue
	preview download.RestorePreview
}

func (s *server) restorePreview(r *http.Request) (any, error) {
	q, _, err := s.active()
	if err != nil {
		return nil, err
	}
	p, err := q.RestorePreview(r.Context(), s.hub)
	if err != nil {
		return nil, err
	}
	return struct {
		Token string
		download.RestorePreview
	}{s.restores.put(restoreTicket{q, p}), p}, nil
}

func (s *server) restore(r *http.Request) (any, error) {
	var in struct {
		Token   string
		Folders []string
	}
	if read(r, &in) != nil || len(in.Folders) == 0 {
		return nil, errInput
	}
	q, _, err := s.active()
	if err != nil {
		return nil, err
	}
	ticket, err := s.restores.get(in.Token, true)
	if err != nil || q != ticket.queue {
		return nil, errExpired
	}
	p := ticket.preview
	want := map[string]bool{}
	for _, f := range in.Folders {
		want[f] = true
	}
	var picks []download.RestoreEntry
	for _, row := range p.Entries {
		if want[row.Folder] && row.Problem == "" {
			picks = append(picks, row)
		}
	}
	if len(picks) != len(in.Folders) {
		return nil, errInput
	}
	var failed []string
	for _, row := range picks {
		if _, err = q.Restore(row); err != nil {
			failed = append(failed, row.Folder)
		}
	}
	return struct {
		Failed []string
		Queued int
	}{failed, len(picks) - len(failed)}, nil
}

func (s *server) recovery(*http.Request) (any, error) {
	q, c, err := s.active()
	if err != nil {
		return nil, err
	}
	status, _ := q.Verify.Status()
	results, skipped, err := q.Reports()
	if err != nil {
		return nil, err
	}
	models, err := c.Models()
	if err != nil {
		return nil, err
	}
	pairing, err := c.Pairing()
	if err != nil {
		return nil, err
	}
	var pending int
	var folders, local, unavailable []string
	for _, m := range models {
		if m.Revision.RefKind == "local" {
			if m.Library != pairing.Library {
				unavailable = append(unavailable, m.Folder)
				continue
			}
			local = append(local, m.Folder)
		}
		if m.Library != pairing.Library {
			pending++
		} else {
			folders = append(folders, m.Folder)
		}
	}
	var repairs []string
	for _, j := range q.Jobs() {
		if j.Repair != nil && j.State != download.Canceled {
			repairs = append(repairs, j.Base.Folder)
		}
	}
	return struct {
		Status                                    download.VerifyStatus
		Results                                   []download.Report
		Skipped                                   []download.SkippedModel
		Pending                                   int
		Folders, Repairs, Local, UnavailableLocal []string
	}{status, results, skipped, pending, folders, repairs, local, unavailable}, nil
}

func (s *server) verify(r *http.Request) (any, error) {
	q, _, err := s.active()
	if err != nil {
		return nil, err
	}
	var in struct {
		Action, Folder string
		Config         download.VerifyConfig
	}
	if err = read(r, &in); err != nil {
		return nil, err
	}
	if in.Action == "schedule" {
		return nil, q.Verify.Configure(in.Config)
	}
	return nil, q.Verify.Control(in.Action, in.Folder)
}

func (s *server) verifyEvents(w http.ResponseWriter, r *http.Request) {
	q, _, err := s.active()
	if err != nil {
		failure(w, err)
		return
	}
	stream(w, r, func() (any, bool, <-chan struct{}) {
		status, changed := q.Verify.Status()
		return status, status.State == "Running" || status.State == "Paused", changed
	})
}

func (s *server) repair(r *http.Request) (any, error) {
	q, _, err := s.active()
	if err != nil {
		return nil, err
	}
	var in struct{ Folder, ID string }
	if err = read(r, &in); err != nil {
		return nil, err
	}
	return q.Repair(in.Folder, in.ID)
}

func (s *server) notifications(r *http.Request) (any, error) {
	n, err := s.runtime.Notifications()
	if err != nil {
		return nil, err
	}
	if r.Method == "POST" {
		var in struct {
			Action     string
			ClearToken bool
			Settings   download.Destinations
		}
		if err = read(r, &in); err != nil {
			return nil, err
		}
		switch in.Action {
		case "save":
			err = n.Configure(in.Settings, in.ClearToken)
		case "test":
			err = n.Test(r.Context())
		default:
			return nil, errInput
		}
	}
	return n.Status(), err
}
