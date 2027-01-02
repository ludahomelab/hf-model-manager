package download

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/ludahomelab/hf-model-manager/internal/hub"
)

func fixed(r hub.Revision) bool {
	return r.RefKind == "local" || r.RefKind == "tag" || r.RefKind == "commit" || strings.HasPrefix(r.Ref, "refs/tags/") || isHash(strings.ToLower(r.Ref), 40)
}

type Change struct {
	Path, Kind    string
	Before, After int64
}

type Candidate struct {
	ID, SHA, Problem, Detail string
	Changes, Outside         []Change
	Bytes, Delta             int64
	Target                   hub.Selection
}

type TrackedModel struct {
	Installed     Manifest
	Pinned, Fixed bool
	Ignored       string
	Candidate     *Candidate
}

func (c *Catalog) Tracked() ([]TrackedModel, error) {
	rows, err := c.db.Query(`SELECT m.folder,m.manifest,m.pinned,m.tracked_ref='',coalesce(m.ignored_sha,''),c.result
 FROM models m LEFT JOIN candidates c USING(folder_key)
 WHERE NOT EXISTS(SELECT 1 FROM deletions d WHERE d.folder_key=m.folder_key AND d.completed IS NULL) AND json_extract(CAST(m.manifest AS TEXT),'$.Library')=coalesce((SELECT library FROM pairing),json_extract(CAST(m.manifest AS TEXT),'$.Library')) ORDER BY m.folder`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []TrackedModel
	for rows.Next() {
		var raw, candidate []byte
		var folder string
		var v TrackedModel
		if err = rows.Scan(&folder, &raw, &v.Pinned, &v.Fixed, &v.Ignored, &candidate); err != nil {
			return nil, err
		}
		m, err := decodeManifest(raw, folder)
		if err != nil {
			return nil, err
		}
		v.Installed = *m
		v.Fixed = v.Fixed || fixed(m.Revision)
		if candidate != nil {
			if err = json.Unmarshal(candidate, &v.Candidate); err != nil {
				return nil, err
			}
		}
		result = append(result, v)
	}
	return result, rows.Err()
}

// A slow request must never replace a newer installation, pick or policy.
func (c *Catalog) record(v TrackedModel, result *Candidate) error {
	saved := false
	err := c.write(func(tx *sql.Tx) error {
		key := folded(v.Installed.Folder)
		var raw []byte
		var pinned bool
		var ignored string
		if err := tx.QueryRow("SELECT manifest,pinned,coalesce(ignored_sha,'') FROM models WHERE folder_key=? AND NOT EXISTS(SELECT 1 FROM deletions d WHERE d.folder_key=models.folder_key AND completed IS NULL)", key).Scan(&raw, &pinned, &ignored); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		var paired string
		if err := tx.QueryRow("SELECT COALESCE((SELECT library FROM pairing),?)", v.Installed.Library).Scan(&paired); err != nil {
			return err
		}
		if paired != v.Installed.Library || !matchesManifest(raw, &v.Installed) || pinned || ignored != v.Ignored {
			return nil
		}
		// Cache confirmed tags from old manifests without rewriting the share.
		if v.Fixed {
			if _, err := tx.Exec("UPDATE models SET tracked_ref='', pinned=1 WHERE folder_key=?", key); err != nil {
				return err
			}
		}
		if result == nil {
			_, err := tx.Exec("DELETE FROM candidates WHERE folder_key=?", key)
			return err
		}
		data, err := json.Marshal(result)
		if err != nil {
			return err
		}
		_, err = tx.Exec("INSERT OR REPLACE INTO candidates VALUES(?,?,?)", key, result.Problem == "", data)
		saved = true
		return err
	})
	if err == nil && saved && result.SHA != "" {
		c.notifications.publish("update:"+v.Installed.Folder+":"+result.SHA, "sent", Event{Type: "update_found", Model: v.Installed.Folder, Commit: result.SHA, Message: "New revision available. Review Updates."})
	}
	return err
}

func (c *Catalog) candidate(folder, id string) (Candidate, error) {
	var raw []byte
	var v Candidate
	err := c.db.QueryRow("SELECT result FROM candidates JOIN models USING(folder_key) WHERE folder=? AND pinned=0", folder).Scan(&raw)
	if err != nil || json.Unmarshal(raw, &v) != nil || v.ID != id || v.Problem != "" {
		return v, ErrState
	}
	return v, nil
}

func (q *Queue) Policy(folder, installed, action, sha string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	key := folded(folder)
	if q.closed || q.planning[key] || q.deleting[key] != "" {
		return ErrState
	}
	return q.catalog.write(func(tx *sql.Tx) error {
		var raw, candidate []byte
		if err := tx.QueryRow("SELECT manifest,result FROM models LEFT JOIN candidates USING(folder_key) WHERE folder=? AND installed_sha=? AND tracked_ref<>''", folder, installed).Scan(&raw, &candidate); err != nil {
			return ErrState
		}
		m, err := decodeManifest(raw, folder)
		if err != nil || fixed(m.Revision) || q.unique(&entry{Job: Job{Revision: m.Revision}}) != nil {
			return ErrState
		}
		var ignored string
		switch action {
		case "track", "pin":
		case "ignore":
			var v Candidate
			if json.Unmarshal(candidate, &v) != nil || !isHash(sha, 40) || v.SHA != sha {
				return ErrState
			}
			ignored = sha
		default:
			return ErrState
		}
		if _, err = tx.Exec("DELETE FROM candidates WHERE folder_key=?", key); err != nil {
			return err
		}
		_, err = tx.Exec("UPDATE models SET pinned=?,ignored_sha=?,tracked_ref=ref WHERE folder_key=?", action == "pin", ignored, key)
		return err
	})
}

func fileMap(files []hub.File) map[string]hub.File {
	out := make(map[string]hub.File, len(files))
	for _, f := range files {
		out[f.Path] = f
	}
	return out
}

func diffFiles(before, after []hub.File, exclude map[string]bool) ([]Change, int64, int64) {
	old, next := fileMap(before), fileMap(after)
	var changes []Change
	var size, delta int64
	for _, f := range after {
		prev, exists := old[f.Path]
		if exclude[f.Path] || f == prev {
			continue
		}
		kind := "New"
		if exists {
			kind = "Changed"
		}
		changes = append(changes, Change{f.Path, kind, prev.Size, f.Size})
		size += f.Size
		delta += f.Size - prev.Size
	}
	for _, f := range before {
		if _, exists := next[f.Path]; !exists && !exclude[f.Path] {
			changes = append(changes, Change{f.Path, "Removed", f.Size, 0})
			delta -= f.Size
		}
	}
	return changes, size, delta
}

func changes(m Manifest, target hub.Selection) ([]Change, int64, int64) {
	return diffFiles(m.selection().Files, target.Files, nil)
}

// Checks have no Library dependency. Resolve the installed ref once, then
// compare two immutable API trees. Never fetch payloads or /resolve metadata.
func (t *Tracker) inspect(ctx context.Context, v *TrackedModel) (*Candidate, error) {
	m := v.Installed
	r := m.Revision
	// Older manifests did not distinguish a branch from a tag.
	if r.RefKind == "" && r.Ref != "main" {
		refs, err := t.client.Refs(ctx, r.Repo)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(refs.Tags, func(tag hub.Ref) bool { return tag.Name == r.Ref }) {
			v.Fixed = true
			return nil, nil
		}
		if !slices.ContainsFunc(refs.Branches, func(b hub.Ref) bool { return b.Name == r.Ref }) {
			return nil, errors.New("tracked branch no longer listed")
		}
	}
	head, err := t.client.Resolve(ctx, r.Repo, r.Ref)
	if err != nil {
		return nil, err
	}
	if head.Repo != r.Repo {
		return nil, errors.New("repository moved")
	}
	if head.SHA == r.SHA || head.SHA == v.Ignored {
		return nil, nil
	}
	head.RefKind = "branch"
	if v.Candidate != nil && v.Candidate.SHA == head.SHA && v.Candidate.Problem == "" {
		return v.Candidate, nil
	}
	tree, err := t.client.Tree(ctx, head)
	if err != nil {
		return nil, err
	}
	result := &Candidate{ID: randomID(), SHA: head.SHA}
	target, err := hub.UpdateSelection(m.selection(), head, tree)
	if err == nil {
		_, err = plan(target)
	}
	if err != nil {
		result.Problem = "The saved choices no longer match safely. Review the new revision in Search before updating."
		result.Detail = err.Error()
		return result, nil
	}
	previous, err := t.client.Tree(ctx, r)
	if err != nil {
		return nil, err
	}
	result.Target = target
	result.Changes, result.Bytes, result.Delta = changes(m, target)
	picked := map[string]bool{}
	for _, f := range m.Files {
		picked[f.Path] = true
	}
	for _, f := range target.Files {
		picked[f.Path] = true
	}
	result.Outside, _, _ = diffFiles(previous, tree, picked)
	return result, nil
}
