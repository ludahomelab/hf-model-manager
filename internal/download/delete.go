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
	Dirs     map[string]Identity
	Before   uint64
	Bytes    int64
}

type DeleteFile struct {
	Path string
	Size int64
}
type DeletePlan struct {
	Folder, SHA string
	Files       []DeleteFile
	Bytes       int64
	Unknown     []string
	Resume      bool
	journal     deleteJournal
	next        int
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

func (q *Queue) deletePlan(folder string) (DeletePlan, *Manifest, error) {
	p := DeletePlan{Folder: folder}
	m, err := q.catalog.Installed(folder)
	if err != nil || m == nil || m.Library != q.lib.id {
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
	var saved []byte
	err = q.catalog.db.QueryRow("SELECT journal,next FROM deletions WHERE folder_key=? AND library=? AND completed IS NULL", folded(folder), m.Library).Scan(&saved, &p.next)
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
	// A crash can leave one synced unlink ahead of the SQLite cursor.
	for i := p.next; i <= n; i++ {
		f := DeleteFile{Path: path.Join(folder, manifestName), Size: int64(len(raw))}
		if i < n {
			f = DeleteFile{m.Files[i].Destination, m.Files[i].Size}
		}
		id, err := q.deleteIdentity(f, m, i == n)
		if errors.Is(err, os.ErrNotExist) && (i < n || p.Resume && i == p.next) {
			continue
		}
		if err != nil {
			return p, nil, err
		}
		if p.Resume && j.Owners[i] != id {
			return p, nil, ErrDeleteChanged
		}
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

func (q *Queue) deleteIdentity(f DeleteFile, m *Manifest, manifest bool) (Identity, error) {
	dir, err := q.lib.parent(f.Path, false)
	if err != nil {
		return Identity{}, err
	}
	defer dir.Close()
	name := path.Base(f.Path)
	file, err := openRegular(dir, name, unix.O_PATH)
	if err != nil {
		return Identity{}, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.Size() != f.Size {
		return Identity{}, ErrDeleteChanged
	}
	if manifest {
		raw, err := readDocument(dir, name)
		if err != nil || !matchesManifest(raw, m) {
			return Identity{}, ErrDeleteChanged
		}
	}
	return identity(file)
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
		_, err := q.verifyMove(move{folder: path.Dir(f.Destination), file: f.File, owner: p.journal.Owners[i]}, path.Base(f.Destination))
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
		id, e := q.deleteIdentity(last, m, true)
		if e != nil || id != p.journal.Owners[len(m.Files)] {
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
	for i := p.next; i <= len(m.Files); i++ {
		dest := p.Folder + "/" + manifestName
		if i < len(m.Files) {
			dest = m.Files[i].Destination
		}
		owner := p.journal.Owners[i]
		if owner.Inode != 0 {
			if err := q.unlinkOwned(path.Dir(dest), path.Base(dest), owner); err != nil {
				return nil, err
			}
		}
		if _, err := q.catalog.db.Exec("UPDATE deletions SET next=? WHERE folder_key=?", i+1, key); err != nil {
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
	raw, err := m.encode()
	if err != nil {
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
