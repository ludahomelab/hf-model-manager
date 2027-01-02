// Package download manages durable, commit-pinned downloads on Linux.
package download

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"

	"golang.org/x/sys/unix"
)

const marker = ".hfmm-root"

var ErrStorage = errors.New("library mount or marker unavailable or changed")

// Mount identifies a specific mount in this process's mount namespace.
// Capacity and Available are live byte counts, independent of mount identity.
type Mount struct {
	ID                                     uint64
	Device, Source, Filesystem, Root, Path string
	Inode, Capacity, Available             uint64
}

func (m Mount) same(other Mount) bool {
	return m.ID == other.ID && m.Device == other.Device && m.Source == other.Source &&
		m.Filesystem == other.Filesystem && m.Root == other.Root && m.Inode == other.Inode
}

type inspector func(*os.File) (Mount, error)

func openDir(path string) (*os.File, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return nil, ErrStorage
	}
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{
		Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}

func statFD(fd int) (unix.Statx_t, error) {
	var st unix.Statx_t
	err := unix.Statx(fd, "", unix.AT_EMPTY_PATH, unix.STATX_BASIC_STATS|unix.STATX_MNT_ID|unix.STATX_BTIME, &st)
	if err == nil && st.Mask&unix.STATX_MNT_ID == 0 {
		return st, ErrStorage
	}
	return st, err
}

func describe(dir *os.File) (Mount, error) {
	fd := int(dir.Fd())
	st, err := statFD(fd)
	if err != nil {
		return Mount{}, err
	}
	var fs unix.Statfs_t
	if err = unix.Fstatfs(fd, &fs); err != nil {
		return Mount{}, err
	}
	return Mount{ID: st.Mnt_id, Device: fmt.Sprintf("%d:%d", st.Dev_major, st.Dev_minor), Inode: st.Ino,
		Capacity: fs.Blocks * uint64(fs.Bsize), Available: fs.Bavail * uint64(fs.Bsize)}, nil
}

func inspect(dir *os.File) (Mount, error) {
	m, err := describe(dir)
	if err != nil {
		return Mount{}, err
	}
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return Mount{}, err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(nil, 1<<20)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 10 || fields[0] != strconv.FormatUint(m.ID, 10) {
			continue
		}
		// Require the exact mount point, including for bind mounts on the same device.
		mountpoint, err := strconv.Unquote(`"` + fields[4] + `"`)
		if err != nil || mountpoint != dir.Name() {
			return Mount{}, ErrStorage
		}
		for i := 6; i+3 < len(fields); i++ {
			if fields[i] == "-" {
				m.Path, m.Root, m.Filesystem, m.Source = mountpoint, fields[3], fields[i+1], fields[i+2]
				return m, nil
			}
		}
	}
	if err = scanner.Err(); err != nil {
		return Mount{}, err
	}
	return Mount{}, ErrStorage
}

func randomID() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Preview is read-only. Keep the original value on the server until confirmed.
func Preview(root string) (Mount, error) {
	dir, err := openDir(root)
	if err != nil {
		return Mount{}, err
	}
	defer dir.Close()
	return inspect(dir)
}

// Initialize is the confirmation step. The caller must persist the returned
// library ID independently of /models before starting any jobs.
func Initialize(root string, confirmed Mount) (string, error) {
	return initialize(root, confirmed, inspect)
}

func initialize(root string, confirmed Mount, probe inspector) (string, error) {
	dir, err := openDir(root)
	if err != nil {
		return "", err
	}
	defer dir.Close()
	m, err := probe(dir)
	if err != nil || !m.same(confirmed) {
		return "", ErrStorage
	}
	if err = unix.Mkdirat(int(dir.Fd()), "_import", 0775); err != nil && !errors.Is(err, unix.EEXIST) {
		return "", err
	}
	inbox, err := openChild(dir, "_import", unix.O_DIRECTORY|unix.O_RDONLY, 0)
	if err != nil {
		return "", err
	}
	inbox.Close()
	id := randomID()
	f, err := openChild(dir, marker, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err = f.WriteString(id + "\n"); err != nil {
		return "", err
	}
	if err = syncEntry(f, dir); err != nil {
		return "", err
	}
	if _, err = validateRoot(root, m, probe, id); err != nil {
		return "", err
	}
	return id, nil
}

// Each path component is opened from a pinned parent. No traversal through
// symlinks, magic links, bind mounts or other mounted filesystems.
func openChild(parent *os.File, name string, flags int, mode uint64) (*os.File, error) {
	if flags&unix.O_PATH == 0 {
		flags |= unix.O_NONBLOCK
	}
	fd, err := unix.Openat2(int(parent.Fd()), name, &unix.OpenHow{
		Flags: uint64(flags | unix.O_CLOEXEC | unix.O_NOFOLLOW), Mode: mode,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
	if err != nil {
		return nil, &os.PathError{Op: "openat2", Path: name, Err: err}
	}
	return os.NewFile(uintptr(fd), name), nil
}

func syncEntry(f, dir *os.File) error {
	if err := f.Sync(); err != nil {
		return err
	}
	return dir.Sync()
}

type markerStamp struct {
	Inode   uint64
	Changed unix.StatxTimestamp
}

func validateRoot(root string, m Mount, probe inspector, id string) (markerStamp, error) {
	var zero markerStamp
	dir, err := openDir(root)
	if err != nil {
		return zero, ErrStorage
	}
	defer dir.Close()
	current, err := probe(dir)
	if err != nil || !m.same(current) {
		return zero, ErrStorage
	}
	f, err := openChild(dir, marker, unix.O_RDONLY, 0)
	if err != nil {
		return zero, ErrStorage
	}
	defer f.Close()
	st, err := statFD(int(f.Fd()))
	if err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 {
		return zero, ErrStorage
	}
	data, err := io.ReadAll(io.LimitReader(f, 34))
	if err != nil || string(data) != id+"\n" {
		return zero, ErrStorage
	}
	return markerStamp{st.Ino, st.Ctime}, nil
}

type Library struct {
	dir    *os.File
	mount  Mount
	stamp  markerStamp
	id     string
	probe  inspector
	lost   atomic.Bool
	onLost func()
}

// Open starts a fresh session using the ID saved during initialization.
func Open(root, id string) (*Library, error) { return openLibrary(root, id, inspect) }

func openLibrary(root, id string, probe inspector) (*Library, error) {
	if !validID(id) {
		return nil, ErrStorage
	}
	dir, err := openDir(root)
	if err != nil {
		return nil, err
	}
	m, err := probe(dir)
	if err != nil {
		dir.Close()
		return nil, err
	}
	stamp, err := validateRoot(root, m, probe, id)
	if err != nil {
		dir.Close()
		return nil, err
	}
	return &Library{dir: dir, mount: m, stamp: stamp, id: id, probe: probe}, nil
}

func validID(id string) bool {
	_, err := hex.DecodeString(id)
	return len(id) == 32 && err == nil
}

func (l *Library) Close() error { return l.dir.Close() }

// A failed identity check invalidates the entire session, even if a marker
// later reappears. Retry requires an explicit Open with the original ID.
func (l *Library) check() error {
	if l.lost.Load() {
		return ErrStorage
	}
	stamp, err := validateRoot(l.dir.Name(), l.mount, l.probe, l.id)
	if err != nil || stamp != l.stamp || l.lost.Load() {
		if !l.lost.Swap(true) && l.onLost != nil {
			l.onLost()
		}
		return ErrStorage
	}
	return nil
}
