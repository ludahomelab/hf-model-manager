package hub

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	shard     = regexp.MustCompile(`(?i)^(.+)-(\d{5})-of-(\d{5})(\.[^.]+)$`)
	quant     = regexp.MustCompile(`(?i)(?:^|[._-])((?:I?Q[0-9]|TQ[0-9])(?:_[A-Z0-9]+)*|BF16|F16|F32)(?:[.-]|$)`)
	precision = regexp.MustCompile(`(?i)(?:^|[._-])(bf16|fp16)(?:[._-]|$)`)
)

func hint(q string) string {
	switch {
	case strings.Contains(q, "Q1"), strings.Contains(q, "Q2"), strings.Contains(q, "Q3"):
		return "High compression, greater quality risk"
	case strings.Contains(q, "Q4"), strings.Contains(q, "Q5"):
		return "Balanced size and quality"
	case strings.Contains(q, "Q6"), strings.Contains(q, "Q8"), strings.Contains(q, "F"):
		return "Higher precision, larger footprint"
	default:
		return "Quality unknown"
	}
}

func weight(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".bin", ".safetensors", ".pt", ".pth", ".ckpt", ".gguf", ".npz":
		return true
	}
	return false
}

func (c *Choice) estimate(bytes int64) {
	c.EstimateBytes = bytes + (bytes+9)/10
	c.EstimateLabel = "Estimated resident RAM or fully offloaded VRAM (weights + 10%, excludes KV cache and runtime)"
}

// Validate numbered sets before offering a partial model as a complete choice.
func groups(names []string) ([][]string, error) {
	var sets [][]string
	byStem := map[string]int{}
	remaining := len(names)
	for _, p := range names {
		m := shard.FindStringSubmatch(p)
		if m == nil {
			remaining--
			sets = append(sets, []string{p})
			continue
		}
		pos, _ := strconv.Atoi(m[2])
		count, _ := strconv.Atoi(m[3])
		if pos < 1 || pos > count || count > len(names) {
			return nil, fmt.Errorf("incomplete shard set for %s", p)
		}
		key := m[1] + m[4]
		i, ok := byStem[key]
		if !ok {
			if count > remaining {
				return nil, fmt.Errorf("missing shards for %s", p)
			}
			remaining -= count
			i = len(sets)
			byStem[key] = i
			sets = append(sets, make([]string, count))
		}
		if len(sets[i]) != count || sets[i][pos-1] != "" {
			return nil, fmt.Errorf("inconsistent shards for %s", p)
		}
		sets[i][pos-1] = p
	}
	for _, set := range sets {
		if slices.Contains(set, "") {
			return nil, fmt.Errorf("incomplete numbered shard set")
		}
	}
	return sets, nil
}

type metadataReader func(string, any) error

// Index members are relative to the index directory and must exist in the pinned tree.
func indexFiles(p string, sizes map[string]int64, read metadataReader) ([]string, error) {
	var idx struct {
		Weights map[string]string `json:"weight_map"`
	}
	if err := read(p, &idx); err != nil {
		return nil, err
	}
	if len(idx.Weights) == 0 {
		return nil, fmt.Errorf("empty weight map in %s", p)
	}
	seen := map[string]bool{}
	var names []string
	for _, rel := range idx.Weights {
		name := path.Join(path.Dir(p), rel)
		if _, ok := sizes[name]; !safeName(rel) || !ok || !weight(name) {
			return nil, fmt.Errorf("invalid shard %q in %s", rel, p)
		}
		if !seen[name] {
			names = append(names, name)
			seen[name] = true
		}
	}
	slices.Sort(names)
	if _, err := groups(names); err != nil {
		return nil, err
	}
	return names, nil
}

func (a *Analysis) buildChoices(components map[string]bool, sizes map[string]int64, read metadataReader) error {
	var regular, metadata []string
	dirs := map[string][]string{}
	indexed := map[string]bool{}
	var indexes []string
	for _, f := range a.Files {
		p := f.Path
		dir, _, nested := strings.Cut(p, "/")
		if nested && components[dir] {
			dirs[dir] = append(dirs[dir], p)
			continue
		}
		switch {
		case weight(p):
			regular = append(regular, p)
		case strings.HasSuffix(p, ".index.json") && weight(strings.TrimSuffix(p, ".index.json")):
			indexes = append(indexes, p)
		case !nested:
			switch p {
			case "config.json", "tokenizer.json", "tokenizer.model", "tokenizer_config.json", "vocab.json", "vocab.txt", "merges.txt", "special_tokens_map.json", "generation_config.json", "quantize_config.json", "added_tokens.json", "preprocessor_config.json", "chat_template.jinja":
				metadata = append(metadata, p)
			}
		}
	}
	add := func(id string, names []string) {
		c := Choice{ID: id, Family: a.family(id), Paths: slices.Clone(names)}
		var bytes int64
		for _, p := range names {
			bytes += sizes[p]
		}
		if id != names[0] {
			c.Paths = append(c.Paths, id)
		}
		switch {
		case strings.EqualFold(path.Ext(id), ".gguf"):
			c.Family = "GGUF"
			if m := quant.FindStringSubmatch(path.Base(id)); m != nil {
				c.Quant = strings.ToUpper(m[1])
			}
			c.Hint = hint(c.Quant)
		case c.Family == "LoRA":
			c.Paths = append(c.Paths, "adapter_config.json")
		default:
			c.Paths = append(c.Paths, metadata...)
		}
		c.estimate(bytes)
		a.Choices = append(a.Choices, c)
	}
	for _, p := range indexes {
		names, err := indexFiles(p, sizes, read)
		if err != nil {
			return err
		}
		for _, name := range names {
			indexed[name] = true
		}
		add(p, names)
	}
	regular = slices.DeleteFunc(regular, func(p string) bool { return indexed[p] })
	sets, err := groups(regular)
	if err != nil {
		return err
	}
	for _, set := range sets {
		add(set[0], set)
	}
	for _, dir := range sortedKeys(dirs) {
		if err := a.component(dir, dirs[dir], sizes, read); err != nil {
			return err
		}
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// Component metadata is shared across precisions. Prefer safetensors over
// equivalent legacy binary exports for the same component and precision.
func (a *Analysis) component(dir string, paths []string, sizes map[string]int64, read metadataReader) error {
	shared := []string{"model_index.json"}
	variants := map[string][]string{}
	for _, p := range paths {
		v := "default"
		if m := precision.FindStringSubmatch(path.Base(p)); m != nil {
			v = strings.ToLower(m[1])
		}
		switch {
		case weight(p):
			variants[v] = append(variants[v], p)
		case strings.Contains(p, ".index.") && strings.HasSuffix(p, ".json"):
			names, err := indexFiles(p, sizes, read)
			if err != nil {
				return err
			}
			variants[v] = append(variants[v], p)
			variants[v] = append(variants[v], names...)
		case slices.Contains([]string{".json", ".txt", ".model", ".jinja", ".bpe", ".vocab", ".spm"}, path.Ext(p)):
			shared = append(shared, p)
		}
	}
	if len(variants) == 0 {
		if len(shared) == 1 {
			return nil
		}
		variants["default"] = nil
	}
	for _, v := range sortedKeys(variants) {
		names := variants[v]
		slices.Sort(names)
		names = slices.Compact(names)
		// Drop a binary export only if its matching safetensors file exists.
		available := map[string]bool{}
		for _, n := range names {
			available[n] = true
		}
		names = slices.DeleteFunc(names, func(n string) bool {
			stem, ext, ok := strings.Cut(n, ".bin")
			return ok && (ext == "" || strings.HasPrefix(ext, ".index.")) && available[stem+".safetensors"+ext]
		})
		var weights []string
		for _, n := range names {
			if weight(n) {
				weights = append(weights, n)
			}
		}
		if _, err := groups(weights); err != nil {
			return err
		}
		a.Choices = append(a.Choices, Choice{ID: "component:" + dir + ":" + v, Family: "Diffusers", Component: dir, Variant: v, Paths: append(slices.Clone(shared), names...)})
	}
	return nil
}
