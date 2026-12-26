package download

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
	"modernc.org/sqlite"
)

// SetBackupRetention persists the number of owned snapshots to keep.
// A reduction takes effect only after the next durable backup.
func (c *Catalog) SetBackupRetention(keep int) error {
	if keep < 1 {
		return errors.New("keep at least one backup")
	}
	_, err := c.db.Exec("UPDATE backup_settings SET keep_count=? WHERE singleton=1", keep)
	return err
}

func (c *Catalog) BackupRetention() (int, error) {
	var keep int
	err := c.db.QueryRow("SELECT keep_count FROM backup_settings WHERE singleton=1").Scan(&keep)
	return keep, err
}

type backupStamp struct {
	Owner    Identity
	Modified unix.StatxTimestamp
	Size     uint64
}

func snapshotStamp(f *os.File) (backupStamp, error) {
	owner, err := identity(f)
	if err != nil {
		return backupStamp{}, err
	}
	st, err := statFD(int(f.Fd()))
	return backupStamp{Owner: owner, Modified: st.Mtime, Size: st.Size}, err
}

func backupName(id string) string { return "backup-" + id + ".sqlite" }

// Backup runs SQLite's online backup on the writer connection. The returned
// path names a closed, standalone snapshot under appdata. No live DB or WAL
// file is ever copied. A failed backup cannot replace an earlier one.
func (c *Catalog) Backup(ctx context.Context) (string, error) {
	id := randomID()
	name := backupName(id)
	temp := "." + name + ".tmp"
	f, err := openChild(c.dir, temp, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	defer f.Close()
	fd := int(c.dir.Fd())
	defer func() {
		if temp == "" {
			return
		}
		owner, err := identity(f)
		if err != nil {
			return
		}
		if check, err := owned(c.dir, temp, owner, unix.O_PATH); err == nil {
			check.Close()
			unix.Unlinkat(fd, temp, 0)
		}
	}()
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
	// Record ownership before publication so an interruption after rename
	// cannot leave an untracked snapshot. Missing entries are retired on
	// the next pass. Keep the single connection until pruning finishes.
	stamp, err := snapshotStamp(f)
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(stamp)
	if err != nil {
		return "", err
	}
	if _, err = conn.ExecContext(ctx, "INSERT INTO backups(id,stamp) VALUES(?,?)", id, raw); err != nil {
		return "", err
	}
	if err = unix.Renameat2(fd, temp, fd, name, unix.RENAME_NOREPLACE); err != nil {
		return "", err
	}
	temp = ""
	path := filepath.Join(c.dir.Name(), name)
	if err = c.dir.Sync(); err != nil {
		return path, err
	}
	if err = c.pruneBackups(ctx, conn); err != nil {
		return path, fmt.Errorf("backup saved but retention failed: %w", err)
	}
	return path, nil
}

// Consider only IDs recorded by this catalog, newest first. Never infer
// ownership from a filename, mtime ordering, or the contents of /data.
func (c *Catalog) pruneBackups(ctx context.Context, conn *sql.Conn) error {
	rows, err := conn.QueryContext(ctx, `SELECT id, stamp, keep_count FROM backups
		CROSS JOIN backup_settings ORDER BY sequence DESC`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var retired []string
	kept := 0
	for rows.Next() {
		var id string
		var raw []byte
		var keep int
		if err := rows.Scan(&id, &raw, &keep); err != nil {
			return err
		}
		var want backupStamp
		if !validID(id) || keep < 1 || json.Unmarshal(raw, &want) != nil {
			return ErrConflict
		}
		name := backupName(id)
		f, err := owned(c.dir, name, want.Owner, unix.O_PATH)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrConflict) {
			// Removed, replaced or linked. Forget the claim, leave the path alone.
			retired = append(retired, id)
			continue
		}
		if err != nil {
			return err
		}
		got, err := snapshotStamp(f)
		f.Close()
		if err != nil {
			return err
		}
		if got == want {
			if kept < keep {
				kept++
				continue
			}
			if err := unix.Unlinkat(int(c.dir.Fd()), name, 0); err != nil {
				return err
			}
		}
		retired = append(retired, id)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if len(retired) == 0 {
		return nil
	}
	if err = c.dir.Sync(); err != nil {
		return err
	}
	for _, id := range retired {
		if _, err = conn.ExecContext(ctx, "DELETE FROM backups WHERE id=?", id); err != nil {
			return err
		}
	}
	return nil
}
