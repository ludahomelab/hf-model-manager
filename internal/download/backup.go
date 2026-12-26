package download

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"

	"golang.org/x/sys/unix"
	"modernc.org/sqlite"
)

// Backup runs SQLite's online backup on the writer connection. The returned
// path names a closed, standalone snapshot under appdata. No live DB or WAL
// file is ever copied. A failed backup cannot replace an earlier one.
func (c *Catalog) Backup(ctx context.Context) (string, error) {
	name := "backup-" + randomID() + ".sqlite"
	temp := "." + name + ".tmp"
	f, err := openChild(c.dir, temp, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	defer f.Close()
	fd := int(c.dir.Fd())
	defer unix.Unlinkat(fd, temp, 0)
	u := url.URL{Scheme: "file", Path: filepath.Join(c.dir.Name(), temp), RawQuery: "mode=rw"}
	conn, err := c.db.Conn(ctx)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	err = conn.Raw(func(driver any) error {
		src, ok := driver.(interface {
			NewBackup(string) (*sqlite.Backup, error)
		})
		if !ok {
			return errors.New("SQLite backup unavailable")
		}
		b, err := src.NewBackup(u.String())
		if err != nil {
			return err
		}
		for more := true; more && err == nil; {
			if err = ctx.Err(); err != nil {
				break
			}
			more, err = b.Step(128)
		}
		return errors.Join(err, b.Finish())
	})
	if err != nil {
		return "", err
	}
	if err = f.Sync(); err != nil {
		return "", err
	}
	if err = unix.Renameat2(fd, temp, fd, name, unix.RENAME_NOREPLACE); err != nil {
		return "", err
	}
	return filepath.Join(c.dir.Name(), name), c.dir.Sync()
}
