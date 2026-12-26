package download

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

// Only this test file substitutes describe for inspect's exact mountpoint
// check. Production constructors have no switch or environment override.
func testLibrary(t *testing.T) *Library {
	t.Helper()
	root := t.TempDir()
	dir, err := openDir(root)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := describe(dir)
	dir.Close()
	if err != nil {
		t.Fatal(err)
	}
	id, err := initialize(root, preview, describe)
	if err != nil {
		t.Fatal(err)
	}
	return reopen(t, root, id)
}

func reopen(t *testing.T, root, id string) *Library {
	t.Helper()
	lib, err := openLibrary(root, id, describe)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lib.Close() })
	return lib
}

func TestMountConfirmation(t *testing.T) {
	root := t.TempDir()
	if _, err := Preview(root); !errors.Is(err, ErrStorage) {
		t.Fatalf("ordinary directory accepted: %v", err)
	}
	if _, err := Initialize(root, Mount{}); !errors.Is(err, ErrStorage) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, marker)); !os.IsNotExist(err) {
		t.Fatal("marker created without confirmation")
	}
	dir, err := openDir(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	m, err := describe(dir)
	if err != nil || m.ID == 0 || m.Device == "" || m.Capacity == 0 {
		t.Fatal(m, err)
	}
	changed := m
	changed.ID++
	if _, err = initialize(root, changed, describe); !errors.Is(err, ErrStorage) {
		t.Fatal(err)
	}
	id, err := initialize(root, m, describe)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = initialize(root, m, describe); !errors.Is(err, unix.EEXIST) {
		t.Fatal(err)
	}
	if _, err = openLibrary(root, randomID(), describe); !errors.Is(err, ErrStorage) {
		t.Fatal(err)
	}
	l := reopen(t, root, id)
	if err = l.check(); err != nil {
		t.Fatal(err)
	}
	l.probe = func(*os.File) (Mount, error) { return changed, nil }
	if !errors.Is(l.check(), ErrStorage) {
		t.Fatal("changed mount accepted")
	}
	l.probe = describe
	if !errors.Is(l.check(), ErrStorage) {
		t.Fatal("session reactivated")
	}
}

func TestMarkerReplacement(t *testing.T) {
	l := testLibrary(t)
	root := l.dir.Name()
	if err := os.WriteFile(filepath.Join(root, "copy"), []byte(l.id+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(root, "copy"), filepath.Join(root, marker)); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(l.check(), ErrStorage) {
		t.Fatal("replaced marker accepted")
	}
}

func TestGrowingPoolKeepsSession(t *testing.T) {
	l := testLibrary(t)
	grown := l.mount
	grown.Capacity += 1 << 40
	grown.Available += 1 << 40
	l.probe = func(*os.File) (Mount, error) { return grown, nil }
	if err := l.check(); err != nil {
		t.Fatal("capacity change invalidated session", err)
	}
	changed := grown
	changed.Source += "replacement"
	if grown.same(changed) {
		t.Fatal("changed source accepted")
	}
}
