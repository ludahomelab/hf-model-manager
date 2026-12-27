package hub

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// UpdateSelection uses API tree entries only. Reuse the same companion and
// variant rules as installation. Index contents are checked at staging time.
func UpdateSelection(old Selection, r Revision, tree []File) (Selection, error) {
	a := Analysis{Revision: r, Files: tree}
	sizes := map[string]int64{}
	components := map[string]bool{}
	for _, id := range old.ChoiceIDs {
		if strings.HasPrefix(id, "component:") {
			name, _, _ := strings.Cut(strings.TrimPrefix(id, "component:"), ":")
			components[name] = true
		}
	}
	for _, f := range tree {
		sizes[f.Path] = f.Size
		if f.Path == "adapter_config.json" {
			a.LoRA = &Adapter{}
		}
	}
	a.buildChoices(components, sizes, nil)
	return a.Reapply(old)
}

// Match the exact ID first. A shard count change alters the first shard's
// filename. Prefer the same stem, then a unique quant in the same directory.
func (a Analysis) Reapply(old Selection) (Selection, error) {
	var ids, explicit []string
	for _, id := range old.ChoiceIDs {
		var stems, quants []string
		q := quant.FindStringSubmatch(path.Base(id))
		for _, c := range a.Choices {
			if c.ID == id {
				stems = []string{id}
				break
			}
			if strings.HasPrefix(id, "component:") || path.Dir(c.ID) != path.Dir(id) {
				continue
			}
			if series(c.ID) == series(id) {
				stems = append(stems, c.ID)
			} else if q != nil && strings.EqualFold(q[1], c.Quant) && strings.EqualFold(path.Ext(id), ".gguf") {
				quants = append(quants, c.ID)
			}
		}
		if len(stems) == 0 {
			stems = quants
		}
		if len(stems) != 1 || slices.Contains(ids, stems[0]) {
			return Selection{}, fmt.Errorf("cannot uniquely match %q", id)
		}
		ids = append(ids, stems[0])
	}
	available := map[string]bool{}
	for _, f := range a.Files {
		available[f.Path] = true
	}
	for _, p := range old.Explicit {
		if available[p] {
			explicit = append(explicit, p)
		}
	}
	return a.Select(ids, explicit)
}

func series(name string) string {
	if m := shard.FindStringSubmatch(name); m != nil {
		return m[1] + m[4]
	}
	return strings.TrimSuffix(name, ".index.json")
}

// Standard sharded exports share the index stem. Never guess an arbitrary
// weight map. The staged plan must also agree with the actual pinned index.
func indexedSeries(index string, sizes map[string]int64) ([]string, error) {
	var files []string
	for name := range sizes {
		if weight(name) && series(name) == series(index) {
			files = append(files, name)
		}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no matching weights for %s", index)
	}
	slices.Sort(files)
	return files, shardIssue(files)
}

// ValidateIndexes checks the actual selected documents before an update
// becomes staged. The API tree alone cannot prove an index's membership.
func ValidateIndexes(s Selection, read func(string, any) error) error {
	sizes := map[string]int64{}
	for _, f := range s.Files {
		sizes[f.Path] = f.Size
	}
	for _, f := range s.Files {
		if !weightIndex(f.Path) {
			continue
		}
		actual, err := indexFiles(f.Path, sizes, read)
		if err != nil {
			return err
		}
		expected, err := indexedSeries(f.Path, sizes)
		if err != nil || !slices.Equal(actual, expected) {
			return fmt.Errorf("index membership changed for %s", f.Path)
		}
	}
	return nil
}
