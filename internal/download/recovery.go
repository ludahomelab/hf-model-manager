package download

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"golang.org/x/sys/unix"
)

// InitializeReplacement is an explicit offline operation after pool loss.
// A new marker isolates all historical jobs (and their inode ownership)
// while leaving installed plans and branch policies available for restore.
func (c *Catalog) InitializeReplacement(root string, confirmed Mount, previousID string) (string, error) {
	if err := c.separate(confirmed); err != nil {
		return "", err
	}
	return c.replace(root, confirmed, previousID, inspect)
}

func (c *Catalog) replace(root string, confirmed Mount, previousID string, probe inspector) (string, error) {
	if !c.session.TryLock() {
		return "", ErrState
	}
	defer c.session.Unlock()
	var id string
	err := c.write(func(tx *sql.Tx) error {
		var old string
		if err := tx.QueryRow("SELECT library FROM pairing").Scan(&old); err != nil {
			return err
		}
		if old != previousID {
			return ErrStorage
		}
		var err error
		id, err = initialize(root, confirmed, probe)
		if err != nil {
			return err
		}
		// The recorded install rows remain the restore source. A candidate
		// or verification result describes only the lost copy.
		if _, err = tx.Exec("DELETE FROM adoption; DELETE FROM verification; DELETE FROM candidates; DELETE FROM deletions WHERE completed IS NULL"); err != nil {
			return err
		}
		return savePairing(tx, id, confirmed)
	})
	return id, err
}

type SkippedModel struct {
	Folder     string
	Reason     string
	Repairable bool
}

type RebuildReport struct {
	Skipped                             []SkippedModel
	Models, FilesChecked, HashesChecked int
	HashMismatches                      []string
}

// Rebuild imports only into a fresh catalog, using a library opened with
// the explicitly confirmed surviving marker ID. Size checks are mandatory.
// Individual model failures are reported in Skipped. Mount loss or catalog
// failure still aborts the operation, including the new library pairing.
func (c *Catalog) Rebuild(lib *Library, verifyHashes bool) (RebuildReport, error) {
	if err := c.separate(lib.mount); err != nil {
		return RebuildReport{}, err
	}
	return c.rebuild(lib, verifyHashes)
}

func (c *Catalog) rebuild(lib *Library, verifyHashes bool) (RebuildReport, error) {
	var report RebuildReport
	if !c.session.TryLock() {
		return report, ErrState
	}
	defer c.session.Unlock()
	if err := lib.check(); err != nil {
		return report, err
	}
	err := c.write(func(tx *sql.Tx) error {
		var used bool
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM models) OR EXISTS(SELECT 1 FROM jobs)").Scan(&used); err != nil {
			return err
		}
		if used {
			return ErrConflict
		}
		if err := bind(tx, lib.id, lib.mount); err != nil {
			return err
		}
		seen := map[string]bool{}
		err := walkModels(lib.dir, func(folder string, dir *os.File) error {
			m, err := report.checkModel(lib, folder, dir, verifyHashes)
			key := folded(folder)
			if err == nil && m != nil && seen[key] {
				err = errors.New("folder collides with another installation")
			}
			if err != nil {
				if errors.Is(err, ErrStorage) {
					return err
				}
				// Preserve the original bytes only for a validated folder
				// mapping. Invalid, foreign or colliding manifests stay blocked.
				var raw []byte
				if !seen[key] {
					if b, readErr := readDocument(dir, manifestName); readErr == nil {
						if doc, decodeErr := decodeManifest(b, folder); decodeErr == nil && doc.Library == lib.id {
							raw = b
						}
					}
				}
				if _, dbErr := tx.Exec("INSERT OR REPLACE INTO skipped VALUES(?,?,?,?)", folder, lib.id, err.Error(), raw); dbErr != nil {
					return dbErr
				}
				report.Skipped = append(report.Skipped, SkippedModel{Folder: folder, Reason: err.Error(), Repairable: len(raw) > 0})
				return nil
			}
			if m == nil {
				return nil
			}
			if err := install(tx, *m); err != nil {
				return err
			}
			seen[key] = true
			report.Models++
			return nil
		})
		if err != nil {
			return err
		}
		return lib.check()
	})
	if err != nil {
		report.Models = 0
	}
	return report, err
}

// Validate the entire model before touching installed rows. A folder with
// no manifest is unmanaged. A missing file listed in a manifest is damage.
func (r *RebuildReport) checkModel(lib *Library, folder string, dir *os.File, hash bool) (*Manifest, error) {
	raw, err := readDocument(dir, manifestName)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("cannot read manifest: %w", err)
	}
	m, err := decodeManifest(raw, folder)
	if err != nil {
		return nil, fmt.Errorf("invalid manifest: %w", err)
	}
	if m.Library != lib.id {
		return nil, errors.New("wrong library ID")
	}

	var mismatch error
	for _, f := range m.Files {
		err = lib.verifyFile(Item{File: f.File, Destination: f.Destination}, hash)
		switch {
		case errors.Is(err, os.ErrNotExist):
			return nil, fmt.Errorf("missing file: %s", f.Destination)
		case errors.Is(err, ErrDigest):
			r.HashMismatches = append(r.HashMismatches, f.Destination)
			if mismatch == nil {
				mismatch = fmt.Errorf("hash mismatch: %s", f.Destination)
			}
		case err != nil:
			return nil, fmt.Errorf("%s: %w", f.Destination, err)
		}
		r.FilesChecked++
		if hash {
			r.HashesChecked++
		}
	}
	return m, mismatch
}

// Inspect exactly owner/model, never traverse an arbitrary directory tree.
// Reopen "." so repeated attempts get an independent directory offset.
func walkModels(root *os.File, visit func(string, *os.File) error) error {
	dir, err := openChild(root, ".", unix.O_DIRECTORY|unix.O_RDONLY, 0)
	if err != nil {
		return err
	}
	defer dir.Close()
	return eachDirectory(dir, func(owner string, parent *os.File) error {
		if folded(owner) == "_import" {
			return nil
		}
		return eachDirectory(parent, func(model string, folder *os.File) error {
			return visit(owner+"/"+model, folder)
		})
	})
}

func eachDirectory(dir *os.File, visit func(string, *os.File) error) error {
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return err
	}
	for _, name := range names {
		if !safePath(name) {
			continue
		}
		child, err := openChild(dir, name, unix.O_DIRECTORY|unix.O_RDONLY, 0)
		if errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
			continue
		}
		if err != nil {
			return err
		}
		err = visit(name, child)
		child.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// RestoreEntry contains only catalog picks and the reviewed local mappings.
// Never resolve the mutable ref when checking availability or enqueuing.
type RestoreEntry struct {
	Manifest
	Items   []Item
	Bytes   uint64
	Problem string
}
type RestorePreview struct {
	Entries                     []RestoreEntry
	Available, Reserved, Margin uint64
}

func (q *Queue) RestorePreview(ctx context.Context, client *hub.Client) (RestorePreview, error) {
	var preview RestorePreview
	models, err := q.catalog.Models()
	if err != nil {
		return preview, err
	}
	limited := false
	for _, m := range models {
		if m.Revision.RefKind == "local" {
			continue
		}
		if m.Library == q.lib.id {
			continue
		}
		row := RestoreEntry{Manifest: m}
		selection := m.selection()
		space, err := q.Preflight(selection)
		row.Bytes, row.Items = space.Remaining, space.Items
		switch {
		case err != nil && !errors.Is(err, unix.ENOSPC):
			row.Problem = "Check this folder for conflicts or an existing download, then preview again."
		case limited:
			row.Problem = "Hugging Face is limiting requests. Preview again later."
		default:
			r, err := client.Resolve(ctx, m.Revision.Repo, m.Revision.SHA)
			if ctx.Err() != nil {
				return preview, ctx.Err()
			}
			var status *hub.HTTPError
			switch {
			case errors.As(err, &status) && (status.Status == 404 || status.Status == 410):
				row.Problem = "The recorded commit is no longer available on the Hub. Check the repository or recover a backup."
			case status != nil && (status.Status == 401 || status.Status == 403):
				row.Problem = "Access denied. Check repository permissions before retrying."
			case status != nil && status.Status == 429:
				limited = true
				row.Problem = "Hugging Face is limiting requests. Preview again later."
			case err != nil || r.SHA != m.Revision.SHA || r.Repo != m.Revision.Repo:
				row.Problem = "Could not confirm the recorded commit. Check the repository and try again."
			}
		}
		preview.Entries = append(preview.Entries, row)
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return preview, ErrState
	}
	space, err := q.space(&entry{})
	if err != nil && !errors.Is(err, unix.ENOSPC) {
		return preview, err
	}
	preview.Available, preview.Reserved, preview.Margin = space.Available, space.Reserved, space.Margin
	return preview, nil
}

func (q *Queue) Restore(row RestoreEntry) (string, error) {
	if row.Problem != "" || row.Library == q.lib.id {
		return "", ErrState
	}
	current, err := q.catalog.Installed(row.Folder)
	raw, encErr := row.Manifest.encode()
	if err != nil || encErr != nil || !matchesManifest(raw, current) {
		return "", ErrState
	}
	return q.EnqueueReviewed(row.selection(), row.Items)
}
