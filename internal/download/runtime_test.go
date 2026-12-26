package download

import (
	"os"
	"testing"
)

// This constructor exists only in the test binary. Give the temporary
// appdata directory a distinct device and mount, preserving real file,
// marker, catalog and queue operations for HTTP integration tests.
func FixtureRuntime(t *testing.T, data, models string) *Runtime {
	t.Helper()
	r := NewRuntime(data, models, Options{})
	r.probe = func(dir *os.File) (Mount, error) {
		m, err := describe(dir)
		if dir.Name() == data {
			m.ID++
			m.Device = "test-appdata"
		}
		m.Path, m.Source, m.Root, m.Filesystem = "/models", "/dev/mapper/models", "/models", "btrfs"
		return m, err
	}
	if err := r.Connect(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}
