package download

import (
	"bytes"
	"encoding/json"
	"path"
	"time"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
	"golang.org/x/sys/unix"
)

// The expected manifest remains unchanged. Save separate evidence of the
// damaged originals so recovery can verify and restore even corrupt bytes.
type RepairPlan struct {
	Bad              map[string]Damage
	Adopt            bool
	OriginalManifest hub.File
}

func (j Job) damage(p string) (Damage, bool) {
	if j.Repair == nil {
		return Damage{}, false
	}
	d, ok := j.Repair.Bad[p]
	return d, ok
}

func (q *Queue) skippedManifest(folder string) (*Manifest, error) {
	var raw []byte
	err := q.catalog.db.QueryRow("SELECT manifest FROM skipped WHERE library=? AND folder=? AND manifest IS NOT NULL", q.lib.id, folder).Scan(&raw)
	if err != nil {
		return nil, ErrState
	}
	m, err := decodeManifest(raw, folder)
	if err != nil || m.Library != q.lib.id {
		return nil, ErrConflict
	}
	dir, err := q.lib.parent(folder+"/"+manifestName, false)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	disk, err := readDocument(dir, manifestName)
	if err != nil || !bytes.Equal(disk, raw) {
		return nil, ErrConflict
	}
	return m, nil
}

func (q *Queue) Repair(folder, id string) (string, error) {
	m, err := q.catalog.Installed(folder)
	if err != nil || m == nil || m.Library != q.lib.id || !q.claim(*m) {
		return "", ErrState
	}
	defer q.releaseClaim(folder)
	var raw, installed []byte
	var r Report
	err = q.catalog.db.QueryRow("SELECT result,manifest FROM verification JOIN models USING(folder_key) WHERE folder=?", folder).Scan(&raw, &installed)
	if err != nil || !matchesManifest(installed, m) || json.Unmarshal(raw, &r) != nil || r.ID != id || r.Problem != "" || len(r.Bad) == 0 {
		return "", ErrState
	}
	return q.stageRepair(*m, r, false)
}

func (q *Queue) stageRepair(m Manifest, r Report, adopt bool) (string, error) {
	if m.Revision.RefKind == "local" {
		return "", ErrState
	}
	items, err := plan(m.selection())
	if err != nil {
		return "", err
	}
	repair := &RepairPlan{Adopt: adopt, Bad: map[string]Damage{}}
	// Keep the original manifest digest for rollback, including any
	// insignificant JSON whitespace from an imported document.
	dir, err := q.lib.parent(m.Folder+"/"+manifestName, false)
	if err != nil {
		return "", err
	}
	raw, err := readDocument(dir, manifestName)
	dir.Close()
	if err != nil {
		return "", err
	}
	disk, err := decodeManifest(raw, m.Folder)
	if err != nil {
		return "", err
	}
	expected, err := m.encode()
	if err != nil || !matchesManifest(expected, disk) {
		return "", ErrConflict
	}
	repair.OriginalManifest = document(raw)
	for _, d := range r.Bad {
		repair.Bad[d.Path] = d
	}
	for i, it := range items {
		d, bad := repair.Bad[it.File.Path]
		items[i].Reused = !bad
		switch {
		case !bad:
			err = q.lib.verifyFile(it, false)
		case d.Kind == missingFile:
			items[i].RootPart, err = q.newDestination(it.Destination)
		default:
			dir, e := q.lib.parent(it.Destination, false)
			if e != nil {
				return "", e
			}
			fd, e := owned(dir, path.Base(it.Destination), d.Owner, unix.O_PATH)
			dir.Close()
			if e != nil {
				return "", e
			}
			fd.Close()
		}
		if err != nil {
			return "", err
		}
	}
	j := Job{Base: &m, Repair: repair, Library: m.Library, Revision: m.Revision, Items: items, ID: randomID(), State: Queued, CreatedAt: time.Now(), ChoiceIDs: m.ChoiceIDs, Explicit: m.Explicit}
	if err = validateJob(j, q.lib.id); err != nil {
		return "", err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return "", ErrState
	}
	e := &entry{Job: j}
	if _, err = q.space(e); err != nil {
		return "", err
	}
	if err = q.store.Save(j); err != nil {
		return "", err
	}
	q.jobs[j.ID] = e
	q.start(e)
	return j.ID, nil
}
