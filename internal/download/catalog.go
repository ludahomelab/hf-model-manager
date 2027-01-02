package download

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sync"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"golang.org/x/sys/unix"
)

const catalogName = "catalog.sqlite"

// Catalog owns the instance lock and a single SQLite connection. Close the
// queue before closing it. RestorePlan and Backup need no mounted library.
type Catalog struct {
	notifications *Notifier
	session       sync.Mutex // one queue or offline recovery operation
	dir           *os.File
	mount         Mount
	db            *sql.DB
}

var _ Store = (*Catalog)(nil)

// OpenCatalog takes the private /data mount. The optional legacy directory
// names are relative to it. The milestone 3 backend had no fixed path.
func OpenCatalog(root string, legacy ...string) (*Catalog, error) {
	return openCatalog(root, inspect, legacy...)
}

func openCatalog(root string, probe inspector, legacy ...string) (*Catalog, error) {
	dir, err := openDir(root)
	if err != nil {
		return nil, err
	}
	c := &Catalog{dir: dir}
	ok := false
	defer func() {
		if !ok {
			c.Close()
		}
	}()
	if c.mount, err = probe(dir); err != nil {
		return nil, err
	}
	if err = unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return nil, fmt.Errorf("lock appdata: %w", err)
	}
	// Create the DB privately, refusing links and non-regular files before
	// SQLite opens the database or any pre-existing sidecars by pathname.
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		flags, mode := unix.O_PATH, uint64(0)
		if suffix == "" {
			flags, mode = unix.O_CREAT|unix.O_RDWR, 0600
		}
		f, err := openChild(dir, catalogName+suffix, flags, mode)
		if suffix != "" && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		st, err := statFD(int(f.Fd()))
		f.Close()
		if err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG || st.Nlink != 1 {
			return nil, ErrConflict
		}
	}
	u := url.URL{Scheme: "file", Path: filepath.Join(root, catalogName)}
	u.RawQuery = url.Values{"_pragma": {"busy_timeout(5000)", "foreign_keys(ON)", "journal_mode(WAL)", "synchronous(FULL)"}}.Encode()
	c.db, err = sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	c.db.SetMaxOpenConns(1)
	var journal string
	if err = c.db.QueryRow("PRAGMA journal_mode").Scan(&journal); err != nil {
		return nil, err
	}
	if journal != "wal" {
		return nil, fmt.Errorf("SQLite WAL unavailable: %s", journal)
	}
	if err = c.migrate(legacy); err != nil {
		return nil, err
	}
	if err = dir.Sync(); err != nil {
		return nil, err
	}
	ok = true
	return c, nil
}

func (c *Catalog) Close() error {
	var err error
	if c.db != nil {
		err = c.db.Close()
	}
	return errors.Join(err, c.dir.Close())
}

func (c *Catalog) write(fn func(*sql.Tx) error) error {
	tx, err := c.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Pairing records historical mount details. Mount IDs are namespace-local,
// so reopening after reboot checks the expected marker ID and starts a new
// mount identity session.
type Pairing struct {
	Library string
	Mount   Mount
}

func (c *Catalog) Pairing() (Pairing, error) {
	var p Pairing
	var raw []byte
	err := c.db.QueryRow("SELECT library, mount FROM pairing").Scan(&p.Library, &raw)
	if err == nil {
		err = json.Unmarshal(raw, &p.Mount)
	}
	return p, err
}

func bind(tx *sql.Tx, id string, mount Mount) error {
	var old string
	err := tx.QueryRow("SELECT library FROM pairing").Scan(&old)
	if err == nil {
		if old != id {
			return ErrStorage
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	// A legacy checkpoint already names its intended library.
	var incompatible bool
	if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM jobs WHERE library != ?)", id).Scan(&incompatible); err != nil {
		return err
	}
	if incompatible {
		return ErrStorage
	}
	return savePairing(tx, id, mount)
}

func savePairing(tx *sql.Tx, id string, mount Mount) error {
	raw, err := json.Marshal(mount)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT OR REPLACE INTO pairing(singleton,library,mount) VALUES (1,?,?)", id, raw)
	return err
}

func (c *Catalog) separate(m Mount) error {
	if c.mount.ID == m.ID || c.mount.Device == m.Device {
		return ErrStorage
	}
	return nil
}

// Initialize creates a fresh marker only on the confirmed mount. A failure
// after marker creation leaves it intact for explicit recovery via Open.
func (c *Catalog) Initialize(root string, confirmed Mount) (string, error) {
	if err := c.separate(confirmed); err != nil {
		return "", err
	}
	return c.initialize(root, confirmed, inspect)
}

func (c *Catalog) initialize(root string, confirmed Mount, probe inspector) (string, error) {
	if !c.session.TryLock() {
		return "", ErrState
	}
	defer c.session.Unlock()
	var id string
	err := c.write(func(tx *sql.Tx) error {
		var used bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM pairing) OR EXISTS(SELECT 1 FROM jobs)").Scan(&used); err != nil {
			return err
		}
		if used {
			return ErrConflict
		}
		var err error
		id, err = initialize(root, confirmed, probe)
		if err != nil {
			return err
		}
		return bind(tx, id, confirmed)
	})
	return id, err
}

// Open requires an explicitly supplied, validated marker ID. This also
// binds pre-catalog libraries the first time their queue is restored.
func (c *Catalog) pair(lib *Library) error {
	return c.write(func(tx *sql.Tx) error { return bind(tx, lib.id, lib.mount) })
}

// Save commits completion, the installed snapshot and its file rows as one
// unit. Every other job transition leaves the installed version untouched.
func (c *Catalog) Save(j Job) error {
	if !validID(j.ID) || !validID(j.Library) {
		return ErrConflict
	}
	return c.write(func(tx *sql.Tx) error {
		if j.State == Complete {
			for _, it := range j.Items {
				if !it.Reused && !it.Published {
					return ErrState
				}
			}
			if err := install(tx, j.manifest()); err != nil {
				return err
			}
		}
		return saveSnapshot(tx, j)
	})
}

func saveSnapshot(tx *sql.Tx, j Job) error {
	raw, err := json.Marshal(j)
	if err != nil {
		return err
	}
	res, err := tx.Exec(`INSERT INTO jobs(id,library,snapshot)
			SELECT ?,library,? FROM pairing WHERE library=?
			ON CONFLICT(id) DO UPDATE SET snapshot=excluded.snapshot WHERE jobs.library=excluded.library`, j.ID, raw, j.Library)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n != 1 {
		return ErrStorage
	}
	return err
}

func (c *Catalog) Load() ([]Job, error) {
	rows, err := c.db.Query("SELECT id,library,snapshot FROM jobs WHERE library=COALESCE((SELECT library FROM pairing),library) ORDER BY id")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []Job
	for rows.Next() {
		var id, lib string
		var raw []byte
		if err := rows.Scan(&id, &lib, &raw); err != nil {
			return nil, err
		}
		var j Job
		if err := json.Unmarshal(raw, &j); err != nil {
			return nil, err
		}
		if j.ID != id || j.Library != lib {
			return nil, ErrConflict
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

func install(tx *sql.Tx, m Manifest) error {
	if _, err := tx.Exec("DELETE FROM verification WHERE folder_key=?", folded(m.Folder)); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM skipped WHERE folder=?", m.Folder); err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM candidates WHERE folder_key=?", folded(m.Folder)); err != nil {
		return err
	}
	raw, err := m.encode()
	if err != nil {
		return err
	}
	r := m.Revision
	key := folded(m.Folder)
	// Preserve the update policy when extending an existing installation.
	_, err = tx.Exec(`INSERT INTO models(folder_key,folder,repo,ref,installed_sha,manifest,tracked_ref,pinned)
		VALUES(?,?,?,?,?,?,?,?) ON CONFLICT(folder_key) DO UPDATE SET
		installed_sha=excluded.installed_sha, manifest=excluded.manifest`,
		key, m.Folder, r.Repo, r.Ref, r.SHA, raw, r.Ref, fixed(r))
	if err != nil {
		return err
	}
	if r.RefKind == "local" {
		if _, err = tx.Exec("UPDATE models SET tracked_ref='',pinned=1,ignored_sha=NULL WHERE folder_key=?", key); err != nil {
			return err
		}
	}
	if _, err = tx.Exec("DELETE FROM files WHERE folder_key=?", key); err != nil {
		return err
	}
	stmt, err := tx.Prepare("INSERT INTO files(folder_key,path,destination,size,algorithm,digest) VALUES (?,?,?,?,?,?)")
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, f := range m.Files {
		if _, err = stmt.Exec(key, f.Path, f.Destination, f.Size, f.Algorithm, f.Hash); err != nil {
			return err
		}
	}
	return nil
}

// Installed returns nil for a folder with no completed installation.
func (c *Catalog) Installed(folder string) (*Manifest, error) {
	var raw []byte
	err := c.db.QueryRow("SELECT manifest FROM models WHERE folder_key=?", folded(folder)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeManifest(raw, folder)
}

// RestorePlan reconstructs the exact pinned selections from SQLite alone.
// No Hub ref resolution, analysis, filesystem walk or pending job is involved.
func (c *Catalog) RestorePlan() ([]hub.Selection, error) {
	models, err := c.Models()
	if err != nil {
		return nil, err
	}
	var plans []hub.Selection
	for _, m := range models {
		if m.Revision.RefKind == "local" {
			continue
		}
		plans = append(plans, m.selection())
	}
	return plans, nil
}

// Models returns the installed manifests, including exact local mappings.
func (c *Catalog) Models() ([]Manifest, error) {
	rows, err := c.db.Query("SELECT folder,manifest FROM models ORDER BY folder")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var models []Manifest
	for rows.Next() {
		var folder string
		var raw []byte
		if err := rows.Scan(&folder, &raw); err != nil {
			return nil, err
		}
		m, err := decodeManifest(raw, folder)
		if err != nil {
			return nil, err
		}
		models = append(models, *m)
	}
	return models, rows.Err()
}
