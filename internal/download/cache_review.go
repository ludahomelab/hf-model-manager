package download

import (
	"errors"
	"io"
	"os"
	"path"
	"strings"

	"golang.org/x/sys/unix"
)

type entryReview struct {
	ID     Identity
	Stamp  fileStamp
	Target string
}
type cacheReview struct {
	Links map[string]entryReview
	Dirs  map[string]Identity
	Main  *entryReview
}

func reviewedEntry(f *os.File) (entryReview, error) {
	st, e := statFD(int(f.Fd()))
	if e != nil || st.Mask&unix.STATX_BTIME == 0 {
		return entryReview{}, ErrConflict
	}
	stamp, e := stamp(f)
	return entryReview{ID: Identity{st.Ino, st.Btime}, Stamp: stamp}, e
}
func (q *Queue) reviewCache(r ImportResult) (*cacheReview, error) {
	c := &cacheReview{Links: map[string]entryReview{}, Dirs: map[string]Identity{}}
	root := "_import/" + r.Name
	for _, s := range r.sources {
		f, e := openChild(q.lib.dir, s.Link, unix.O_PATH, 0)
		if e != nil {
			return nil, e
		}
		v, e := reviewedEntry(f)
		f.Close()
		if e != nil {
			return nil, e
		}
		v.Target, e = q.readLink(s.Link)
		if e != nil || path.Join(path.Dir(s.Link), v.Target) != s.Source {
			return nil, ErrConflict
		}
		c.Links[s.Link] = v
		for dir := path.Dir(s.Link); strings.HasPrefix(dir, root+"/"); dir = path.Dir(dir) {
			c.Dirs[dir] = Identity{}
		}
	}
	for _, dir := range []string{root, root + "/refs", root + "/blobs"} {
		c.Dirs[dir] = Identity{}
	}
	for dir := range c.Dirs {
		f, e := openChild(q.lib.dir, dir, unix.O_DIRECTORY|unix.O_RDONLY, 0)
		if errors.Is(e, os.ErrNotExist) {
			delete(c.Dirs, dir)
			continue
		}
		if e != nil {
			return nil, e
		}
		v, e := reviewedEntry(f)
		f.Close()
		if e != nil {
			return nil, e
		}
		c.Dirs[dir] = v.ID
	}
	f, e := openRegular(q.lib.dir, root+"/refs/main", unix.O_RDONLY)
	if errors.Is(e, os.ErrNotExist) {
		return c, nil
	}
	if e != nil {
		return nil, e
	}
	defer f.Close()
	v, e := reviewedEntry(f)
	if e != nil {
		return nil, e
	}
	buf, e := io.ReadAll(io.LimitReader(f, 42))
	if e != nil {
		return nil, e
	}
	if string(buf) == r.Snapshot || string(buf) == r.Snapshot+"\n" {
		v.Target = string(buf)
		c.Main = &v
	}
	return c, nil
}

func (q *Queue) tidyCache(a adoption) {
	c := a.Cleanup
	if c == nil || q.checkOtherSnapshots(a) != nil {
		return
	}
	for _, s := range a.Moves {
		if v, ok := c.Links[s.Link]; ok && q.removeLink(s.Link, v) {
			q.pruneImport(path.Dir(s.Link), a.Cache, c)
		}
	}
	if v := c.Main; v != nil {
		d, e := q.lib.parent(a.Cache+"/refs/main", false)
		if e == nil {
			_ = q.quarantine(d, "main", ".hfmm-"+randomID()+".remove", v.ID, v.Stamp, false, &deleteContent{manifest: []byte(v.Target)}, nil)
			d.Close()
		}
	}
	for _, sub := range []string{"refs", "blobs", "snapshots"} {
		q.pruneImport(a.Cache+"/"+sub, a.Cache, c)
	}
}
