package download

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path"
	"reflect"
	"sort"
	"strings"

	"golang.org/x/sys/unix"
)

var ErrRollbackLocation = errors.New("cannot confirm reviewed upload location")
var ErrAdoptionPending = errors.New("import needs review")
var ErrUploadOwner = errors.New("upload must be owned by the service account")

type ImportRecovery struct {
	intent         [32]byte
	Folder, Source string
	Token          string `json:",omitempty"`
	Moves          []string
	RollingBack    bool
}

func (q *Queue) sourceBusy(name string) bool {
	q.inbox.Lock()
	defer q.inbox.Unlock()
	for _, p := range q.inbox.pending {
		if p.Source != "" && (strings.HasPrefix(folded(name)+"/", folded(p.Source)+"/") || strings.HasPrefix(folded(p.Source)+"/", folded(name)+"/")) {
			return true
		}
	}
	return false
}

// Loading an intent never touches files. Reserve only its model and source.
func (q *Queue) loadAdoptions() error {
	q.inbox.pending = map[string]ImportRecovery{}
	rows, e := q.catalog.db.Query("SELECT folder,intent FROM adoption")
	if e != nil {
		return e
	}
	defer rows.Close()
	for rows.Next() {
		var folder string
		var raw []byte
		var a adoption
		if e = rows.Scan(&folder, &raw); e != nil {
			return e
		}
		if json.Unmarshal(raw, &a) != nil || folder != modelDir(a.Job.Revision) {
			return ErrConflict
		}
		q.blockAdoption(a, raw)
	}
	return rows.Err()
}
func (q *Queue) blockAdoption(a adoption, raw []byte) {
	folder := modelDir(a.Job.Revision)
	key := folded(folder)
	p := ImportRecovery{intent: sha256.Sum256(raw), Folder: folder, Token: randomID(), Source: a.Source, RollingBack: a.Rollback}
	for dest, s := range a.Moves {
		if p.Source == "" {
			p.Source = strings.Split(strings.TrimPrefix(s.Source, "_import/"), "/")[0]
		}
		p.Moves = append(p.Moves, s.Source+" → "+dest)
	}
	sort.Strings(p.Moves)
	q.mu.Lock()
	q.planning[key] = true
	q.interrupted[key] = true
	q.mu.Unlock()
	q.inbox.Lock()
	q.inbox.pending[folder] = p
	q.inbox.Unlock()
}

func (q *Queue) RecoverImport(folder, token string, rollback bool) error {
	b := &q.inbox
	if !b.adopt.TryLock() {
		return ErrState
	}
	defer b.adopt.Unlock()
	b.Lock()
	review, ok := b.pending[folder]
	b.Unlock()
	if !ok || token == "" || review.Token != token {
		return ErrState
	}
	q.mu.Lock()
	if q.closed || !q.interrupted[folded(folder)] {
		q.mu.Unlock()
		return ErrState
	}
	q.planners.Add(1)
	q.mu.Unlock()
	defer q.planners.Done()
	var a adoption
	var raw []byte
	if e := q.catalog.db.QueryRow("SELECT intent FROM adoption WHERE folder=?", folder).Scan(&raw); e != nil {
		return e
	}
	if review.intent != sha256.Sum256(raw) || json.Unmarshal(raw, &a) != nil || modelDir(a.Job.Revision) != folder || a.Job.Library != q.lib.id {
		return ErrConflict
	}
	paired, e := q.catalog.Pairing()
	if e != nil || paired.Library != q.lib.id || q.lib.check() != nil {
		return ErrStorage
	}
	current, e := q.catalog.Installed(folder)
	if e != nil || !reflect.DeepEqual(current, a.Previous) || current != nil && q.catalog.checkMappings(*current) != nil {
		return ErrConflict
	}
	if a.Rollback && !rollback {
		return ErrState
	}
	if rollback {
		e = q.rollbackAdoption(&a, &raw)
	} else {
		var moved bool
		e = q.applyAdoption(a, true, &moved)
	}
	if e != nil {
		q.blockAdoption(a, raw)
		return errors.Join(ErrAdoptionPending, e)
	}
	b.Lock()
	delete(b.pending, folder)
	b.Unlock()
	q.mu.Lock()
	delete(q.interrupted, folded(folder))
	delete(q.planning, folded(folder))
	q.mu.Unlock()
	return nil
}

// A published manifest is the point of no return. Before then record the
// direction durably so a second interruption can only continue rollback.
func (q *Queue) rollbackAdoption(a *adoption, intent *[]byte) error {
	folder := modelDir(a.Job.Revision)
	dir, e := q.lib.parent(folder+"/"+manifestName, false)
	if e == nil {
		var raw []byte
		raw, e = readDocument(dir, manifestName)
		dir.Close()
		if e == nil && !matchesManifest(raw, a.Previous) {
			return ErrConflict
		}
	}
	if e != nil && (!errors.Is(e, os.ErrNotExist) || a.Previous != nil) {
		return ErrConflict
	}
	if !a.Rollback {
		next := *a
		next.Rollback = true
		raw, e := json.Marshal(next)
		if e != nil {
			return e
		}
		if _, e = q.catalog.db.Exec("UPDATE adoption SET intent=? WHERE folder=?", raw, folder); e != nil {
			return e
		}
		*intent = raw
		*a = next
	}
	var returns []string
	for dest, s := range a.Moves {
		atDest, err := q.locateUpload(dest, s)
		if err != nil {
			return errors.Join(ErrRollbackLocation, err)
		}
		if atDest {
			returns = append(returns, dest)
		}
	}
	for _, dest := range returns {
		if e = q.returnUpload(dest, a.Moves[dest]); e != nil {
			return errors.Join(ErrRollbackLocation, e)
		}
	}
	// A retry may have stopped after any individual rename. Never release
	// reservations until every original is accounted for under its inbox name.
	for dest, s := range a.Moves {
		if atDest, err := q.locateUpload(dest, s); err != nil || atDest {
			return errors.Join(ErrRollbackLocation, err)
		}
	}
	return q.catalog.write(func(tx *sql.Tx) error {
		if err := q.lib.check(); err != nil {
			return err
		}
		_, err := tx.Exec("DELETE FROM adoption WHERE folder=?", folder)
		return err
	})
}

// False with nil error proves the original is still in the inbox. identity
// requires exactly one link, so a foreign destination can be left untouched.
// Only ENOENT for the leaf permits checking the destination instead.
func (q *Queue) locateUpload(dest string, s sourceFile) (bool, error) {
	src, e := q.uploadParent(s)
	if e != nil {
		return false, e
	}
	defer src.Close()
	f, e := owned(src, path.Base(s.Source), s.ID, unix.O_PATH)
	if e == nil {
		defer f.Close()
		return false, uploadOwner(f)
	}
	if !errors.Is(e, os.ErrNotExist) {
		return false, e
	}
	dst, e := q.lib.parent(dest, false)
	if e != nil {
		return false, e
	}
	defer dst.Close()
	f, e = owned(dst, path.Base(dest), s.ID, unix.O_PATH)
	if e != nil {
		return false, e
	}
	defer f.Close()
	return true, uploadOwner(f)
}

func (q *Queue) returnUpload(dest string, s sourceFile) error {
	from, e := q.lib.parent(dest, false)
	if e != nil {
		return e
	}
	defer from.Close()
	to, e := q.uploadParent(s)
	if e != nil {
		return e
	}
	defer to.Close()
	name, original := path.Base(dest), path.Base(s.Source)
	f, e := owned(from, name, s.ID, unix.O_RDONLY)
	if e != nil {
		return e
	}
	defer f.Close()
	before, e := stamp(f)
	if e != nil {
		return e
	}
	// Rollback preserves even changed bytes. Compare to the pinned bytes
	// observed now because rename masks a same-size edit's ctime.
	content, e := observedContent(from, f, name, s.ID, before)
	if e != nil {
		return e
	}
	if e = f.Sync(); e != nil {
		return e
	}
	if e = q.lib.check(); e != nil {
		return e
	}
	if e = checkName(from, name, s.ID, before); e != nil {
		return e
	}
	if e = q.rename(int(from.Fd()), name, int(to.Fd()), original, unix.RENAME_NOREPLACE); e != nil {
		return e
	}
	syncErr := errors.Join(to.Sync(), from.Sync())
	// Never move a suspect entry back from a client-writable name. Keep
	// both paths reserved until the operator can account for the original.
	post, e := stamp(f)
	before.Changed = post.Changed
	if e != nil || post != before {
		return errors.Join(ErrConflict, e, syncErr)
	}
	if e = content.verifyHidden(to, f, original, s.ID, post); e != nil {
		return errors.Join(e, syncErr)
	}
	current, e := q.uploadParent(s)
	if e != nil {
		return errors.Join(e, syncErr)
	}
	defer current.Close()
	return errors.Join(syncErr, checkName(current, original, s.ID, post), absent(from, name))
}
