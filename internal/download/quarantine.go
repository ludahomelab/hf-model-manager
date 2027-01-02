package download

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"golang.org/x/sys/unix"
)

type fileStamp struct {
	Major, Minor      uint32
	Size              uint64
	Modified, Changed unix.StatxTimestamp
}

func stamp(f *os.File) (fileStamp, error) {
	st, err := statFD(int(f.Fd()))
	if err != nil {
		return fileStamp{}, err
	}
	const required = unix.STATX_SIZE | unix.STATX_MTIME | unix.STATX_CTIME
	if st.Mask&required != required {
		return fileStamp{}, ErrConflict
	}
	return fileStamp{st.Dev_major, st.Dev_minor, st.Size, st.Mtime, st.Ctime}, nil
}

func checkName(dir *os.File, name string, id Identity, want fileStamp) error {
	f, err := owned(dir, name, id, unix.O_PATH)
	if err != nil {
		return err
	}
	defer f.Close()
	got, err := stamp(f)
	if err != nil {
		return err
	}
	if got != want {
		return ErrConflict
	}
	return nil
}

var ErrQuarantineConflict = errors.New("quarantine preserved for manual inspection")
var ErrQuarantineRestored = errors.New("changed quarantine restored")

func (q *Queue) restoreChanged(dir *os.File, name, hidden string, cause error) error {
	if err := q.lib.check(); err != nil {
		return err
	}
	fd := int(dir.Fd())
	err := unix.Renameat2(fd, hidden, fd, name, unix.RENAME_NOREPLACE)
	status := ErrQuarantineRestored
	if err != nil {
		status = ErrQuarantineConflict
	}
	return errors.Join(status, ErrDeleteChanged, ErrConflict, cause, err, dir.Sync())
}

type deleteContent struct {
	payload  hub.File
	manifest []byte
}

func (c deleteContent) verify(f io.Reader) error {
	if c.manifest != nil {
		raw, err := io.ReadAll(io.LimitReader(f, int64(len(c.manifest))+1))
		if err != nil {
			return err
		}
		if !bytes.Equal(raw, c.manifest) {
			return ErrConflict
		}
		return nil
	}
	it := Item{File: c.payload}
	h := newDigest(it)
	n, err := io.Copy(h, io.LimitReader(f, c.payload.Size+1))
	if err != nil {
		return err
	}
	if n != c.payload.Size {
		return ErrConflict
	}
	return checkDigest(h, it)
}

// Hash the pinned file and bracket the read with metadata and name checks.
// A rename can mask a ctime change even if a writer reset mtime.
func (c deleteContent) verifyHidden(dir, f *os.File, hidden string, id Identity, want fileStamp) error {
	if err := checkName(dir, hidden, id, want); err != nil {
		return err
	}
	if err := c.verify(f); err != nil {
		return err
	}
	after, err := stamp(f)
	if err != nil || after != want {
		return errors.Join(ErrConflict, err)
	}
	return checkName(dir, hidden, id, want)
}

// Capture arbitrary content (including partial transfers) without moving the
// descriptor offset. Require stable metadata and ownership around the read.
func observedContent(dir, f *os.File, name string, id Identity, want fileStamp) (deleteContent, error) {
	h := sha256.New()
	n, err := io.Copy(h, io.NewSectionReader(f, 0, int64(want.Size)))
	if err != nil {
		return deleteContent{}, err
	}
	if uint64(n) != want.Size {
		return deleteContent{}, ErrConflict
	}
	if err = checkName(dir, name, id, want); err != nil {
		return deleteContent{}, err
	}
	return deleteContent{payload: hub.File{Size: n, Algorithm: "sha256", Hash: fmt.Sprintf("%x", h.Sum(nil))}}, nil
}

func (q *Queue) quarantine(dir *os.File, name, hidden string, id Identity, want fileStamp, moved bool, content *deleteContent, checkpoint func(fileStamp) error) error {
	fd := int(dir.Fd())
	restore := func(cause error) error { return q.restoreChanged(dir, name, hidden, cause) }
	source := name
	if moved {
		source = hidden
	}
	f, err := owned(dir, source, id, unix.O_RDONLY)
	if err != nil {
		if moved {
			return restore(err)
		}
		return errors.Join(ErrDeleteChanged, err)
	}
	defer f.Close()
	if err = q.lib.check(); err != nil {
		return err
	}
	if content == nil {
		if moved {
			return ErrQuarantineConflict
		}
		baseline, e := observedContent(dir, f, name, id, want)
		if e != nil {
			return e
		}
		content = &baseline
	} else if checkpoint == nil {
		// Completed staged files and swap backups have a trusted expected digest.
		if err = content.verify(io.NewSectionReader(f, 0, int64(want.Size))); err != nil {
			return errors.Join(ErrConflict, err)
		}
	}
	if !moved {
		if err = q.lib.check(); err != nil {
			return err
		}
		before, err := stamp(f)
		if err != nil || before != want {
			return errors.Join(ErrDeleteChanged, ErrConflict, err)
		}
		if err = q.rename(fd, name, fd, hidden, unix.RENAME_NOREPLACE); err != nil {
			return err
		}
		after, err := stamp(f)
		want.Changed = after.Changed
		if err != nil || after != want {
			return restore(err)
		}
	}
	if err := content.verifyHidden(dir, f, hidden, id, want); err != nil {
		return restore(err)
	}
	if err := dir.Sync(); err != nil {
		return err
	}
	if checkpoint != nil {
		if err := checkpoint(want); err != nil {
			return err
		}
	}
	if err := q.lib.check(); err != nil {
		return err
	}
	var entry unix.Stat_t
	if err := unix.Fstatat(fd, name, &entry, unix.AT_SYMLINK_NOFOLLOW); !errors.Is(err, os.ErrNotExist) {
		return errors.Join(ErrQuarantineConflict, ErrDeleteChanged, ErrConflict, err)
	}
	if err := checkName(dir, hidden, id, want); err != nil {
		return restore(err)
	}
	if err := unix.Unlinkat(fd, hidden, 0); err != nil {
		return err
	}
	return dir.Sync()
}

// Cleanup has no durable content checkpoint. A deterministic name lets us
// detect interrupted cleanup, but never authorizes adopting the hidden file.
func (q *Queue) unlinkOwned(folder, name string, id Identity) error {
	return q.cleanupOwned(folder, name, id, nil)
}

func (q *Queue) cleanupOwned(folder, name string, id Identity, expected *deleteContent) error {
	dir, err := q.lib.parent(path.Join(folder, name), false)
	if err != nil {
		return err
	}
	defer dir.Close()
	hidden := fmt.Sprintf(".hfmm-%x.remove", sha256.Sum256([]byte(fmt.Sprint(id, name))))
	var st unix.Stat_t
	if err := unix.Fstatat(int(dir.Fd()), hidden, &st, unix.AT_SYMLINK_NOFOLLOW); err == nil {
		return errors.Join(ErrQuarantineConflict, ErrConflict)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := owned(dir, name, id, unix.O_PATH)
	if errors.Is(err, os.ErrNotExist) {
		return dir.Sync()
	}
	if err != nil {
		return err
	}
	defer f.Close()
	want, err := stamp(f)
	if err != nil {
		return err
	}
	return q.quarantine(dir, name, hidden, id, want, false, expected, nil)
}
