package download

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"golang.org/x/sys/unix"
)

const manifestName = ".hfmm.json"
const maxDocument = 32 << 20

type Mapping struct {
	hub.File
	Destination string
}

// Manifest contains only the installed selection. It never includes transfer
// state, temporary paths, inode ownership or credentials.
type Manifest struct {
	Version             int
	Library, Folder     string
	Revision            hub.Revision
	ChoiceIDs, Explicit []string
	Files               []Mapping
}

func (j Job) manifest() Manifest {
	m := Manifest{Version: 1, Library: j.Library, Folder: modelDir(j.Revision),
		Revision: j.Revision, ChoiceIDs: j.ChoiceIDs, Explicit: j.Explicit}
	for _, it := range j.Items {
		m.Files = append(m.Files, Mapping{it.File, it.Destination})
	}
	return m
}

func (m Manifest) selection() hub.Selection {
	s := hub.Selection{Revision: m.Revision, ChoiceIDs: m.ChoiceIDs, Explicit: m.Explicit}
	for _, f := range m.Files {
		s.Files = append(s.Files, f.File)
		s.Bytes += f.Size
	}
	return s
}

func (m Manifest) encode() ([]byte, error) {
	raw, err := json.Marshal(m)
	if err == nil && len(raw) > maxDocument {
		return nil, errors.New("manifest too large")
	}
	return raw, err
}

// Never take paths on the share from a manifest on trust. Reconstruct the
// approved layout from the remote paths and compare every mapping.
func decodeManifest(raw []byte, folder string) (*Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	if m.Version != 1 || !validID(m.Library) || m.Folder != folder || modelDir(m.Revision) != folder {
		return nil, ErrConflict
	}
	items, err := plan(m.selection())
	if err != nil {
		return nil, err
	}
	for i, it := range items {
		if it.Destination != m.Files[i].Destination {
			return nil, ErrConflict
		}
	}
	return &m, nil
}

func openRegular(dir *os.File, name string, flags int) (*os.File, error) {
	ref, err := openChild(dir, name, unix.O_PATH, 0)
	if err != nil {
		return nil, err
	}
	id, err := identity(ref)
	if err == nil && flags == unix.O_PATH {
		return ref, nil
	}
	ref.Close()
	if err != nil {
		return nil, err
	}
	return owned(dir, name, id, flags)
}

func readDocument(dir *os.File, name string) ([]byte, error) {
	f, err := openRegular(dir, name, unix.O_RDONLY)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxDocument+1))
	if len(raw) > maxDocument {
		return nil, fmt.Errorf("%s exceeds document limit", name)
	}
	return raw, err
}

// verifyFile is also used by the opt-in hash pass during manifest import.
func (l *Library) verifyFile(it Item, hash bool) error {
	dir, err := l.parent(it.Destination, false)
	if err != nil {
		return err
	}
	defer dir.Close()
	flags := unix.O_PATH
	if hash {
		flags = unix.O_RDONLY
	}
	f, err := openRegular(dir, path.Base(it.Destination), flags)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() != it.File.Size {
		return fmt.Errorf("%w: size mismatch (got %d, expected %d)", ErrConflict, st.Size(), it.File.Size)
	}
	if hash {
		h := newDigest(it)
		if _, err = io.Copy(h, f); err != nil {
			return err
		}
		if err = checkDigest(h, it); err != nil {
			return errors.Join(ErrConflict, err)
		}
	}
	return nil
}

func matchesManifest(raw []byte, previous *Manifest) bool {
	if previous == nil {
		return false
	}
	want, err := previous.encode()
	return err == nil && bytes.Equal(raw, want)
}

// Publication is replayable after a crash on either side of the rename.
// Only the exact previously installed manifest may be replaced. Fresh
// installations always use NOREPLACE, just like the payloads.
func (q *Queue) publishManifest(j Job) error {
	m := j.manifest()
	raw, err := m.encode()
	if err != nil {
		return err
	}
	previous, err := q.store.Installed(m.Folder)
	if err != nil {
		return err
	}
	dir, err := q.lib.parent(m.Folder+"/"+manifestName, false)
	if err != nil {
		return err
	}
	defer dir.Close()
	current, err := readDocument(dir, manifestName)
	flags := uint(unix.RENAME_NOREPLACE)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return err
	case bytes.Equal(current, raw):
		// A prior process may have stopped after rename. Replaying this
		// path must also work without space for another temporary file.
		if err = dir.Sync(); err != nil {
			return err
		}
		return q.lib.check()
	case matchesManifest(current, previous):
		flags = 0
	default:
		return ErrConflict
	}
	if err = q.lib.check(); err != nil {
		return err
	}
	temp := ".hfmm-" + randomID() + ".tmp"
	f, err := openChild(dir, temp, unix.O_EXCL|unix.O_CREAT|unix.O_WRONLY, 0664)
	if err != nil {
		return err
	}
	fd := int(dir.Fd())
	id, err := identity(f)
	if err != nil {
		f.Close()
		return err
	}
	defer func() {
		if q.lib.check() != nil {
			return
		}
		if check, err := owned(dir, temp, id, unix.O_PATH); err == nil {
			check.Close()
			unix.Unlinkat(fd, temp, 0)
		}
	}()
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	check, err := owned(dir, temp, id, unix.O_PATH)
	if err != nil {
		return err
	}
	check.Close()
	if flags == 0 {
		// Recheck after the temporary write, just before replacing the
		// manager-owned manifest on this exclusive-writer share.
		latest, err := readDocument(dir, manifestName)
		if err != nil {
			return err
		}
		if !bytes.Equal(latest, current) {
			return ErrConflict
		}
	}
	if err = q.lib.check(); err != nil {
		return err
	}
	if err = unix.Renameat2(fd, temp, fd, manifestName, flags); err != nil {
		return err
	}
	if err = dir.Sync(); err != nil {
		return err
	}
	return q.lib.check()
}
