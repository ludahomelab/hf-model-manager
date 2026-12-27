package download

import (
	"errors"
	"fmt"
	"os"
	"path"
	"slices"
	"time"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
)

func union(old, added []string) []string {
	out := slices.Clone(old)
	for _, v := range added {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// Extend one pinned installation. Mixing commits would make a later exact
// restore impossible. Changing the commit belongs to the staged update path.
func (q *Queue) prepare(s hub.Selection) (Job, error) {
	if _, err := plan(s); err != nil {
		return Job{}, err
	}
	folder := modelDir(s.Revision)
	old, err := q.store.Installed(folder)
	if err != nil {
		return Job{}, err
	}
	dir, err := q.lib.parent(folder+"/"+manifestName, false)
	if err == nil {
		raw, readErr := readDocument(dir, manifestName)
		dir.Close()
		if readErr == nil && !matchesManifest(raw, old) {
			return Job{}, ErrConflict
		}
		err = readErr
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Job{}, err
	}

	prior := map[string]hub.File{}
	var merged hub.Selection
	if old != nil {
		r := old.Revision
		if r.Repo != s.Revision.Repo || r.Ref != s.Revision.Ref || r.SHA != s.Revision.SHA {
			return Job{}, fmt.Errorf("%w: additions require the installed revision", ErrConflict)
		}
		merged = old.selection()
		for _, f := range old.Files {
			prior[f.Path] = f.File
		}
	}
	merged.Revision = s.Revision
	merged.Revision.Tags = slices.Clone(s.Revision.Tags)
	merged.ChoiceIDs = union(merged.ChoiceIDs, s.ChoiceIDs)
	merged.Explicit = union(merged.Explicit, s.Explicit)
	shared := make(map[string]bool)
	for _, f := range s.Files {
		if previous, ok := prior[f.Path]; ok {
			if previous != f {
				return Job{}, fmt.Errorf("%w: %s", ErrConflict, f.Path)
			}
			shared[f.Path] = true
			continue
		}
		merged.Files = append(merged.Files, f)
	}
	items, err := plan(merged)
	if err != nil {
		return Job{}, err
	}
	for i, it := range items {
		if _, installed := prior[it.File.Path]; installed && old.Library == q.lib.id {
			err = q.lib.verifyFile(it, shared[it.File.Path])
			if err == nil {
				items[i].Reused = true
				items[i].RetainedOnly = !shared[it.File.Path]
			}
		} else {
			var dir *os.File
			dir, err = q.lib.parent(it.Destination, false)
			if err == nil {
				err = absent(dir, path.Base(it.Destination))
				dir.Close()
			}
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return Job{}, fmt.Errorf("%s: %w", it.Destination, err)
		}
	}
	j := Job{CreatedAt: time.Now(), ID: randomID(), Library: q.lib.id, State: Queued, Revision: merged.Revision,
		ChoiceIDs: merged.ChoiceIDs, Explicit: merged.Explicit, Items: items}
	_, err = j.manifest().encode()
	return j, err
}

func (q *Queue) Preflight(s hub.Selection) (Space, error) {
	_, space, err := q.submit(s, false, nil, "")
	return space, err
}

func (q *Queue) Enqueue(s hub.Selection) (string, error) {
	id, _, err := q.submit(s, true, nil, "")
	return id, err
}

// Claim just this folder while checking existing hashes. Other transfers,
// checkpoints, cancellation and progress reads must not wait for disk scans.
func (q *Queue) submit(s hub.Selection, start bool, approved []Item, candidate string) (string, Space, error) {
	key := folded(modelDir(s.Revision))
	q.mu.Lock()
	if q.closed {
		q.mu.Unlock()
		return "", Space{}, errShutdown
	}
	if q.planning[key] {
		q.mu.Unlock()
		return "", Space{}, ErrConflict
	}
	e := &entry{Job: Job{Revision: s.Revision}}
	if err := q.unique(e); err != nil {
		q.mu.Unlock()
		return "", Space{}, err
	}
	q.planning[key] = true
	q.planners.Add(1)
	q.mu.Unlock()
	defer q.planners.Done()
	var j Job
	var err error
	if candidate != "" {
		j, err = q.prepareStage(s, candidate)
	} else {
		j, err = q.prepare(s)
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.planning, key)
	if err != nil {
		return "", Space{}, err
	}
	if q.closed {
		return "", Space{}, errShutdown
	}
	if approved != nil && !slices.Equal(approved, j.Items) {
		return "", Space{}, ErrConflict
	}
	e.Job = j
	space, err := q.space(e)
	if !start || err != nil {
		space.Items = j.Items
		return "", space, err
	}
	if err = q.store.Save(j); err != nil {
		return "", space, err
	}
	q.jobs[j.ID] = e
	q.start(e)
	return j.ID, space, nil
}

// EnqueueReviewed repeats planning under the folder claim and rejects a
// changed transfer or reuse set before writing the first job checkpoint.
func (q *Queue) EnqueueReviewed(s hub.Selection, approved []Item) (string, error) {
	if len(approved) == 0 {
		return "", ErrState
	}
	id, _, err := q.submit(s, true, approved, "")
	return id, err
}
