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
	Source          string
	Previous        *Manifest
	Rollback        bool
	Cleanup         *cacheReview
}

func (q *Queue) AdoptImport(name, token string, local bool) error {
	b := &q.inbox
	if !b.adopt.TryLock() {
		return ErrState
	}
	defer b.adopt.Unlock()
	if q.sourceBusy(name) {
		return ErrAdoptionPending
	}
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
		if seen[src.Source] {
			return ErrImportChanged
		}
		if e := q.checkSource(src); e != nil {
			return errors.Join(ErrImportChanged, e)
		}
		seen[src.Source] = true
		sources[f.Path] = src
		s.Explicit = append(s.Explicit, f.Path)
	}
	j, e := q.prepareImport(s, r.tree)
	if e != nil {
		return e
	}
	a := adoption{Source: name, Cleanup: r.cleanup, Job: j, Moves: map[string]sourceFile{}}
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
	d, e := q.uploadParent(s)
	if e != nil {
		return e
	}
	defer d.Close()
	f, e := owned(d, path.Base(s.Source), s.ID, unix.O_PATH)
	if e != nil {
		return e
	}
	defer f.Close()
	if strings.HasPrefix(s.Source, "_import/") {
		if e = uploadOwner(f); e != nil {
			return e
		}
	}
	now, e := stamp(f)
	if e != nil || now != s.Stamp {
		return errors.Join(ErrConflict, e)
	}
	return nil
}

func (q *Queue) AcceptLocal(folder, id string) error {
	if !q.inbox.adopt.TryLock() {
		return ErrState
	}
	defer q.inbox.adopt.Unlock()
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
	prev, e := q.catalog.Installed(modelDir(a.Job.Revision))
	if e != nil {
		return e
	}
	a.Previous = prev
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
		q.blockAdoption(a, raw)
		return errors.Join(ErrAdoptionPending, e)
	}
	return e
}
func (q *Queue) applyAdoption(a adoption, replay bool, moved *bool) error {
	if a.Cache != "" {
		if e := q.checkOtherSnapshots(a); e != nil {
			return e
		}
	}
	m := a.Job.manifest()
	raw, e := m.encode()
	if e != nil {
		return e
	}
	if _, e = decodeManifest(raw, m.Folder); e != nil {
		return e
	}
	already, e := q.preflightUploads(a, replay)
	if e != nil {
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
		if already[it.Destination] {
			if e = q.finishMove(src, it); e != nil {
				return e
			}
			continue
		}
		if e = q.moveImport(src, it, moved); e != nil {
			return e
		}
	}
	if a.Cache != "" {
		if e = q.checkOtherSnapshots(a); e != nil {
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

// Pin the reviewed directory as well as its file. An inbox client can
// replace an entire subtree while a review is outstanding.
func (q *Queue) uploadParent(s sourceFile) (*os.File, error) {
	d, e := q.lib.parent(s.Source, false)
	if e != nil {
		return nil, e
	}
	v, e := reviewedEntry(d)
	if e != nil || v.ID != s.Parent {
		d.Close()
		return nil, errors.Join(ErrConflict, e)
	}
	return d, nil
}

// Validate all remaining uploads before the first move, including on resume.
// The per-file checks immediately before rename are still mandatory.
func (q *Queue) preflightUploads(a adoption, replay bool) (map[string]bool, error) {
	moved := map[string]bool{}
	for dest, s := range a.Moves {
		atDest, e := q.locateUpload(dest, s)
		if e != nil {
			return nil, errors.Join(ErrImportChanged, e)
		}
		if atDest {
			if !replay {
				return nil, ErrImportChanged
			}
			moved[dest] = true
			continue
		}
		if e = q.checkSource(s); e != nil {
			return nil, errors.Join(ErrImportChanged, e)
		}
	}
	return moved, nil
}

func (q *Queue) moveImport(s sourceFile, it Item, moved *bool) error {
	dest := it.Destination
	from, e := q.uploadParent(s)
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
	if e = uploadOwner(f); e != nil {
		return e
	}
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
	prior := *moved
	*moved = true
	if e = q.verifyPublished(to, f, next, s, it.File); e != nil {
		// Only restore to a vacant source. Keep the journal if either entry
		// cannot be made durable or another upload occupies the source.
		if q.lib.check() == nil && unix.Renameat2(int(to.Fd()), next, int(from.Fd()), old, unix.RENAME_NOREPLACE) == nil && from.Sync() == nil && to.Sync() == nil {
			*moved = prior
		}
		return errors.Join(ErrImportChanged, e)
	}
	return errors.Join(to.Sync(), from.Sync())
}

func (q *Queue) verifyPublished(dir, f *os.File, name string, s sourceFile, file hub.File) error {
	post, e := stamp(f)
	want := s.Stamp
	want.Changed = post.Changed
	if e != nil || post != want || checkName(dir, name, s.ID, post) != nil {
		return ErrConflict
	}
	// A non-root service cannot take ownership of another uploader's inode.
	// Require SMB to map uploads to the service account.
	if e = uploadOwner(f); e != nil {
		return e
	}
	if e = f.Chmod(q.publishMode); e != nil {
		return e
	}
	post, e = stamp(f)
	want.Changed = post.Changed
	if e != nil || post != want {
		return ErrConflict
	}
	if e = (deleteContent{payload: file}).verifyHidden(dir, f, name, s.ID, post); e != nil {
		return e
	}
	if e = f.Sync(); e != nil {
		return e
	}
	if e = q.lib.check(); e != nil {
		return e
	}
	return checkName(dir, name, s.ID, post)
}

func uploadOwner(f *os.File) error {
	var st unix.Stat_t
	if e := unix.Fstat(int(f.Fd()), &st); e != nil {
		return e
	}
	if int(st.Uid) != os.Geteuid() {
		return ErrUploadOwner
	}
	return nil
}

func (q *Queue) finishMove(s sourceFile, it Item) error {
	d, e := q.lib.parent(it.Destination, false)
	if e != nil {
		return e
	}
	defer d.Close()
	name := path.Base(it.Destination)
	f, e := owned(d, name, s.ID, unix.O_RDONLY)
	if e != nil {
		return e
	}
	defer f.Close()
	if e = q.verifyPublished(d, f, name, s, it.File); e != nil {
		return e
	}
	src, e := q.uploadParent(s)
	if e != nil {
		return e
	}
	defer src.Close()
	return errors.Join(d.Sync(), src.Sync())
}

// Never recursively remove a client directory. Quarantine individual snapshot
// links, check the pinned symlink and target again, then prune empty parents.
func (q *Queue) removeLink(src string, v entryReview) bool {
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
	now, e := reviewedEntry(f)
	if e != nil || now.ID != v.ID || now.Stamp != v.Stamp {
		return false
	}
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
	post, e := stamp(f)
	v.Stamp.Changed = post.Changed
	if e != nil || post != v.Stamp || absent(d, name) != nil || err != nil || got != v.Target || unix.Fstatat(fd, temp, &st, unix.AT_SYMLINK_NOFOLLOW) != nil || st.Ino != before.Ino || q.lib.check() != nil || unix.Unlinkat(fd, temp, 0) != nil {
		_ = unix.Renameat2(fd, temp, fd, name, unix.RENAME_NOREPLACE)
		return false
	}
	return d.Sync() == nil
}
func (q *Queue) pruneImport(dir, root string, c *cacheReview) {
	for dir == root || strings.HasPrefix(dir, root+"/") {
		d, e := q.lib.parent(dir, false)
		if e != nil {
			return
		}
		e = q.removeEmptyDirectory(d, path.Base(dir), c.Dirs[dir])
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
		if n == a.Snapshot {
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
			if !strings.HasPrefix(target, "../") || blobs[path.Join(dir, target)] {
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

func (q *Queue) removeEmptyDirectory(d *os.File, name string, id Identity) error {
	f, e := openChild(d, name, unix.O_DIRECTORY|unix.O_RDONLY, 0)
	if e != nil {
		return e
	}
	defer f.Close()
	if entries, err := f.Readdirnames(-1); err != nil || len(entries) > 0 {
		return ErrConflict
	}
	v, e := reviewedEntry(f)
	if e != nil || v.ID != id {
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
