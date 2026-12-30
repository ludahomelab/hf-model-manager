package web

import (
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"strings"

	"github.com/ludahomelab/hf-model-manager/internal/download"
)

type apiWriter struct{ http.ResponseWriter }

func (w apiWriter) problem(status int, message string) {
	code := strings.ToLower(strings.ReplaceAll(http.StatusText(status), " ", "_"))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
}

type endpoint struct {
	method        string
	manage, swaps bool
	handle        func(*http.Request) (any, error)
}

// The allowlist is deliberately independent of the browser mux. No settings,
// recovery, discard or general-purpose UI action dispatcher is exposed.
func (s *server) rest(out http.ResponseWriter, r *http.Request) {
	w := apiWriter{out}
	if len(r.Header.Values("Origin")) != 0 || len(r.Header.Values("Cookie")) != 0 || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		w.problem(403, "Use a server-side client without Origin or cookies.")
		return
	}
	a := s.runtime.Access()
	if a == nil {
		failure(w, download.ErrStorage)
		return
	}
	scheme, value, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") || len(r.Header.Values("Authorization")) != 1 {
		value = ""
	}
	key, err := a.Authenticate(value)
	if errors.Is(err, download.ErrKey) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="HF Model Manager"`)
		w.problem(401, "Use a valid API key from Settings.")
		return
	}
	if err != nil {
		failure(w, err)
		return
	}
	routes := map[string]endpoint{
		"/api/v1/models/delete/preview": {"POST", true, true, s.previewDelete},
		"/api/v1/models/delete":         {"POST", true, true, s.deleteModel},
		"/api/v1/models":                {"GET", false, false, s.library},
		"/api/v1/jobs":                  {"GET", false, false, s.jobs},
		"/api/v1/updates":               {"GET", false, false, s.updates},
		"/api/v1/verify":                {"GET", false, false, s.recovery},
		"/api/v1/search":                {"GET", true, false, s.search},
		"/api/v1/analyze":               {"GET", true, false, s.model},
		"/api/v1/plans":                 {"POST", true, false, s.plan},
		"/api/v1/downloads":             {"POST", true, false, s.enqueue},
		"/api/v1/jobs/control":          {"POST", true, false, s.control},
		"/api/v1/updates/check":         {"POST", true, false, s.checkUpdates},
		"/api/v1/verify/start":          {"POST", true, false, s.startVerify},
		"/api/v1/updates/stage":         {"POST", true, false, s.stageUpdate},
		"/api/v1/updates/swap":          {"POST", true, true, s.swapUpdate},
	}
	endpoint, ok := routes[r.URL.Path]
	if !ok {
		w.problem(404, "Unknown API endpoint. See API.md.")
		return
	}
	if r.Method != endpoint.method {
		w.Header().Set("Allow", endpoint.method)
		w.problem(405, "Use "+endpoint.method+" for this endpoint.")
		return
	}
	if endpoint.manage && key.Scope != "manage" || endpoint.swaps && !key.Swaps {
		w.problem(403, "This key does not allow that action. Check its permissions in Settings.")
		return
	}
	if r.Method == "POST" {
		kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if kind != "application/json" {
			w.problem(415, "Send an application/json body.")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	}
	valueOut, err := endpoint.handle(r)
	if err != nil {
		if errors.Is(err, errInput) {
			w.problem(400, "Check the request fields and required confirmations in API.md.")
			return
		}
		failure(w, err)
		return
	}
	writeJSON(w, valueOut)
}

func (s *server) checkUpdates(r *http.Request) (any, error) {
	if read(r, &struct{}{}) != nil {
		return nil, errInput
	}
	return s.check(r)
}

func (s *server) startVerify(r *http.Request) (any, error) {
	if read(r, &struct{}{}) != nil {
		return nil, errInput
	}
	q, _, err := s.active()
	if err != nil {
		return nil, err
	}
	if err = q.Verify.Control("start", ""); err != nil {
		return nil, err
	}
	status, _ := q.Verify.Status()
	return status, nil
}

func (s *server) stageUpdate(r *http.Request) (any, error) {
	var in struct{ Folder, Candidate string }
	if read(r, &in) != nil || in.Folder == "" || in.Candidate == "" {
		return nil, errInput
	}
	q, _, err := s.active()
	if err != nil {
		return nil, err
	}
	id, err := q.Stage(in.Folder, in.Candidate)
	return map[string]string{"ID": id}, err
}

func (s *server) swapUpdate(r *http.Request) (any, error) {
	var in struct {
		ID            string
		ClientsClosed bool
	}
	if read(r, &in) != nil || in.ID == "" || !in.ClientsClosed {
		return nil, errInput
	}
	if !s.swapMu.TryLock() {
		return nil, errExpired
	}
	defer s.swapMu.Unlock()
	q, _, err := s.active()
	if err != nil {
		return nil, err
	}
	rows, err := q.Updates()
	if err != nil {
		return nil, err
	}
	for _, m := range rows {
		if m.JobID == in.ID && m.State == download.Staged && !m.Repair {
			s.invalidateSwaps()
			result := q.Swap([]string{in.ID}, false)[0]
			if result.Problem != "" {
				return nil, errSwap
			}
			return result, nil
		}
	}
	return nil, errExpired
}
