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

type RebuildReport struct {
	Models, FilesChecked, HashesChecked int
	HashMismatches                      []string
}

// Rebuild imports only into a fresh catalog, using a library opened with
// the explicitly confirmed surviving marker ID. Size checks are mandatory.
// Any invalid manifest, missing file or requested hash failure rolls back
// the whole import, including pairing. Counts report work even on failure.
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
			raw, err := readDocument(dir, manifestName)
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			m, err := decodeManifest(raw, folder)
			if err != nil {
				return fmt.Errorf("%s: %w", folder, err)
			}
			if m.Library != lib.id || seen[folded(folder)] {
				return ErrConflict
			}
			seen[folded(folder)] = true
			for _, f := range m.Files {
				err = lib.verifyFile(Item{File: f.File, Destination: f.Destination}, verifyHashes)
				if errors.Is(err, ErrDigest) {
					report.HashMismatches = append(report.HashMismatches, f.Destination)
				} else if err != nil {
					return fmt.Errorf("%s: %w", f.Destination, err)
				}
				report.FilesChecked++
				if verifyHashes {
					report.HashesChecked++
				}
			}
			if err := install(tx, *m); err != nil {
				return err
			}
			report.Models++
			return nil
		})
		if err != nil {
			return err
		}
		if len(report.HashMismatches) > 0 {
			return ErrDigest
		}
		return lib.check()
	})
	return report, err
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
