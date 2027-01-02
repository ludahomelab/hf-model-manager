package download

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// Legacy installs already have final files, but no per-folder manifest.
const importing State = "importing"

const schemaV4 = `
CREATE TABLE verify_settings (id INTEGER PRIMARY KEY CHECK(id=1), config BLOB NOT NULL);
CREATE TABLE verification (folder_key TEXT PRIMARY KEY REFERENCES models(folder_key) ON DELETE CASCADE, result BLOB NOT NULL);
CREATE TABLE skipped (folder TEXT PRIMARY KEY, library TEXT NOT NULL, reason TEXT NOT NULL, manifest BLOB);
CREATE TABLE event_keys (id TEXT PRIMARY KEY, occurrence TEXT NOT NULL);
CREATE TABLE outbox (id INTEGER PRIMARY KEY, payload BLOB NOT NULL, attempts INTEGER NOT NULL DEFAULT 0, due INTEGER NOT NULL);
PRAGMA user_version=4;`

const schemaV1 = `
CREATE TABLE pairing (
	singleton INTEGER PRIMARY KEY CHECK(singleton = 1),
	library TEXT NOT NULL, mount BLOB NOT NULL
);
CREATE TABLE jobs (
	id TEXT PRIMARY KEY, library TEXT NOT NULL, snapshot BLOB NOT NULL
);
CREATE TABLE models (
	folder_key TEXT PRIMARY KEY, folder TEXT NOT NULL UNIQUE,
	repo TEXT NOT NULL, ref TEXT NOT NULL, installed_sha TEXT NOT NULL,
	manifest BLOB NOT NULL, tracked_ref TEXT NOT NULL,
	pinned INTEGER NOT NULL DEFAULT 0, ignored_sha TEXT
);
CREATE TABLE files (
	folder_key TEXT NOT NULL REFERENCES models(folder_key) ON DELETE CASCADE,
	path TEXT NOT NULL, destination TEXT NOT NULL UNIQUE, size INTEGER NOT NULL CHECK(size >= 0),
	algorithm TEXT NOT NULL, digest TEXT NOT NULL, PRIMARY KEY(folder_key,path)
);`

const schemaV2 = `
CREATE TABLE backup_settings (
	singleton INTEGER PRIMARY KEY CHECK(singleton = 1),
	keep_count INTEGER NOT NULL CHECK(keep_count >= 1)
);
INSERT INTO backup_settings VALUES(1,7);
CREATE TABLE backups (
	sequence INTEGER PRIMARY KEY, id TEXT NOT NULL UNIQUE, stamp BLOB NOT NULL
);`

// The version bump and the legacy import commit together. Interrupted or
// malformed imports can be retried without losing or duplicating snapshots.
func (c *Catalog) migrate(legacy []string) error {
	return c.write(func(tx *sql.Tx) error {
		var version int
		if err := tx.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
			return err
		}
		switch version {
		case 0:
			if _, err := tx.Exec(schemaV1); err != nil {
				return err
			}
			if len(legacy) == 0 {
				legacy = []string{".", "jobs"}
			}
			for _, name := range legacy {
				if err := c.importJobs(tx, name); err != nil {
					return err
				}
			}
			fallthrough
		case 1:
			if _, err := tx.Exec(schemaV2); err != nil {
				return err
			}
			fallthrough
		case 2:
			if _, err := tx.Exec(`CREATE TABLE update_settings (id INTEGER PRIMARY KEY CHECK(id=1), settings BLOB NOT NULL);
            CREATE TABLE candidates (
                folder_key TEXT PRIMARY KEY REFERENCES models(folder_key) ON DELETE CASCADE,
                ready INTEGER NOT NULL, result BLOB NOT NULL
            );
            PRAGMA user_version=3;`); err != nil {
				return err
			}
			fallthrough
		case 3:
			if _, err := tx.Exec(schemaV4); err != nil {
				return err
			}
			fallthrough
		case 4:
			if _, err := tx.Exec(schemaV5); err != nil {
				return err
			}
			fallthrough
		case 5:
			if _, err := tx.Exec(schemaV6); err != nil {
				return err
			}
			fallthrough
		case 6:
			if _, err := tx.Exec("ALTER TABLE api_keys ADD COLUMN deletes INTEGER NOT NULL DEFAULT 0; ALTER TABLE deletions ADD COLUMN quarantine BLOB; PRAGMA user_version=7;"); err != nil {
				return err
			}
			fallthrough
		case 7:
			_, err := tx.Exec(`
ALTER TABLE api_keys ADD COLUMN imports INTEGER NOT NULL DEFAULT 0;
CREATE TABLE adoption(folder TEXT PRIMARY KEY, intent BLOB NOT NULL);
CREATE TABLE import_config(id INTEGER PRIMARY KEY CHECK(id=1), at_time TEXT NOT NULL, depth INTEGER NOT NULL CHECK(depth BETWEEN 1 AND 200));
INSERT INTO import_config VALUES(1,'',20);
PRAGMA user_version=8;`)
			return err
		case 8:
			return nil
		default:
			return fmt.Errorf("unsupported catalog version %d", version)
		}
	})
}

func (c *Catalog) importJobs(tx *sql.Tx, directory string) error {
	dir, err := openChild(c.dir, directory, unix.O_DIRECTORY|unix.O_RDONLY, 0)
	if errors.Is(err, os.ErrNotExist) && directory == "jobs" {
		return nil
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	if directory != "." {
		if err := unix.Flock(int(dir.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
			return err
		}
	}
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return err
	}
	for _, name := range names {
		id, ok := strings.CutSuffix(name, ".json")
		if !ok || !validID(id) {
			continue
		}
		raw, err := readDocument(dir, name)
		if err != nil {
			return err
		}
		var j Job
		if err := json.Unmarshal(raw, &j); err != nil || j.ID != id || !validID(j.Library) {
			return fmt.Errorf("invalid checkpoint %s", name)
		}
		if err := validateJob(j, j.Library); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		// Older snapshots have paths but no analysis choice IDs. Preserve
		// those paths as exact picks without guessing upstream choices.
		for _, it := range j.Items {
			if it.Reused {
				return ErrConflict
			}
			j.Explicit = append(j.Explicit, it.File.Path)
		}
		// Replay verifies already published inodes and hashes offline, then
		// writes the previously absent manifest and installs the file rows.
		if j.State == Complete {
			j.State = importing
		}
		raw, err = json.Marshal(j)
		if err != nil {
			return err
		}
		if _, err = tx.Exec("INSERT INTO jobs(id,library,snapshot) VALUES(?,?,?)", id, j.Library, raw); err != nil {
			return err
		}
	}
	return nil
}

// Several disjoint milestone 3 downloads may have finished in one folder.
// Reconcile them before starting workers so there is one manifest, and an
// unfinished addition never competes with the import for the folder lock.
func (q *Queue) finishImports(c *Catalog, jobs []Job) error {
	groups := make(map[string][]*Job)
	for i, j := range jobs {
		if j.State == importing {
			key := folded(modelDir(j.Revision))
			groups[key] = append(groups[key], &jobs[i])
		}
	}
	if len(groups) == 0 {
		return nil
	}
	for i, j := range jobs {
		key := folded(modelDir(j.Revision))
		if groups[key] != nil && j.State != importing && j.State != Canceled && j.State != Complete {
			groups[key] = append(groups[key], &jobs[i])
		}
	}
	for folder, group := range groups {
		base := *group[0]
		base.Items, base.Explicit = nil, nil
		for _, j := range group {
			if j.Revision.Repo != base.Revision.Repo || j.Revision.Ref != base.Revision.Ref || j.Revision.SHA != base.Revision.SHA {
				return fmt.Errorf("legacy folder %s contains different revisions: %w", folder, ErrConflict)
			}
			if j.State != importing {
				if err := extendLegacy(j, base); err != nil {
					return err
				}
				continue
			}
			for i, it := range j.Items {
				if !it.Published {
					return ErrConflict
				}
				if err := q.promote(j.ID, i, it); err != nil {
					return fmt.Errorf("import %s: %w", it.Destination, err)
				}
			}
			base.Items = append(base.Items, j.Items...)
			base.Explicit = append(base.Explicit, j.Explicit...)
			j.State = Complete
		}
		if err := validateJob(base, q.lib.id); err != nil {
			return err
		}
		if err := q.publishManifest(base); err != nil {
			return err
		}
		if err := c.write(func(tx *sql.Tx) error {
			if err := install(tx, base.manifest()); err != nil {
				return err
			}
			for _, j := range group {
				if err := saveSnapshot(tx, *j); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

// Part names contain the item index. Append retained files without
// reordering any unfinished transfer or changing its restart point.
func extendLegacy(j *Job, base Job) error {
	positions := map[string]int{}
	for i, it := range j.Items {
		positions[it.Destination] = i
	}
	for _, it := range base.Items {
		reused := Item{File: it.File, Destination: it.Destination, Reused: true}
		if i, ok := positions[it.Destination]; ok {
			if j.Items[i].File != it.File || j.Items[i].Owner != (Identity{}) {
				return ErrConflict
			}
			j.Items[i] = reused
		} else {
			reused.RetainedOnly = true
			j.Items = append(j.Items, reused)
			j.Explicit = append(j.Explicit, it.File.Path)
		}
	}
	return validateJob(*j, j.Library)
}
