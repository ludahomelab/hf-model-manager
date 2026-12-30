package download

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path"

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

// Pin the original across rename. Linux changes ctime on rename, so
// take the new ctime from that descriptor, never from the new pathname.
func (q *Queue) quarantine(dir *os.File, name, hidden string, id Identity, want fileStamp, moved bool, checkpoint func(fileStamp) error) error {
	fd := int(dir.Fd())
	restore := func(cause error) error {
		if err := q.lib.check(); err != nil {
			return err
		}
		err := unix.Renameat2(fd, hidden, fd, name, unix.RENAME_NOREPLACE)
		return errors.Join(ErrDeleteChanged, ErrConflict, cause, err, dir.Sync())
	}
	if !moved {
		f, err := owned(dir, name, id, unix.O_PATH)
		if err != nil {
			return errors.Join(ErrDeleteChanged, err)
		}
		defer f.Close()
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
	if err := checkName(dir, hidden, id, want); err != nil {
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
	if err := checkName(dir, hidden, id, want); err != nil {
		return restore(err)
	}
	if err := unix.Unlinkat(fd, hidden, 0); err != nil {
		return err
	}
	return dir.Sync()
}

// Cleanup jobs already persist the owner and original name. Derive a
// stable private name so retry can locate an interrupted rename.
func (q *Queue) unlinkOwned(folder, name string, id Identity) error {
	dir, err := q.lib.parent(path.Join(folder, name), false)
	if err != nil {
		return err
	}
	defer dir.Close()
	hidden := fmt.Sprintf(".hfmm-%x.remove", sha256.Sum256([]byte(fmt.Sprint(id, name))))
	f, err := owned(dir, name, id, unix.O_PATH)
	moved := errors.Is(err, os.ErrNotExist)
	if moved {
		f, err = owned(dir, hidden, id, unix.O_PATH)
		if errors.Is(err, os.ErrNotExist) {
			return dir.Sync()
		}
	}
	if err != nil {
		return err
	}
	defer f.Close()
	want, err := stamp(f)
	if err != nil {
		return err
	}
	return q.quarantine(dir, name, hidden, id, want, moved, nil)
}
