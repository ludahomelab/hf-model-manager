package download

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path"
	"reflect"
	"slices"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"golang.org/x/sys/unix"
)

var (
	ErrDeleteJob         = errors.New("unfinished job")
	ErrDeleteStage       = errors.New("staged work")
	ErrDeleteSwap        = errors.New("interrupted swap")
	ErrDeleteBusy        = errors.New("folder busy")
	ErrDeleteChanged     = errors.New("delete review changed")
	ErrDeleteInterrupted = errors.New("deletion interrupted")
)

// A pending row survives a restart. Completion and removal of the installed
// rows commit together. Keep only a small receipt after completion.
const schemaV6 = `CREATE TABLE deletions (
 folder_key TEXT PRIMARY KEY, folder TEXT NOT NULL, library TEXT NOT NULL,
 journal BLOB, next INTEGER NOT NULL DEFAULT 0, completed INTEGER
);
PRAGMA user_version=6;`

// Positions always refer to the validated catalog manifest, with its own
// file last. A path from a request or journal never authorizes an unlink.
type deleteJournal struct {
	Manifest [32]byte
	Owners   []Identity
	Stamps   []fileStamp
	Dirs     map[string]Identity
	Before   uint64
	Bytes    int64
}

type DeleteFile struct {
	Path string
	Size int64
}
type QuarantineRecovery struct {
	Original, Hidden string
	owner            Identity
	stamp            fileStamp
	digest           string
}

type DeletePlan struct {
	Recovery    *QuarantineRecovery `json:",omitempty"`
	Folder, SHA string
	Files       []DeleteFile
	Bytes       int64
	Unknown     []string
	Resume      bool
	journal     deleteJournal
	next        int
	pending     quarantineStep
	moved       bool
	upgrade     bool
}
type DeleteResult struct {
	Folder       string
	Unknown      []string
	DelayedSpace bool
}

func (q *Queue) loadDeletions() error {
	q.deleting = map[string]string{}
	rows, err := q.catalog.db.Query("SELECT folder FROM deletions WHERE completed IS NULL AND library=?", q.lib.id)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var folder string
		if err := rows.Scan(&folder); err != nil {
			return err
		}
		q.deleting[folded(folder)] = folder
	}
	return rows.Err()
}

func (q *Queue) Deleting() []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	var folders []string
	for _, folder := range q.deleting {
		folders = append(folders, folder)
	}
	slices.Sort(folders)
	return folders
}

func (q *Queue) claimDelete(folder string) error {
	key := folded(folder)
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed || q.planning[key] {
		return ErrDeleteBusy
	}
	for _, j := range q.jobs {
		if folded(modelDir(j.Revision)) != key {
			continue
		}
		switch j.State {
		case Complete, Canceled:
			continue
		case Staged:
			return ErrDeleteStage
		case Swapping, Cleaning:
			return ErrDeleteSwap
		case Publishing, Recovery, Canceling:
			return ErrDeleteBusy
		default:
			return ErrDeleteJob
		}
	}
	q.planning[key] = true
	q.planners.Add(1)
	return nil
}

// Require agreement with both the installed manifest and the normalized
// file table. The latter is removed by SQLite's foreign key cascade.
func (c *Catalog) checkMappings(m Manifest) error {
	rows, err := c.db.Query("SELECT path,destination,size,algorithm,digest FROM files WHERE folder_key=?", folded(m.Folder))
	if err != nil {
		return err
	}
	defer rows.Close()
	want := make(map[string]Mapping, len(m.Files))
	for _, f := range m.Files {
		want[f.Path] = f
	}
	for rows.Next() {
		var f Mapping
		if err := rows.Scan(&f.Path, &f.Destination, &f.Size, &f.Algorithm, &f.Hash); err != nil {
			return err
		}
		if got, ok := want[f.Path]; !ok || got != f {
			return ErrDeleteChanged
		}
		delete(want, f.Path)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(want) != 0 {
		return ErrDeleteChanged
	}
	return nil
}

// InstalledFolder identifies the local copy of the exact revision on a details page.
func (q *Queue) InstalledFolder(r hub.Revision) (string, error) {
	m, err := q.catalog.Installed(modelDir(r))
	if err != nil || m == nil || m.Library != q.lib.id || m.Revision.SHA != r.SHA {
		return "", err
	}
	return m.Folder, nil
}

func (q *Queue) PreviewDelete(folder string) (DeletePlan, error) {
	if err := q.claimDelete(folder); err != nil {
		return DeletePlan{}, err
	}
	defer q.releaseClaim(folder)
	p, _, err := q.deletePlan(folder)
	return p, err
}

type quarantineStep struct {
	Token string
	After *fileStamp
}

func (step quarantineStep) name() string { return ".hfmm-" + step.Token + ".remove" }

func (q *Queue) deletePlan(folder string) (DeletePlan, *Manifest, error) {
	p := DeletePlan{Folder: folder}
	m, err := q.catalog.Installed(folder)
	if m != nil && m.Library != q.lib.id {
		return p, nil, ErrStorage
	}
	if err != nil || m == nil {
		return p, nil, ErrDeleteChanged
	}
	if err = q.catalog.checkMappings(*m); err != nil {
		return p, nil, err
	}
	raw, err := m.encode()
	if err != nil {
		return p, nil, err
	}
	p.SHA = m.Revision.SHA
	j := &p.journal
	if err = q.lib.check(); err != nil {
		return p, nil, err
	}
	var saved, step []byte
	err = q.catalog.db.QueryRow("SELECT journal,next,quarantine FROM deletions WHERE folder_key=? AND library=? AND completed IS NULL", folded(folder), m.Library).Scan(&saved, &p.next, &step)
	n := len(m.Files)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		j.Manifest = sha256.Sum256(raw)
		j.Owners = make([]Identity, n+1)
		j.Dirs = map[string]Identity{}
	case err != nil:
		return p, nil, err
	default:
		p.Resume = true
		if json.Unmarshal(saved, j) != nil || j.Manifest != sha256.Sum256(raw) || len(j.Owners) != n+1 || p.next < 0 || p.next > n+1 {
			return p, nil, ErrDeleteChanged
		}
	}
	if step != nil && (json.Unmarshal(step, &p.pending) != nil || !isHash(p.pending.Token, 32)) {
		return p, nil, ErrDeleteChanged
	}
	// Upgrade v6 journals only after reviewing the surviving files again.
	legacy := j.Stamps == nil
	p.upgrade = p.Resume && legacy
	if legacy {
		j.Stamps = make([]fileStamp, n+1)
	}
	if len(j.Stamps) != n+1 {
		return p, nil, ErrDeleteChanged
	}
	for i := p.next; i <= n; i++ {
		f := DeleteFile{Path: path.Join(folder, manifestName), Size: int64(len(raw))}
		if i < n {
			f = DeleteFile{m.Files[i].Destination, m.Files[i].Size}
		}
		if i == p.next && p.pending.Token != "" {
			if legacy {
				return p, nil, ErrDeleteChanged
			}
			st, moved, e := q.reconcileHidden(&p, f.Path, expectedContent(m, raw, i))
			if e != nil {
				return p, nil, e
			}
			if p.Recovery != nil {
				return p, m, nil
			}
			if moved {
				p.moved = true
				j.Stamps[i] = st
				p.Files = append(p.Files, f)
				p.Bytes += f.Size
				continue
			}
		}
		id, st, err := q.deleteIdentity(f, m, i == n)
		if errors.Is(err, os.ErrNotExist) && (i < n || p.Resume) {
			continue
		}
		if err != nil {
			return p, nil, err
		}
		if p.Resume && j.Owners[i] != id {
			return p, nil, ErrDeleteChanged
		}
		if !legacy && j.Stamps[i] != st {
			return p, nil, ErrDeleteChanged
		}
		j.Stamps[i] = st
		j.Owners[i] = id
		p.Files = append(p.Files, f)
		p.Bytes += f.Size
	}
	if !p.Resume {
		j.Bytes = p.Bytes
	}
	p.Unknown, err = q.scanRemaining(*m, &p, false)
	if err != nil {
		return p, nil, err
	}
	return p, m, nil
}

func (q *Queue) deleteIdentity(f DeleteFile, m *Manifest, manifest bool) (Identity, fileStamp, error) {
	dir, err := q.lib.parent(f.Path, false)
	if err != nil {
		return Identity{}, fileStamp{}, err
	}
	defer dir.Close()
	name := path.Base(f.Path)
	file, err := openRegular(dir, name, unix.O_PATH)
	if err != nil {
		return Identity{}, fileStamp{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.Size() != f.Size {
		return Identity{}, fileStamp{}, ErrDeleteChanged
	}
	if manifest {
		raw, err := readDocument(dir, name)
		if err != nil || !matchesManifest(raw, m) {
			return Identity{}, fileStamp{}, ErrDeleteChanged
		}
	}
	id, err := identity(file)
	if err != nil {
		return id, fileStamp{}, err
	}
	st, err := stamp(file)
	return id, st, err
}

// Inspect only directories that contain catalogued paths. Unmanaged
// directories are reported as a unit. Never descend into them or links.
// Bottom-up rmdir leaves even a concurrently populated directory intact.
func (q *Queue) scanRemaining(m Manifest, p *DeletePlan, cleanup bool) ([]string, error) {
	dirs := map[string]bool{m.Folder: true}
	for _, f := range m.Files {
		for d := path.Dir(f.Destination); d != m.Folder; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	var order []string
	for d := range dirs {
		order = append(order, d)
	}
	slices.Sort(order)
	slices.Reverse(order)
	managed := map[string]bool{}
	if !cleanup {
		for _, f := range p.Files {
			managed[f.Path] = true
			if p.moved && f.Path == p.Files[0].Path {
				managed[path.Join(path.Dir(f.Path), p.pending.name())] = true
			}
		}
	}
	var kept []string
	for _, d := range order {
		parent, err := q.lib.parent(d, false)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		err = func() error {
			defer parent.Close()
			dir, err := openChild(parent, path.Base(d), unix.O_RDONLY|unix.O_DIRECTORY, 0)
			if errors.Is(err, os.ErrNotExist) {
				if cleanup {
					return parent.Sync()
				}
				return nil
			}
			if err != nil {
				return err
			}
			defer dir.Close()
			st, err := statFD(int(dir.Fd()))
			if err != nil {
				return err
			}
			id := Identity{st.Ino, st.Btime}
			if !p.Resume && !cleanup {
				p.journal.Dirs[d] = id
			}
			if p.journal.Dirs[d] != id {
				return ErrDeleteChanged
			}
			names, err := dir.Readdirnames(-1)
			if err != nil {
				return err
			}
			for _, name := range names {
				child := d + "/" + name
				if !managed[child] && !dirs[child] {
					kept = append(kept, child)
				}
			}
			if !cleanup || len(names) != 0 {
				return nil
			}
			if err = q.lib.check(); err != nil {
				return err
			}
			if err = unix.Unlinkat(int(parent.Fd()), path.Base(d), unix.AT_REMOVEDIR); err != nil {
				return err
			}
			return parent.Sync()
		}()
		if err != nil {
			return nil, err
		}
	}
	slices.Sort(kept)
	return kept, nil
}

// DeleteModel consumes a reviewed plan. Recheck every remaining payload
// before making the first change. No background retries or automatic resume.
func (q *Queue) DeleteModel(review DeletePlan) (DeleteResult, error) {
	result := DeleteResult{Folder: review.Folder}
	if review.Recovery != nil {
		return result, ErrDeleteChanged
	}
	if err := q.claimDelete(review.Folder); err != nil {
		return result, err
	}
	defer q.releaseClaim(review.Folder)
	p, m, err := q.deletePlan(review.Folder)
	if err != nil {
		return result, err
	}
	if !reflect.DeepEqual(p, review) {
		return result, ErrDeleteChanged
	}
	for i, f := range m.Files {
		if i < p.next || p.journal.Owners[i].Inode == 0 {
			continue
		}
		name := path.Base(f.Destination)
		if i == p.next && p.moved {
			continue // Already verified on the pinned quarantine descriptor.
		}
		_, err := q.verifyMove(move{folder: path.Dir(f.Destination), file: f.File, owner: p.journal.Owners[i]}, name)
		if errors.Is(err, os.ErrNotExist) && p.Resume {
			continue
		}
		if err != nil {
			return result, errors.Join(ErrDeleteChanged, err)
		}
	}
	if !p.Resume {
		// Hashing may take a long time. Require the manifest to still agree.
		last := p.Files[len(p.Files)-1]
		id, st, e := q.deleteIdentity(last, m, true)
		if e != nil || st != p.journal.Stamps[len(m.Files)] || id != p.journal.Owners[len(m.Files)] {
			return result, ErrDeleteChanged
		}
		p.journal.Before, err = q.free()
		if err != nil {
			return result, err
		}
		raw, err := json.Marshal(p.journal)
		if err != nil {
			return result, err
		}
		if err = q.lib.check(); err != nil {
			return result, err
		}
		if _, err = q.catalog.db.Exec("INSERT OR REPLACE INTO deletions(folder_key,folder,library,journal) VALUES(?,?,?,?)", folded(p.Folder), p.Folder, m.Library, raw); err != nil {
			return result, err
		}
		q.mu.Lock()
		q.deleting[folded(p.Folder)] = p.Folder
		q.mu.Unlock()
	}
	if p.upgrade {
		raw, e := json.Marshal(p.journal)
		if e != nil {
			return result, e
		}
		if _, e = q.catalog.db.Exec("UPDATE deletions SET journal=? WHERE folder_key=?", raw, folded(p.Folder)); e != nil {
			return result, e
		}
	}
	result.Unknown, err = q.finishDelete(*m, &p)
	if err != nil {
		return result, errors.Join(ErrDeleteInterrupted, err)
	}
	free, err := q.free()
	result.DelayedSpace = err != nil || free < p.journal.Before || free-p.journal.Before < uint64(p.journal.Bytes)
	return result, nil
}

func (q *Queue) finishDelete(m Manifest, p *DeletePlan) ([]string, error) {
	key := folded(p.Folder)
	raw, err := m.encode()
	if err != nil {
		return nil, err
	}
	for i := p.next; i <= len(m.Files); i++ {
		dest := p.Folder + "/" + manifestName
		if i < len(m.Files) {
			dest = m.Files[i].Destination
		}
		owner := p.journal.Owners[i]
		if owner.Inode != 0 {
			if err := q.removePending(p, i, dest, owner, expectedContent(&m, raw, i)); err != nil {
				return nil, err
			}
		}
		if err := q.lib.check(); err != nil {
			return nil, err
		}
		if _, err := q.catalog.db.Exec("UPDATE deletions SET next=?,quarantine=NULL WHERE folder_key=?", i+1, key); err != nil {
			return nil, err
		}
	}
	kept, err := q.scanRemaining(m, p, true)
	if err != nil {
		return nil, err
	}
	if err = q.lib.check(); err != nil {
		return nil, err
	}
	err = q.catalog.write(func(tx *sql.Tx) error {
		r, err := tx.Exec("DELETE FROM models WHERE folder_key=? AND manifest=?", key, raw)
		if err != nil {
			return err
		}
		if n, err := r.RowsAffected(); err != nil || n != 1 {
			return ErrDeleteChanged
		}
		_, err = tx.Exec("UPDATE deletions SET completed=unixepoch(),journal=NULL WHERE folder_key=?", key)
		return err
	})
	if err != nil {
		return nil, err
	}
	q.mu.Lock()
	delete(q.deleting, key)
	q.mu.Unlock()
	return kept, nil
}

func (q *Queue) removePending(p *DeletePlan, i int, dest string, owner Identity, content deleteContent) error {
	dir, err := q.lib.parent(dest, false)
	if errors.Is(err, os.ErrNotExist) && p.Resume {
		return q.lib.check()
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	step := quarantineStep{}
	moved := i == p.next && p.moved
	if i == p.next {
		step = p.pending
	}
	name := path.Base(dest)
	actual := name
	if moved {
		actual = step.name()
	}
	err = checkName(dir, actual, owner, p.journal.Stamps[i])
	if errors.Is(err, os.ErrNotExist) && p.Resume {
		if err = q.lib.check(); err != nil {
			return err
		}
		return dir.Sync()
	}
	if err != nil {
		if moved {
			return q.restoreChanged(dir, name, actual, err)
		}
		return errors.Join(ErrDeleteChanged, err)
	}
	save := func() error {
		raw, err := json.Marshal(step)
		if err != nil {
			return err
		}
		_, err = q.catalog.db.Exec("UPDATE deletions SET quarantine=? WHERE folder_key=? AND next=?", raw, folded(p.Folder), i)
		return err
	}
	if step.Token == "" {
		step.Token = randomID()
		if err = save(); err != nil {
			return err
		}
	}
	return q.quarantine(dir, name, step.name(), owner, p.journal.Stamps[i], moved, &content, func(st fileStamp) error {
		step.After = &st
		return save()
	})
}

func expectedContent(m *Manifest, raw []byte, i int) deleteContent {
	if i == len(m.Files) {
		return deleteContent{manifest: raw}
	}
	return deleteContent{payload: m.Files[i].File}
}

// Reconcile the single outstanding rename before normal review checks.
// Only restore in the recorded directory, and never replace an occupant.
func (q *Queue) reconcileHidden(p *DeletePlan, dest string, c deleteContent) (fileStamp, bool, error) {
	var zero fileStamp
	dir, err := q.lib.parent(dest, false)
	if errors.Is(err, os.ErrNotExist) {
		return zero, false, q.lib.check()
	}
	if err != nil {
		return zero, false, err
	}
	defer dir.Close()
	fd := int(dir.Fd())
	st, err := statFD(fd)
	if err != nil {
		return zero, false, err
	}
	if p.journal.Dirs[path.Dir(dest)] != (Identity{st.Ino, st.Btime}) {
		return zero, false, ErrDeleteChanged
	}
	name, hidden := path.Base(dest), p.pending.name()
	var entry unix.Stat_t
	err = unix.Fstatat(fd, hidden, &entry, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, os.ErrNotExist) {
		return zero, false, q.lib.check()
	}
	if err != nil {
		return zero, false, err
	}
	if entry.Mode&unix.S_IFMT != unix.S_IFREG {
		return zero, false, errors.Join(ErrQuarantineConflict, ErrDeleteChanged)
	}
	if err = unix.Fstatat(fd, name, &entry, unix.AT_SYMLINK_NOFOLLOW); !errors.Is(err, os.ErrNotExist) {
		return zero, false, errors.Join(ErrQuarantineConflict, ErrDeleteChanged, err)
	}
	f, err := openRegular(dir, hidden, unix.O_RDONLY)
	if err != nil {
		return zero, false, err
	}
	defer f.Close()
	id, err := identity(f)
	if err != nil {
		return zero, false, err
	}
	got, err := stamp(f)
	if err != nil {
		return zero, false, err
	}
	want := p.journal.Stamps[p.next]
	want.Changed = got.Changed
	if id == p.journal.Owners[p.next] && got == want && (p.pending.After == nil || got == *p.pending.After) {
		err = c.verifyHidden(dir, f, hidden, id, got)
		if err == nil {
			return got, true, q.lib.check()
		}
		if !errors.Is(err, ErrDigest) && !errors.Is(err, ErrConflict) {
			return zero, false, err
		}
	}
	observed, err := observedContent(dir, f, hidden, id, got)
	if err != nil {
		return zero, false, err
	}
	p.Recovery = &QuarantineRecovery{Original: dest, Hidden: path.Join(path.Dir(dest), hidden), owner: id, stamp: got, digest: observed.payload.Hash}
	return zero, false, q.lib.check()
}

// RestoreQuarantine consumes a restore-only approval. Rebuild the observation
// under the folder claim, including the digest of the changed file.
func (q *Queue) RestoreQuarantine(review DeletePlan) error {
	if review.Recovery == nil {
		return ErrDeleteChanged
	}
	if err := q.claimDelete(review.Folder); err != nil {
		return err
	}
	defer q.releaseClaim(review.Folder)
	p, _, err := q.deletePlan(review.Folder)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(p, review) {
		return ErrDeleteChanged
	}
	recovery := p.Recovery
	dir, err := q.lib.parent(recovery.Original, false)
	if err != nil {
		return err
	}
	defer dir.Close()
	fd := int(dir.Fd())
	st, err := statFD(fd)
	if err != nil {
		return err
	}
	if p.journal.Dirs[path.Dir(recovery.Original)] != (Identity{st.Ino, st.Btime}) {
		return ErrDeleteChanged
	}
	if err = q.lib.check(); err != nil {
		return err
	}
	if err = checkName(dir, p.pending.name(), recovery.owner, recovery.stamp); err != nil {
		return errors.Join(ErrDeleteChanged, err)
	}
	if err = unix.Renameat2(fd, p.pending.name(), fd, path.Base(recovery.Original), unix.RENAME_NOREPLACE); err != nil {
		return errors.Join(ErrQuarantineConflict, err)
	}
	return dir.Sync()
}
