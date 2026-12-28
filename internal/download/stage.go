package download

import (
	"encoding/json"
	"errors"
	"os"
	"path"
	"strings"
	"time"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
)

func protected(state State) bool { return state == Staged || state == Swapping || state == Cleaning }

// The usual part is a sibling. If a new component introduces a subdirectory,
// keep the hidden part in the model root until confirmation. Never create
// visible directories during staging. Derive both paths from the manifest.
func (it Item) partPath() string {
	if !it.RootPart {
		return it.Destination
	}
	return strings.TrimSuffix(it.Destination, it.File.Path) + path.Base(it.File.Path)
}

func validateUpdate(j Job) error {
	if j.Base == nil {
		if j.Repair != nil || protected(j.State) || j.Journal != nil {
			return ErrState
		}
		return nil
	}
	if j.State == Publishing || j.State == Recovery || j.State == importing || j.State == Complete {
		return ErrState
	}
	if (j.Journal != nil) != (j.State == Swapping || j.State == Cleaning) {
		return ErrState
	}
	raw, err := j.Base.encode()
	if err != nil {
		return err
	}
	m, err := decodeManifest(raw, modelDir(j.Revision))
	if err != nil || m.Library != j.Library || m.Revision.Ref != j.Revision.Ref || m.Revision.Repo != j.Revision.Repo {
		return ErrConflict
	}
	if j.Repair != nil {
		target := j.manifest()
		if !matchesManifest(raw, &target) || len(j.Repair.Bad) == 0 || !isHash(j.Repair.OriginalManifest.Hash, 64) || j.Repair.OriginalManifest.Algorithm != "sha256" {
			return ErrConflict
		}
	}
	old := fileMap(m.selection().Files)
	if j.Repair != nil {
		for name, d := range j.Repair.Bad {
			expected, exists := old[name]
			if !exists || d.Path != name {
				return ErrConflict
			}
			if d.Kind == missingFile {
				continue
			}
			if d.Owner.Inode == 0 || d.Actual.Path != name || d.Actual.Size < 0 || d.Actual.Algorithm != expected.Algorithm || !isHash(d.Actual.Hash, len(expected.Hash)) || d.Actual == expected {
				return ErrConflict
			}
		}
	}
	for _, it := range j.Items {
		if it.RootPart && (it.Reused || path.Dir(it.partPath()) != m.Folder || path.Dir(it.Destination) == m.Folder) {
			return ErrState
		}
		_, bad := j.damage(it.File.Path)
		if it.Reused != (!bad && old[it.File.Path] == it.File) || it.Published {
			return ErrConflict
		}
		if protected(j.State) && !it.Reused && (it.Offset != it.File.Size || it.Owner.Inode == 0) {
			return ErrConflict
		}
	}
	return nil
}

func (q *Queue) Stage(folder, id string) (string, error) {
	candidate, err := q.catalog.candidate(folder, id)
	if err != nil {
		return "", err
	}
	job, _, err := q.submit(candidate.Target, true, nil, id)
	return job, err
}

func (q *Queue) newDestination(dest string) (rootPart bool, err error) {
	dir, err := q.lib.parent(dest, false)
	if errors.Is(err, os.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	defer dir.Close()
	return false, absent(dir, path.Base(dest))
}

func (q *Queue) prepareStage(s hub.Selection, id string) (Job, error) {
	folder := modelDir(s.Revision)
	// The folder claim excludes additions and policy changes from here on.
	if _, err := q.catalog.candidate(folder, id); err != nil {
		return Job{}, err
	}
	base, err := q.store.Installed(folder)
	if err != nil || base == nil || base.Library != q.lib.id {
		return Job{}, ErrConflict
	}
	items, err := plan(s)
	if err != nil {
		return Job{}, err
	}
	prior := fileMap(base.selection().Files)
	for i, it := range items {
		if old, ok := prior[it.File.Path]; ok {
			if err = q.lib.verifyFile(Item{File: old, Destination: it.Destination}, false); err != nil {
				return Job{}, err
			}
			items[i].Reused = old == it.File
		} else {
			items[i].RootPart, err = q.newDestination(it.Destination)
			if err != nil {
				return Job{}, err
			}
		}
	}
	j := Job{Base: base, CreatedAt: time.Now(), ID: randomID(), Library: q.lib.id, State: Queued, Revision: s.Revision, ChoiceIDs: s.ChoiceIDs, Explicit: s.Explicit, Items: items}
	if err = validateUpdate(j); err != nil {
		return Job{}, err
	}
	_, err = j.manifest().encode()
	return j, err
}

func (q *Queue) validateIndexes(e Job) error {
	return hub.ValidateIndexes(e.manifest().selection(), func(p string, v any) error {
		for i, it := range e.Items {
			if it.File.Path != p {
				continue
			}
			dir, err := q.lib.parent(it.partPath(), false)
			if err != nil {
				return err
			}
			defer dir.Close()
			name := path.Base(it.Destination)
			if !it.Reused {
				name = partName(e.ID, i)
			}
			raw, err := readDocument(dir, name)
			if err != nil {
				return err
			}
			return json.Unmarshal(raw, v)
		}
		return ErrConflict
	})
}

func (q *Queue) Discard(id string) error {
	q.mu.Lock()
	e := q.jobs[id]
	if q.closed || e == nil || e.State != Staged || e.stop != nil || q.planning[folded(modelDir(e.Revision))] {
		q.mu.Unlock()
		return ErrState
	}
	if err := q.transition(e, Canceling, nil); err != nil {
		q.mu.Unlock()
		return err
	}
	q.start(e)
	done := e.done
	q.mu.Unlock()
	<-done
	q.mu.Lock()
	defer q.mu.Unlock()
	if e.State != Canceled {
		return ErrConflict
	}
	return nil
}
