package download

import (
	"slices"
	"time"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
)

type Dashboard struct {
	InterruptedImports     []string
	StagedCount, Available int
	StagedBytes            int64
	Attention, Deleting    []string
	ReminderAt             time.Time
}

func (q *Queue) Dashboard(days int) (Dashboard, error) {
	var d Dashboard
	d.Deleting = q.Deleting()
	q.inbox.Lock()
	for folder := range q.inbox.pending {
		d.InterruptedImports = append(d.InterruptedImports, folder)
	}
	q.inbox.Unlock()
	// Avoid parsing a potentially large tree diff for every page load.
	rows, err := q.catalog.db.Query("SELECT folder_key FROM candidates WHERE ready=1")
	if err != nil {
		return d, err
	}
	defer rows.Close()
	available := map[string]bool{}
	for rows.Next() {
		var key string
		if err = rows.Scan(&key); err != nil {
			return d, err
		}
		available[key] = true
	}
	if err = rows.Err(); err != nil {
		return d, err
	}
	for _, folder := range d.Deleting {
		delete(available, folded(folder))
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, e := range q.jobs {
		if e.State == Complete || e.State == Canceled {
			continue
		}
		delete(available, folded(modelDir(e.Revision)))
		if e.Base == nil {
			continue
		}
		if e.State == Swapping || e.State == Cleaning {
			d.Attention = append(d.Attention, e.Base.Folder)
		}
		if e.State != Staged && e.State != Swapping {
			continue
		}
		d.StagedCount++
		for _, it := range e.Items {
			if !it.Reused {
				d.StagedBytes += it.File.Size
			}
		}
		due := e.StagedAt.AddDate(0, 0, days)
		if d.ReminderAt.IsZero() || due.Before(d.ReminderAt) {
			d.ReminderAt = due
		}
	}
	d.Available = len(available)
	return d, nil
}

type UpdateRow struct {
	Folder                   string
	Revision                 hub.Revision
	Pinned, Fixed, Reversing bool
	Repair, Adopt            bool
	Ignored, JobID           string
	State                    State
	StagedAt                 time.Time
	Candidate                *Candidate
}

func (q *Queue) Updates() ([]UpdateRow, error) {
	models, err := q.catalog.Tracked()
	if err != nil {
		return nil, err
	}
	active := map[string]Job{}
	q.mu.Lock()
	for _, e := range q.jobs {
		if e.State != Complete && e.State != Canceled {
			j := e.Job
			j.Items = slices.Clone(j.Items)
			active[modelDir(e.Revision)] = j
		}
	}
	q.mu.Unlock()
	// A skipped adoption is absent from installed models until the swap commits.
	for _, j := range active {
		if j.Repair != nil && j.Repair.Adopt && !(j.State == Cleaning && !j.Journal.Reverse) {
			models = append(models, TrackedModel{Installed: *j.Base})
		}
	}
	var rows []UpdateRow
	for _, v := range models {
		m := v.Installed
		r := UpdateRow{Folder: m.Folder, Revision: m.Revision, Pinned: v.Pinned, Fixed: v.Fixed, Ignored: v.Ignored, Candidate: v.Candidate}
		if j, ok := active[m.Folder]; ok {
			r.JobID, r.State, r.StagedAt = j.ID, j.State, j.StagedAt
			if j.Base != nil {
				r.Revision = j.Base.Revision
				r.Reversing = j.Journal != nil && j.Journal.Reverse
				c := &Candidate{SHA: j.Revision.SHA}
				if v.Candidate != nil && v.Candidate.SHA == c.SHA {
					c.Outside = v.Candidate.Outside
				}
				if j.Repair != nil {
					r.Repair, r.Adopt = true, j.Repair.Adopt
					for _, it := range j.Items {
						if d, bad := j.damage(it.File.Path); bad {
							kind := "Changed"
							if d.Kind == missingFile {
								kind = "New"
							}
							c.Changes = append(c.Changes, Change{it.File.Path, kind, d.Actual.Size, it.File.Size})
							c.Bytes += it.File.Size
							c.Delta += it.File.Size - d.Actual.Size
						}
					}
				} else {
					c.Changes, c.Bytes, c.Delta = changes(*j.Base, j.manifest().selection())
				}
				r.Candidate = c
			}
		}
		if r.Candidate != nil {
			r.Candidate.Target = hub.Selection{}
		}
		rows = append(rows, r)
	}
	return rows, nil
}
