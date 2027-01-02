package web

import (
	"net/http"
	"strings"

	"github.com/ludahomelab/hf-model-manager/internal/download"
)

// REST listings are informational. Only identification issues a REST
// approval, and interrupted recovery is confined to the browser.
func importListing(r *http.Request, list download.ImportList) download.ImportList {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		for k, v := range list.Results {
			v.Token = ""
			list.Results[k] = v
		}
		for i := range list.Pending {
			list.Pending[i].Token = ""
		}
	}
	return list
}

func (s *server) imports(r *http.Request) (any, error) {
	q, _, e := s.active()
	if e != nil {
		return nil, e
	}
	return importListing(r, q.Imports(false)), nil
}
func (s *server) scanImports(r *http.Request) (any, error) {
	var in struct{}
	if read(r, &in) != nil {
		return nil, errInput
	}
	q, _, e := s.active()
	if e != nil {
		return nil, e
	}
	return importListing(r, q.Imports(true)), nil
}
func (s *server) configureImports(r *http.Request) (any, error) {
	var in struct {
		At    string
		Depth int
	}
	if read(r, &in) != nil {
		return nil, errInput
	}
	q, _, e := s.active()
	if e != nil {
		return nil, e
	}
	return true, q.ConfigureImports(in.At, in.Depth)
}
func (s *server) identify(r *http.Request) (any, error) {
	var in struct {
		Name, Repo, Ref, Snapshot string
		Local                     bool
	}
	if read(r, &in) != nil {
		return nil, errInput
	}
	q, _, e := s.active()
	if e != nil {
		return nil, e
	}
	return q.Identify(r.Context(), s.hub, in.Name, in.Repo, in.Ref, in.Snapshot, in.Local)
}
func (s *server) adoptImport(r *http.Request) (any, error) {
	var in struct {
		Name, Token          string
		ClientsClosed, Local bool
	}
	if read(r, &in) != nil || !in.ClientsClosed || in.Token == "" {
		return nil, errInput
	}
	q, _, e := s.active()
	if e != nil {
		return nil, e
	}
	return true, q.AdoptImport(in.Name, in.Token, in.Local)
}
func (s *server) acceptLocal(r *http.Request) (any, error) {
	var in struct {
		Folder, ID             string
		Confirm, ClientsClosed bool
	}
	if read(r, &in) != nil || !in.ClientsClosed || !in.Confirm || in.ID == "" {
		return nil, errInput
	}
	q, _, e := s.active()
	if e != nil {
		return nil, e
	}
	return true, q.AcceptLocal(in.Folder, in.ID)
}

func (s *server) recoverImport(r *http.Request) (any, error) {
	var in struct {
		Folder, Token, Action string
		ClientsClosed         bool
	}
	if read(r, &in) != nil || !in.ClientsClosed || in.Token == "" || in.Action != "resume" && in.Action != "rollback" {
		return nil, errInput
	}
	q, _, e := s.active()
	if e != nil {
		return nil, e
	}
	return true, q.RecoverImport(in.Folder, in.Token, in.Action == "rollback")
}
