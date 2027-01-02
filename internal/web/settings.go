package web

import (
	"net/http"
	"os"

	"github.com/ludahomelab/hf-model-manager/internal/download"
)

type startup struct {
	Port                                                    int
	Bind, AllowedHosts, Data, Models, TZ, PUID, PGID, UMASK string
}

func (s *server) settings(r *http.Request) (any, error) {
	a := s.runtime.Access()
	if r.Method == "POST" {
		var in struct {
			Theme  string
			Margin int64
		}
		if read(r, &in) != nil || in.Margin < 1<<20 || in.Margin > 1<<50 {
			return nil, errSettings
		}
		if err := s.runtime.SetPreferences(in.Margin, in.Theme); err != nil {
			return nil, err
		}
	}
	keys, err := a.Keys()
	if err != nil {
		return nil, err
	}
	t, err := s.runtime.Tracker()
	if err != nil {
		return nil, err
	}
	n, err := s.runtime.Notifications()
	if err != nil {
		return nil, err
	}
	var verify *download.VerifyStatus
	if q, err := s.runtime.UpdateQueue(); err == nil {
		status, _ := q.Verify.Status()
		verify = &status
	}
	return struct {
		download.Preferences
		Keys          []download.APIKey
		Startup       startup
		Updates       download.CheckStatus
		Verify        *download.VerifyStatus
		Notifications download.NotifyStatus
	}{a.Preferences(), keys, s.startup, t.Status(), verify, n.Status()}, nil
}

func (s *server) token(r *http.Request) (any, error) {
	var in struct{ Action, Token string }
	if read(r, &in) != nil {
		return nil, errSettings
	}
	a := s.runtime.Access()
	switch in.Action {
	case "test", "save":
		return a.TestToken(r.Context(), in.Token, in.Action == "save")
	case "clear":
		return nil, a.ClearToken()
	}
	return nil, errSettings
}

func (s *server) keys(r *http.Request) (any, error) {
	var in struct {
		Action, ID, Name, Scope string
		Swaps, Deletes, Imports bool
	}
	if read(r, &in) != nil {
		return nil, errSettings
	}
	a := s.runtime.Access()
	switch in.Action {
	case "create":
		value, err := a.CreateKey(in.Name, in.Scope, in.Swaps, in.Deletes, in.Imports)
		if err == download.ErrState {
			return nil, errSettings
		}
		return map[string]string{"Key": value}, err
	case "revoke":
		return nil, a.RevokeKey(in.ID)
	}
	return nil, errSettings
}

func startupInfo(runtime *download.Runtime, allowed, bind string, port int) startup {
	data, models := runtime.Paths()
	return startup{port, bind, allowed, data, models, os.Getenv("TZ"), os.Getenv("PUID"), os.Getenv("PGID"), os.Getenv("UMASK")}
}
