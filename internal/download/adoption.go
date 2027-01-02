package download

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path"
	"strings"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"golang.org/x/sys/unix"
)

var ErrImportChanged = errors.New("import changed since identification")

// The catalog is private. Only server-generated paths and evidence enter the
// journal. A restart may see either side of any rename, including the manifest.
type adoption struct {
	Job             Job
	Moves           map[string]sourceFile
	Cache, Snapshot string
}

func (q *Queue) AdoptImport(name, token string, local bool) error {
	b := &q.inbox
	b.Lock()
	r, ok := b.list.Results[name]
	if !ok || r.Token != token || !local && r.Commit == "" {
		b.Unlock()
		return ErrState
	}
	delete(b.list.Results, name)
	b.Unlock()
	rev := hub.Revision{Repo: r.Repo, Ref: r.Ref, SHA: r.Commit, RefKind: "branch"}
	if local {
		if r.Commit != "" {
			return ErrState
		}
		rev.RefKind = "local"
		rev.SHA = randomID() + randomID()[:8]
	}
	folder := modelDir(rev)
	if !q.claim(Manifest{Folder: folder, Revision: rev}) {
		return ErrState
	}
	defer q.releaseClaim(folder)
	s := hub.Selection{Revision: rev, Files: r.Files}
	sources := map[string]sourceFile{}
	seen := map[string]bool{}
	for i, f := range r.Files {
		src := r.sources[i]
		if src.Link != "" {
			target, e := q.readLink(src.Link)
			if e != nil || path.Join(path.Dir(src.Link), target) != src.Source {
				return ErrImportChanged
			}
		}
		if seen[src.Source] || q.checkSource(src) != nil {
			return ErrImportChanged
		}
		seen[src.Source] = true
		sources[f.Path] = src
		s.Explicit = append(s.Explicit, f.Path)
	}
	j, e := q.prepareImport(s, r.tree)
	if e != nil {
		return e
	}
	a := adoption{Job: j, Moves: map[string]sourceFile{}}
	if r.Snapshot != "" {
		a.Cache = "_import/" + name
		a.Snapshot = r.Snapshot
	}
	for _, it := range j.Items {
		if it.Reused {
			continue
		}
		src, ok := sources[it.File.Path]
		if !ok {
			return ErrConflict
		}
		a.Moves[it.Destination] = src
	}
	if a.Cache != "" {
		if err := q.checkOtherSnapshots(a); err != nil {
			return err
		}
	}
	return q.commitAdoption(a)
}

func (q *Queue) checkSource(s sourceFile) error {
	d, e := q.lib.parent(s.Source, false)
	if e != nil {
		return e
	}
	defer d.Close()
	return checkName(d, path.Base(s.Source), s.ID, s.Stamp)
}

func (q *Queue) AcceptLocal(folder, id string) error {
	m, e := q.catalog.Installed(folder)
	if e != nil || m == nil || m.Folder != folder || m.Library != q.lib.id || !q.claim(*m) {
		return ErrState
	}
	defer q.releaseClaim(folder)
	var raw []byte
	var report Report
	e = q.catalog.db.QueryRow("SELECT result FROM verification JOIN models USING(folder_key) WHERE folder=?", folder).Scan(&raw)
	if e != nil || json.Unmarshal(raw, &report) != nil || report.ID != id || report.Problem != "" || len(report.Bad) == 0 || report.SHA != m.Revision.SHA {
		return ErrState
	}
	if e = q.catalog.checkMappings(*m); e != nil {
		return e
	}
	dir, e := q.lib.parent(folder+"/"+manifestName, false)
	if e != nil {
		return e
	}
	disk, e := readDocument(dir, manifestName)
	dir.Close()
	if e != nil || !matchesManifest(disk, m) {
		return ErrConflict
	}
	damage := map[string]Damage{}
	for _, bad := range report.Bad {
		damage[bad.Path] = bad
	}
	r := m.Revision
	r.RefKind = "local"
	r.SHA = randomID() + randomID()[:8]
	j := Job{Revision: r, Library: q.lib.id}
	var checked []sourceFile
	for _, it := range m.Files {
		src, f, e := q.fingerprint(it.Destination)
		if e != nil {
			return e
		}
		expected := it.File
		if bad, ok := damage[it.Path]; ok {
			if bad.Owner != src.ID {
				return ErrConflict
			}
			expected = bad.Actual
		}
		hash := f.Hash
		if expected.Algorithm == "git-sha1" {
			hash = src.Git
		}
		if expected.Size != f.Size || expected.Hash != hash {
			return ErrConflict
		}
		f.Path = it.Path
		checked = append(checked, src)
		j.Items = append(j.Items, Item{File: f, Destination: it.Destination, Reused: true})
		j.Explicit = append(j.Explicit, it.Path)
	}
	for _, src := range checked {
		if e = q.checkSource(src); e != nil {
			return e
		}
	}
	return q.commitAdoption(adoption{Job: j})
}

func (q *Queue) commitAdoption(a adoption) error {
	raw, e := json.Marshal(a)
	if e != nil {
		return e
	}
	folder := modelDir(a.Job.Revision)
	if _, e = q.catalog.db.Exec("INSERT INTO adoption VALUES(?,?)", folder, raw); e != nil {
		return e
	}
	moved := false
	e = q.applyAdoption(a, false, &moved)
	if e != nil {
		if !moved {
			_, drop := q.catalog.db.Exec("DELETE FROM adoption WHERE folder=?", folder)
			return errors.Join(e, drop)
		}
		// Keep incomplete folders unavailable until recovery on reopen.
		q.mu.Lock()
		q.planning[folded(folder)] = true
		q.interrupted[folded(folder)] = true
		q.mu.Unlock()
	}
	return e
}
func (q *Queue) resumeAdoptions() error {
	rows, e := q.catalog.db.Query("SELECT intent FROM adoption")
	if e != nil {
		return e
	}
	var pending []adoption
	for rows.Next() {
		var raw []byte
		var a adoption
		if rows.Scan(&raw) != nil || json.Unmarshal(raw, &a) != nil || a.Job.Library != q.lib.id {
			rows.Close()
			return ErrConflict
		}
		pending = append(pending, a)
	}
	rows.Close()
	if e = rows.Err(); e != nil {
		return e
	}
	for _, a := range pending {
		var moved bool
		if e = q.applyAdoption(a, true, &moved); e != nil {
			return e
		}
	}
	return nil
}
func (q *Queue) applyAdoption(a adoption, replay bool, moved *bool) error {
	m := a.Job.manifest()
	raw, e := m.encode()
	if e != nil {
		return e
	}
	if _, e = decodeManifest(raw, m.Folder); e != nil {
		return e
	}
	for _, it := range a.Job.Items {
		src, move := a.Moves[it.Destination]
		if !move {
			if replay {
				if e = q.lib.verifyFile(it, true); e != nil {
					return e
				}
			}
			continue
		}
		if replay && q.alreadyMoved(src, it) {
			continue
		}
		if e = q.moveImport(src, it.Destination, moved); e != nil {
			return e
		}
	}
	*moved = true
	if e = q.publishManifest(a.Job); e != nil {
		return e
	}
	if e = q.catalog.write(func(tx *sql.Tx) error {
		if err := install(tx, m); err != nil {
			return err
		}
		_, err := tx.Exec("DELETE FROM adoption WHERE folder=?", m.Folder)
		return err
	}); e != nil {
		return e
	}
	if a.Cache != "" {
		q.tidyCache(a)
	}
	return nil
}
func (q *Queue) alreadyMoved(s sourceFile, it Item) bool {
	d, e := q.lib.parent(it.Destination, false)
	if e != nil {
		return false
	}
	defer d.Close()
	f, e := owned(d, path.Base(it.Destination), s.ID, unix.O_PATH)
	if e != nil {
		return false
	}
	f.Close()
	return q.lib.verifyFile(it, true) == nil
}

func (q *Queue) moveImport(s sourceFile, dest string, moved *bool) error {
	from, e := q.lib.parent(s.Source, false)
	if e != nil {
		return e
	}
	defer from.Close()
	to, e := q.lib.parent(dest, true)
	if e != nil {
		return e
	}
	defer to.Close()
	old, next := path.Base(s.Source), path.Base(dest)
	f, e := owned(from, old, s.ID, unix.O_RDONLY)
	if e != nil {
		return e
	}
	defer f.Close()
	if e = f.Sync(); e != nil {
		return e
	}
	if e = q.lib.check(); e != nil {
		return e
	}
	if e = checkName(from, old, s.ID, s.Stamp); e != nil {
		return errors.Join(ErrImportChanged, e)
	}
	if e = q.rename(int(from.Fd()), old, int(to.Fd()), next, unix.RENAME_NOREPLACE); e != nil {
		return e
	}
	*moved = true
	post, e := stamp(f)
	expected := s.Stamp
	expected.Changed = post.Changed
	if e != nil || post != expected || checkName(to, next, s.ID, post) != nil {
		if q.lib.check() == nil {
			_ = unix.Renameat2(int(to.Fd()), next, int(from.Fd()), old, unix.RENAME_NOREPLACE)
		}
		return ErrConflict
	}
	if e = to.Sync(); e != nil {
		return e
	}
	return from.Sync()
}

// Never recursively remove a client directory. Quarantine individual snapshot
// links, check the pinned symlink and target again, then prune empty parents.
func (q *Queue) tidyCache(a adoption) {
	for _, s := range a.Moves {
		if s.Link == "" {
			continue
		}
		target, e := q.readLink(s.Link)
		if e != nil || path.Clean(path.Join(path.Dir(s.Link), target)) != s.Source {
			continue
		}
		if q.removeLink(s.Link, target) {
			q.pruneImport(path.Dir(s.Link), a.Cache)
		}
	}
	ref := a.Cache + "/refs/main"
	d, e := q.lib.parent(ref, false)
	if e == nil {
		f, e := openRegular(d, "main", unix.O_RDONLY)
		if e == nil {
			id, err := identity(f)
			buf := make([]byte, 43)
			n, _ := f.Read(buf)
			f.Close()
			if err == nil && (string(buf[:n]) == a.Snapshot || string(buf[:n]) == a.Snapshot+"\n") {
				_ = q.cleanupOwned(path.Dir(ref), "main", id, &deleteContent{manifest: buf[:n]})
			}
		}
		d.Close()
	}
	for _, sub := range []string{"refs", "blobs", "snapshots"} {
		q.pruneImport(a.Cache+"/"+sub, a.Cache)
	}
}
func (q *Queue) removeLink(src, target string) bool {
	d, e := q.lib.parent(src, false)
	if e != nil {
		return false
	}
	defer d.Close()
	name := path.Base(src)
	fd := int(d.Fd())
	f, e := openChild(d, name, unix.O_PATH, 0)
	if e != nil {
		return false
	}
	defer f.Close()
	before, e := statFD(int(f.Fd()))
	if e != nil || before.Mode&unix.S_IFMT != unix.S_IFLNK || before.Nlink != 1 {
		return false
	}
	temp := ".hfmm-" + randomID() + ".remove"
	if q.lib.check() != nil || unix.Renameat2(fd, name, fd, temp, unix.RENAME_NOREPLACE) != nil {
		return false
	}
	var st unix.Stat_t
	got, err := q.readLink(path.Dir(src) + "/" + temp)
	if err != nil || got != target || unix.Fstatat(fd, temp, &st, unix.AT_SYMLINK_NOFOLLOW) != nil || st.Ino != before.Ino || q.lib.check() != nil || unix.Unlinkat(fd, temp, 0) != nil {
		_ = unix.Renameat2(fd, temp, fd, name, unix.RENAME_NOREPLACE)
		return false
	}
	return d.Sync() == nil
}
func (q *Queue) pruneImport(dir, root string) {
	for dir == root || strings.HasPrefix(dir, root+"/") {
		d, e := q.lib.parent(dir, false)
		if e != nil {
			return
		}
		e = q.removeEmptyDirectory(d, path.Base(dir))
		d.Close()
		if e != nil {
			return
		}
		dir = path.Dir(dir)
	}
}

// A newer commit may extend a library only if it still describes every
// installed byte. Validate all existing files before the first source move.
func (q *Queue) prepareImport(s hub.Selection, tree map[string]hub.File) (Job, error) {
	folder := modelDir(s.Revision)
	old, e := q.catalog.Installed(folder)
	if e != nil {
		return Job{}, e
	}
	if old == nil {
		return q.prepare(s)
	}
	if old.Library != q.lib.id || old.Revision.Ref != s.Revision.Ref || old.Revision.Repo != s.Revision.Repo || (old.Revision.RefKind == "local") != (s.Revision.RefKind == "local") {
		return Job{}, ErrConflict
	}
	if e = q.catalog.checkMappings(*old); e != nil {
		return Job{}, e
	}
	dir, e := q.lib.parent(folder+"/"+manifestName, false)
	if e != nil {
		return Job{}, e
	}
	raw, e := readDocument(dir, manifestName)
	dir.Close()
	if e != nil || !matchesManifest(raw, old) {
		return Job{}, ErrConflict
	}
	prior := map[string]hub.File{}
	merged := old.selection()
	merged.Revision = s.Revision
	merged.Explicit = union(merged.Explicit, s.Explicit)
	for _, f := range old.Files {
		if tree != nil && tree[f.Path] != f.File {
			return Job{}, ErrConflict
		}
		prior[f.Path] = f.File
	}
	for _, f := range s.Files {
		if prev, ok := prior[f.Path]; ok {
			if prev != f {
				return Job{}, ErrConflict
			}
		} else {
			merged.Files = append(merged.Files, f)
		}
	}
	items, e := plan(merged)
	if e != nil {
		return Job{}, e
	}
	for i, it := range items {
		if _, ok := prior[it.File.Path]; ok {
			if e = q.lib.verifyFile(it, true); e != nil {
				return Job{}, errors.Join(ErrConflict, e)
			}
			items[i].Reused = true
		} else {
			d, err := q.lib.parent(it.Destination, false)
			if err == nil {
				err = absent(d, path.Base(it.Destination))
				d.Close()
			}
			if err != nil && !errors.Is(err, unix.ENOENT) {
				return Job{}, err
			}
		}
	}
	return Job{Library: q.lib.id, Revision: merged.Revision, ChoiceIDs: merged.ChoiceIDs, Explicit: merged.Explicit, Items: items}, nil
}

// A blob shared across snapshots cannot become two plain files without
// copying. Refuse before moving anything, leaving the other snapshots usable.
func (q *Queue) checkOtherSnapshots(a adoption) error {
	base := a.Cache + "/snapshots"
	d, e := openChild(q.lib.dir, base, unix.O_DIRECTORY|unix.O_RDONLY, 0)
	if e != nil {
		return e
	}
	names, e := d.Readdirnames(-1)
	d.Close()
	if e != nil {
		return e
	}
	blobs := map[string]bool{}
	for _, s := range a.Moves {
		blobs[s.Source] = true
	}
	for _, n := range names {
		if n == a.Snapshot || !isHash(n, 40) {
			continue
		}
		if e = q.checkSnapshotLinks(base+"/"+n, blobs); e != nil {
			return e
		}
	}
	return nil
}

func (q *Queue) checkSnapshotLinks(dir string, blobs map[string]bool) error {
	d, e := openChild(q.lib.dir, dir, unix.O_DIRECTORY|unix.O_RDONLY, 0)
	if e != nil {
		return e
	}
	names, e := d.Readdirnames(-1)
	d.Close()
	if e != nil {
		return e
	}
	for _, n := range names {
		p := dir + "/" + n
		target, err := q.readLink(p)
		if err == nil {
			if blobs[path.Join(dir, target)] {
				return ErrConflict
			}
		} else if errors.Is(err, unix.EINVAL) {
			if e = q.checkSnapshotLinks(p, blobs); e != nil {
				return e
			}
		} else {
			return err
		}
	}
	return nil
}

func (q *Queue) removeEmptyDirectory(d *os.File, name string) error {
	f, e := openChild(d, name, unix.O_DIRECTORY|unix.O_RDONLY, 0)
	if e != nil {
		return e
	}
	defer f.Close()
	if entries, err := f.Readdirnames(-1); err != nil || len(entries) > 0 {
		return ErrConflict
	}
	st, e := statFD(int(f.Fd()))
	if e != nil {
		return e
	}
	if e = q.lib.check(); e != nil {
		return e
	}
	fd := int(d.Fd())
	hidden := ".hfmm-" + randomID() + ".remove"
	if e = unix.Renameat2(fd, name, fd, hidden, unix.RENAME_NOREPLACE); e != nil {
		return e
	}
	var now unix.Stat_t
	if unix.Fstatat(fd, hidden, &now, unix.AT_SYMLINK_NOFOLLOW) != nil || now.Ino != st.Ino || q.lib.check() != nil || unix.Unlinkat(fd, hidden, unix.AT_REMOVEDIR) != nil {
		return q.restoreChanged(d, name, hidden, ErrConflict)
	}
	return d.Sync()
}
