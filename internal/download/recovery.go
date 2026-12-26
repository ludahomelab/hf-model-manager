package download

import (
	"database/sql"
	"errors"
	"fmt"
	"os"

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
		return savePairing(tx, id, confirmed)
	})
	return id, err
}

type SkippedModel struct {
	Folder string
	Reason string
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
				report.Skipped = append(report.Skipped, SkippedModel{Folder: folder, Reason: err.Error()})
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
