package web

import (
	"net/http"
	"strings"

	"github.com/ludahomelab/hf-model-manager/internal/download"
)

type deleteTicket struct {
	queue *download.Queue
	plan  download.DeletePlan
	api   bool
}

func (s *server) previewDelete(r *http.Request) (any, error) {
	var in struct{ Folder string }
	if read(r, &in) != nil || in.Folder == "" {
		return nil, errInput
	}
	q, _, err := s.active()
	if err != nil {
		return nil, err
	}
	plan, err := q.PreviewDelete(in.Folder)
	if err != nil {
		return nil, err
	}
	token := s.deletes.put(deleteTicket{q, plan, strings.HasPrefix(r.URL.Path, "/api/")})
	return struct {
		Token string
		download.DeletePlan
	}{token, plan}, nil
}

func (s *server) deleteModel(r *http.Request) (any, error) {
	var in struct {
		Token         string
		ClientsClosed bool
	}
	if read(r, &in) != nil || !in.ClientsClosed || in.Token == "" {
		return nil, errInput
	}
	q, _, err := s.active()
	if err != nil {
		return nil, err
	}
	ticket, err := s.deletes.get(in.Token, true)
	if err != nil || ticket.queue != q || ticket.api != strings.HasPrefix(r.URL.Path, "/api/") {
		return nil, errExpired
	}
	return q.DeleteModel(ticket.plan)
}
