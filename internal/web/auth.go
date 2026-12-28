package web

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/ludahomelab/hf-model-manager/internal/download"
	"golang.org/x/crypto/argon2"
)

const (
	cookieName      = "hfmm_session"
	sessionLifetime = 12 * time.Hour
	loginWindow     = 5 * time.Minute
)

type session struct {
	ctx    context.Context
	cancel context.CancelFunc
}

type failures struct {
	count int
	until time.Time
}

type browserAuth struct {
	mu       sync.Mutex
	hashing  sync.Mutex
	sessions map[string]session
	attempts map[string]failures
	open     session
	lifetime time.Duration
}

func newBrowserAuth() *browserAuth {
	a := &browserAuth{sessions: map[string]session{}, attempts: map[string]failures{}, lifetime: sessionLifetime}
	a.open.ctx, a.open.cancel = context.WithCancel(context.Background())
	return a
}

func sessionID(r *http.Request) string {
	c, err := r.Cookie(cookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

func (a *browserAuth) current(r *http.Request, access *download.Access) context.Context {
	a.mu.Lock()
	defer a.mu.Unlock()
	if access == nil {
		return nil
	}
	if !access.Preferences().PasswordSet {
		return a.open.ctx
	}
	id := sessionID(r)
	s, ok := a.sessions[id]
	if !ok {
		return nil
	}
	if s.ctx.Err() != nil {
		delete(a.sessions, id)
		return nil
	}
	return s.ctx
}

func sessionCookie(w http.ResponseWriter, r *http.Request, value string, age int) {
	http.SetCookie(w, &http.Cookie{
		Name: cookieName, Value: value, Path: "/", MaxAge: age, HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		Secure:   r.TLS != nil || strings.HasPrefix(r.Header.Get("Origin"), "https://"),
	})
}

func (a *browserAuth) revoke(id string) {
	if s, ok := a.sessions[id]; ok {
		s.cancel()
		delete(a.sessions, id)
	}
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	a := s.auth
	a.mu.Lock()
	a.revoke(sessionID(r))
	a.mu.Unlock()
	sessionCookie(w, r, "", -1)
	writeJSON(w, nil)
}

// The first byte identifies the Argon2id parameters. Keep a unique salt
// per password. A future version can migrate the record at login.
func passwordHash(password string, salt []byte) []byte {
	hash := argon2.IDKey([]byte(password), salt, 3, 64*1024, 1, 32)
	return append(append([]byte{1}, salt...), hash...)
}

func validPassword(hash []byte, password string) bool {
	return len(hash) == 49 && hash[0] == 1 && subtle.ConstantTimeCompare(hash, passwordHash(password, hash[1:17])) == 1
}

func (s *server) password(w http.ResponseWriter, r *http.Request) {
	var in struct{ Password, Current string }
	change := r.URL.Path == "/ui/password"
	if read(r, &in) != nil || len(in.Password) > 1024 || len(in.Current) > 1024 || change && len([]rune(in.Password)) < 12 {
		problem(w, 400, "Use at least 12 characters and at most 1,024 bytes for your password.")
		return
	}
	access := s.runtime.Access()
	if access == nil {
		failure(w, download.ErrStorage)
		return
	}
	a := s.auth
	// Bound Argon memory even during a burst from many addresses.
	if !a.hashing.TryLock() {
		w.Header().Set("Retry-After", "2")
		problem(w, 429, "A password check is already running. Wait a moment and try again.")
		return
	}
	defer a.hashing.Unlock()
	peer, _, _ := net.SplitHostPort(r.RemoteAddr)
	now := time.Now()
	for ip, f := range a.attempts {
		if !now.Before(f.until) {
			delete(a.attempts, ip)
		}
	}
	attempts := a.attempts[peer]
	if attempts.count >= 5 || attempts.count == 0 && len(a.attempts) >= 1024 {
		w.Header().Set("Retry-After", "300")
		problem(w, 429, "Too many attempts. Wait five minutes before trying again.")
		return
	}
	hash := access.PasswordHash()
	if len(hash) == 0 && !change {
		failure(w, download.ErrState)
		return
	}
	guess := in.Password
	if change {
		guess = in.Current
	}
	if len(hash) > 0 && !validPassword(hash, guess) {
		if attempts.count == 0 {
			attempts.until = now.Add(loginWindow)
		}
		attempts.count++
		a.attempts[peer] = attempts
		problem(w, 401, "Incorrect password. Check your password and try again.")
		return
	}
	delete(a.attempts, peer)
	if change {
		salt := make([]byte, 16)
		if _, err := rand.Read(salt); err != nil {
			failure(w, err)
			return
		}
		hash = passwordHash(in.Password, salt)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if change {
		if err := access.SetPasswordHash(hash); err != nil {
			failure(w, err)
			return
		}
		a.open.cancel()
		for id := range a.sessions {
			a.revoke(id)
		}
	}
	a.revoke(sessionID(r))
	for id, entry := range a.sessions {
		if entry.ctx.Err() != nil {
			a.revoke(id)
		}
	}
	if len(a.sessions) >= 64 {
		for id := range a.sessions {
			a.revoke(id)
			break
		}
	}
	id := rand.Text() + rand.Text()
	ctx, cancel := context.WithTimeout(context.Background(), a.lifetime)
	a.sessions[id] = session{ctx, cancel}
	sessionCookie(w, r, id, int(a.lifetime.Seconds()))
	writeJSON(w, nil)
}

func writeJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}
