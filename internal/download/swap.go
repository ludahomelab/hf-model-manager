package download

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"golang.org/x/sys/unix"
)

// Steps are derived from the two validated manifests, never arbitrary paths
// stored in a journal. Done is the length of the applied prefix. Intent
// permits exactly one rename to be ahead of SQLite, in either direction.
type SwapJournal struct {
	Token           string
	Owners          []Identity
	Done            int
	Intent, Reverse bool
	FreeBefore      uint64
}
type move struct {
	folder, from, to string
	partFolder       string // differs only when staging precedes a new directory
	file             hub.File
	backup           bool
	owner            Identity
}

func document(raw []byte) hub.File {
	return hub.File{Size: int64(len(raw)), Algorithm: "sha256", Hash: fmt.Sprintf("%x", sha256.Sum256(raw))}
}

const maintenance = "Maintenance in progress. Keep this model closed on every computer until HF Model Manager finishes.\n"

func moves(j Job) ([]move, error) {
	old, err := j.Base.encode()
	if err != nil {
		return nil, err
	}
	next, err := j.manifest().encode()
	if err != nil {
		return nil, err
	}
	token := j.Journal.Token
	if !validID(token) {
		return nil, ErrState
	}
	prefix := ".hfmm-" + token
	folder := j.Base.Folder
	steps := []move{{folder: folder, from: prefix + ".notice", to: "HFMM-MAINTENANCE-" + token + ".txt", file: document([]byte(maintenance))}}
	keep := map[string]bool{}
	for _, it := range j.Items {
		if it.Reused {
			keep[it.Destination] = true
		}
	}
	for i, f := range j.Base.Files {
		if !keep[f.Destination] {
			original := move{folder: path.Dir(f.Destination), from: path.Base(f.Destination), to: fmt.Sprintf("%s-%d.old", prefix, i), file: f.File, backup: true}
			if damage, ok := j.damage(f.Path); ok {
				if damage.Kind == missingFile {
					continue
				}
				original.file = damage.Actual
				original.owner = damage.Owner
			}
			steps = append(steps, original)
		}
	}
	for i, it := range j.Items {
		if !it.Reused {
			steps = append(steps, move{folder: path.Dir(it.Destination), partFolder: path.Dir(it.partPath()), from: partName(j.ID, i), to: path.Base(it.Destination), file: it.File, owner: it.Owner})
		}
	}
	oldDoc := document(old)
	if j.Repair != nil {
		oldDoc = j.Repair.OriginalManifest
	}
	steps = append(steps, move{folder: folder, from: manifestName, to: prefix + ".old", file: oldDoc, backup: true},
		move{folder: folder, from: prefix + ".next", to: manifestName, file: document(next)})
	return steps, nil
}

func (q *Queue) createDocument(m move, raw []byte) (Identity, error) {
	dir, err := q.lib.parent(m.folder+"/"+m.from, false)
	if err != nil {
		return Identity{}, err
	}
	defer dir.Close()
	f, err := openChild(dir, m.from, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY, 0600)
	if err != nil {
		return Identity{}, err
	}
	defer f.Close()
	id, err := identity(f)
	if err != nil {
		return id, err
	}
	if _, err = f.Write(raw); err == nil {
		err = syncEntry(f, dir)
	}
	if err != nil {
		q.unlinkOwned(m.folder, m.from, id)
	}
	return id, err
}

func (q *Queue) unlinkOwned(folder, name string, owner Identity) error {
	dir, err := q.lib.parent(folder+"/"+name, false)
	if err != nil {
		return err
	}
	defer dir.Close()
	file, err := owned(dir, name, owner, unix.O_PATH)
	if errors.Is(err, os.ErrNotExist) {
		return dir.Sync()
	}
	if err != nil {
		return err
	}
	defer file.Close()
	if err = q.lib.check(); err != nil {
		return err
	}
	if err = unix.Unlinkat(int(dir.Fd()), name, 0); err != nil {
		return err
	}
	return dir.Sync()
}

func (m move) parentOf(name string) string {
	if m.partFolder != "" && name == m.from {
		return m.partFolder
	}
	return m.folder
}

// Verify bytes and capture the identity of each original before any moves.
// On restart verify the same inode at the position dictated by the journal.
func (q *Queue) verifyMove(m move, name string) (Identity, error) {
	dir, err := q.lib.parent(m.parentOf(name)+"/"+name, false)
	if err != nil {
		return Identity{}, err
	}
	defer dir.Close()
	f, err := openRegular(dir, name, unix.O_RDONLY)
	if err != nil {
		return Identity{}, err
	}
	defer f.Close()
	id, err := identity(f)
	if err != nil || m.owner.Inode != 0 && id != m.owner {
		return id, ErrConflict
	}
	it := Item{File: m.file}
	h := newDigest(it)
	n, err := io.Copy(h, f)
	if err != nil {
		return id, err
	}
	if n != m.file.Size || checkDigest(h, it) != nil {
		return id, ErrConflict
	}
	return id, nil
}

func (q *Queue) persistSwap(e *entry, j Job, commit bool) error {
	// Detached copy: observers may hold the previous immutable journal.
	if j.Journal != nil {
		v := *j.Journal
		j.Journal = &v
	}
	err := q.catalog.write(func(tx *sql.Tx) error {
		if commit {
			if err := install(tx, j.manifest()); err != nil {
				return err
			}
			if j.Repair == nil {
				if _, err := tx.Exec("UPDATE models SET ignored_sha=NULL WHERE folder_key=?", folded(j.Base.Folder)); err != nil {
					return err
				}
			}
		}
		return saveSnapshot(tx, j)
	})
	if err != nil {
		return err
	}
	if commit {
		// A recurrence of the same fault after repair is a new occurrence.
		q.catalog.notifications.publish("verify:"+j.Base.Folder, "ok", Event{})
	}
	q.mu.Lock()
	e.Job = j
	q.notify()
	q.mu.Unlock()
	return nil
}

func (q *Queue) beginSwap(e *entry, j *Job, steps []move) error {
	old := fileMap(j.Base.selection().Files)
	for _, it := range j.Items {
		damage, _ := j.damage(it.File.Path)
		if _, ok := old[it.File.Path]; !ok || damage.Kind == missingFile {
			if _, err := q.newDestination(it.Destination); err != nil {
				return err
			}
		} else if it.Reused {
			if err := q.lib.verifyFile(it, false); err != nil {
				return err
			}
		}
	}
	for i := 1; i < len(steps)-1; i++ {
		m := &steps[i]
		id, err := q.verifyMove(*m, m.from)
		if err != nil {
			return err
		}
		m.owner = id
	}
	raw, err := j.manifest().encode()
	if err != nil {
		return err
	}
	notice, doc := &steps[0], &steps[len(steps)-1]
	doc.owner, err = q.createDocument(*doc, raw)
	if err != nil {
		return err
	}
	notice.owner, err = q.createDocument(*notice, []byte(maintenance))
	if err == nil {
		for _, m := range steps {
			j.Journal.Owners = append(j.Journal.Owners, m.owner)
		}
		j.State = Swapping
		err = q.persistSwap(e, *j, false)
	}
	if err != nil {
		q.unlinkOwned(doc.folder, doc.from, doc.owner)
		if notice.owner.Inode != 0 {
			q.unlinkOwned(notice.folder, notice.from, notice.owner)
		}
	}
	return err
}

// A crash after rename but before directory sync or checkpoint leaves the
// intended inode at the other name. Never overwrite an unexpected occupant.
func (q *Queue) moveFile(m move, reverse bool) error {
	from, to := m.from, m.to
	if reverse {
		from, to = to, from
	}
	dir, err := q.lib.parent(m.parentOf(from)+"/"+from, false)
	if err != nil {
		return err
	}
	defer dir.Close()
	target := dir
	if m.parentOf(from) != m.parentOf(to) {
		target, err = q.lib.parent(m.parentOf(to)+"/"+to, !reverse)
		if err != nil {
			return err
		}
		defer target.Close()
	}
	f, err := owned(dir, from, m.owner, unix.O_RDONLY)
	if err != nil {
		return err
	}
	defer f.Close()
	if !m.backup {
		mode := os.FileMode(0664)
		if reverse {
			mode = 0600
		}
		if err = f.Chmod(mode); err != nil {
			return err
		}
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = q.lib.check(); err != nil {
		return err
	}
	check, err := owned(dir, from, m.owner, unix.O_PATH)
	if err != nil {
		return err
	}
	check.Close()
	fd := int(dir.Fd())
	if err = q.rename(fd, from, int(target.Fd()), to, unix.RENAME_NOREPLACE); err != nil {
		return err
	}
	if target != dir {
		if err = target.Sync(); err != nil {
			return err
		}
	}
	return dir.Sync()
}

func (q *Queue) reconcile(j *Job, steps []move) error {
	journal := j.Journal
	if journal.Intent {
		i, delta := journal.Done, 1
		if journal.Reverse {
			i--
			delta = -1
		}
		if i < 0 || i >= len(steps) {
			return ErrState
		}
		m := steps[i]
		from, to := m.from, m.to
		if journal.Reverse {
			from, to = to, from
		}
		dir, err := q.lib.parent(m.parentOf(from)+"/"+from, false)
		if err != nil {
			return err
		}
		defer dir.Close()
		f, err := owned(dir, from, m.owner, unix.O_PATH)
		if errors.Is(err, os.ErrNotExist) {
			target := dir
			if m.parentOf(from) != m.parentOf(to) {
				target, err = q.lib.parent(m.parentOf(to)+"/"+to, false)
				if err != nil {
					return err
				}
				defer target.Close()
				if err = target.Sync(); err != nil {
					return err
				}
			}
			f, err = owned(target, to, m.owner, unix.O_PATH)
			journal.Done += delta
		}
		if err != nil {
			return err
		}
		f.Close()
		if err = dir.Sync(); err != nil {
			return err
		}
		journal.Intent = false
	}
	for i, m := range steps {
		name := m.from
		if i < journal.Done {
			name = m.to
		}
		if _, err := q.verifyMove(m, name); err != nil {
			return err
		}
	}
	return nil
}

type SwapResult struct {
	ID, Folder, Problem, Detail string
	DelayedSpace                bool
}

func (q *Queue) swap(id string, reverse bool) (bool, error) {
	q.mu.Lock()
	e := q.jobs[id]
	if q.closed || e == nil || !protected(e.State) || e.stop != nil || e.Base == nil {
		q.mu.Unlock()
		return false, ErrState
	}
	key := folded(e.Base.Folder)
	if q.planning[key] {
		q.mu.Unlock()
		return false, ErrState
	}
	q.planning[key] = true
	q.planners.Add(1)
	j := e.Job
	q.mu.Unlock()
	defer func() { q.mu.Lock(); delete(q.planning, key); q.mu.Unlock(); q.planners.Done() }()

	if err := q.lib.check(); err != nil {
		return false, err
	}
	if j.State == Staged {
		if reverse {
			return false, ErrState
		}
		free, err := q.free()
		if err != nil {
			return false, err
		}
		j.Journal = &SwapJournal{Token: randomID(), FreeBefore: free}
	} else {
		copy := *j.Journal
		j.Journal = &copy
		if reverse && j.State == Cleaning || !reverse && copy.Reverse && j.State != Cleaning {
			return false, ErrState
		}
	}
	steps, err := moves(j)
	if err != nil {
		return false, err
	}
	journal := j.Journal
	if j.State == Staged {
		if err = q.beginSwap(e, &j, steps); err != nil {
			return false, err
		}
	} else {
		if len(journal.Owners) != len(steps) || journal.Done < 0 || journal.Done > len(steps) {
			return false, ErrState
		}
		for i := range steps {
			steps[i].owner = journal.Owners[i]
		}
		if j.State == Swapping {
			if err = q.reconcile(&j, steps); err != nil {
				return false, err
			}
			journal.Reverse = reverse
			if err = q.persistSwap(e, j, false); err != nil {
				return false, err
			}
		}
	}
	if j.State == Swapping {
		end, delta := len(steps), 1
		if reverse {
			end, delta = 0, -1
		}
		for journal.Done != end {
			i := journal.Done
			if reverse {
				i--
			}
			journal.Intent = true
			if err = q.persistSwap(e, j, false); err != nil {
				return false, err
			}
			if err = q.moveFile(steps[i], reverse); err != nil {
				return false, err
			}
			journal.Done += delta
			journal.Intent = false
			if err = q.persistSwap(e, j, false); err != nil {
				return false, err
			}
		}
		if err = q.lib.check(); err != nil {
			return false, err
		}
		j.State = Cleaning
		if err = q.persistSwap(e, j, !reverse); err != nil {
			return false, err
		}
	}
	// The database decision is now final. Only retry owned cleanup.
	var released uint64
	if journal.Reverse {
		for _, m := range []move{steps[len(steps)-1], steps[0]} {
			if err = q.unlinkOwned(m.folder, m.from, m.owner); err != nil {
				return false, err
			}
		}
		j.State = Staged
	} else {
		for _, m := range steps {
			if m.backup {
				if err = q.unlinkOwned(m.folder, m.to, m.owner); err != nil {
					return false, err
				}
				if m.file.Path != "" {
					released += uint64(m.file.Size)
				}
			}
		}
		if err = q.unlinkOwned(steps[0].folder, steps[0].to, steps[0].owner); err != nil {
			return false, err
		}
		j.State = Complete
		j.Items = slices.Clone(j.Items)
		for i := range j.Items {
			j.Items[i].Published = !j.Items[i].Reused
			j.Items[i].RootPart = false
		}
		j.Base = nil
		j.Repair = nil
	}
	j.Journal = nil
	if err = q.persistSwap(e, j, false); err != nil {
		return false, err
	}
	free, err := q.free()
	return released > 0 && (err != nil || free < journal.FreeBefore || free-journal.FreeBefore < released), nil
}

// Swap exactly the reviewed job IDs. A later arrival is never included.
// A failure stops the batch. Earlier successes and later stages stand.
func (q *Queue) Swap(ids []string, reverse bool) []SwapResult {
	var out []SwapResult
	stopped := false
	for _, id := range ids {
		result := SwapResult{ID: id}
		q.mu.Lock()
		if e := q.jobs[id]; e != nil {
			result.Folder = modelDir(e.Revision)
		}
		q.mu.Unlock()
		if stopped {
			result.Problem = "Skipped because an earlier swap stopped. Review this model again."
		} else {
			delayed, err := q.swap(id, reverse)
			q.catalog.notifications.reschedule()
			if err != nil {
				q.mu.Lock()
				if e := q.jobs[id]; e != nil {
					q.catalog.notifications.interrupted(e.Job)
				}
				q.mu.Unlock()
				stopped = true
				result.Problem = "The swap stopped. Keep the model closed, check storage and review its status below."
				result.Detail = err.Error()
			}
			result.DelayedSpace = delayed
		}
		out = append(out, result)
	}
	return out
}
