package download

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const schemaV5 = `
CREATE TABLE settings (
 id INTEGER PRIMARY KEY CHECK(id=1),
 password BLOB NOT NULL DEFAULT X'', reset_used INTEGER NOT NULL DEFAULT 0,
 margin INTEGER, theme TEXT NOT NULL DEFAULT 'auto'
);
INSERT INTO settings(id) VALUES(1);
CREATE TABLE api_keys(
 id TEXT PRIMARY KEY, name TEXT NOT NULL, digest BLOB NOT NULL UNIQUE,
 scope TEXT NOT NULL CHECK(scope IN ('read','manage')), swaps INTEGER NOT NULL,
 last_used INTEGER NOT NULL DEFAULT 0
);
PRAGMA user_version=5;`

type Access struct {
	c        *Catalog
	mu       sync.RWMutex
	password []byte
	reset    bool
	margin   int64
	theme    string

	credential atomic.Pointer[credential]
	check      chan *credential
	stop       context.CancelFunc
	done       chan struct{}
}

func openAccess(c *Catalog, margin int64) (*Access, error) {
	a := &Access{c: c, check: make(chan *credential, 1), done: make(chan struct{})}
	if margin == 0 {
		margin = DefaultMargin
	}
	if err := c.db.QueryRow("SELECT password,reset_used,coalesce(margin,?),theme FROM settings WHERE id=1", margin).Scan(&a.password, &a.reset, &a.margin, &a.theme); err != nil {
		return nil, err
	}
	// Consume RESET_PASSWORD once, in the same commit that clears the hash.
	// A boot without the flag rearms recovery for a future incident.
	if reset := os.Getenv("RESET_PASSWORD") == "1"; reset != a.reset {
		if _, err := c.db.Exec("UPDATE settings SET reset_used=?,password=CASE WHEN ? THEN X'' ELSE password END WHERE id=1", reset, reset); err != nil {
			return nil, err
		}
		a.reset = reset
		if reset {
			a.password = nil
		}
	}
	if err := a.loadToken(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.stop = cancel
	go a.confirmRejections(ctx)
	return a, nil
}

type Preferences struct {
	PasswordSet, Reset, HasToken bool
	Margin                       int64
	Theme                        string
}

func (a *Access) Preferences() Preferences {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return Preferences{len(a.password) != 0, a.reset, a.credential.Load() != nil, a.margin, a.theme}
}

func (a *Access) PasswordHash() []byte {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return append([]byte(nil), a.password...)
}

func (a *Access) SetPasswordHash(hash []byte) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, err := a.c.db.Exec("UPDATE settings SET password=? WHERE id=1", hash); err != nil {
		return err
	}
	a.password = append([]byte(nil), hash...)
	return nil
}

func (r *Runtime) Access() *Access { return r.access.Load() }

func (r *Runtime) SetPreferences(margin int64, theme string) error {
	if margin < 1 || (theme != "auto" && theme != "light" && theme != "dark") {
		return ErrState
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	a := r.Access()
	if a == nil {
		return ErrStorage
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, err := a.c.db.Exec("UPDATE settings SET margin=?,theme=? WHERE id=1", margin, theme); err != nil {
		return err
	}
	r.options.Margin = margin
	if q := r.queue; q != nil {
		q.mu.Lock()
		q.margin = uint64(margin)
		q.mu.Unlock()
	}
	a.margin, a.theme = margin, theme
	return nil
}

func (r *Runtime) Paths() (string, string) { return r.data, r.models }

type APIKey struct {
	ID, Name, Scope         string
	Swaps, Deletes, Imports bool
	LastUsed                *time.Time
}

func (a *Access) Keys() ([]APIKey, error) {
	rows, err := a.c.db.Query("SELECT id,name,scope,swaps,deletes,imports,last_used FROM api_keys ORDER BY rowid")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := []APIKey{}
	for rows.Next() {
		var k APIKey
		var last int64
		if err = rows.Scan(&k.ID, &k.Name, &k.Scope, &k.Swaps, &k.Deletes, &k.Imports, &last); err != nil {
			return nil, err
		}
		if last > 0 {
			when := time.UnixMilli(last).UTC()
			k.LastUsed = &when
		}
		keys = append(keys, k)
	}
	return keys, rows.Err()
}

func (a *Access) CreateKey(name, scope string, swaps, deletes bool, allow ...bool) (string, error) {
	imports := len(allow) > 0 && allow[0]
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 100 || scope != "manage" && (scope != "read" || swaps || deletes || imports) {
		return "", ErrState
	}
	secret := "hfmm_" + rand.Text() + rand.Text()
	sum := sha256.Sum256([]byte(secret))
	if _, err := a.c.db.Exec("INSERT INTO api_keys(id,name,digest,scope,swaps,deletes,imports) VALUES(?,?,?,?,?,?,?)", randomID(), name, sum[:], scope, swaps, deletes, imports); err != nil {
		return "", err
	}
	return secret, nil
}

func (a *Access) RevokeKey(id string) error {
	res, err := a.c.db.Exec("DELETE FROM api_keys WHERE id=?", id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrState
	}
	return nil
}

var ErrKey = errors.New("invalid API key")

func (a *Access) Authenticate(secret string) (APIKey, error) {
	var k APIKey
	if !strings.HasPrefix(secret, "hfmm_") || len(secret) > 128 {
		return k, ErrKey
	}
	sum := sha256.Sum256([]byte(secret))
	err := a.c.db.QueryRow("UPDATE api_keys SET last_used=? WHERE digest=? RETURNING id,scope,swaps,deletes,imports", time.Now().UnixMilli(), sum[:]).Scan(&k.ID, &k.Scope, &k.Swaps, &k.Deletes, &k.Imports)
	if errors.Is(err, sql.ErrNoRows) {
		return k, ErrKey
	}
	return k, err
}
