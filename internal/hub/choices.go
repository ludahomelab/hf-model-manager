package hub

import (
	"fmt"
	"mime"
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

// Exclude unsupported weight exports from companion files without offering
// them as native Transformers or Diffusers choices.
func otherExport(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".onnx", ".msgpack", ".h5", ".ot", ".ggml", ".sft", ".onnx_data", ".tflite", ".pb", ".ptl", ".ggjt":
		return true
	}
	return false
}

func (c *Choice) estimate(bytes int64) {
	c.EstimateBytes = bytes + (bytes+9)/10
	c.EstimateLabel = "Estimated resident RAM or fully offloaded VRAM (weights + 10%, excludes KV cache and runtime)"
}

type weightSet struct {
	paths []string
	issue error
}

// Keep observed counts separate from the diagnostic so the UI can explain
// an incomplete set without interpreting filenames or parsing error text.
type incompleteSet struct {
	path         string
	found, total int
}

func (e incompleteSet) Error() string {
	return fmt.Sprintf("incomplete shard set for %s (found %d of %d)", e.path, e.found, e.total)
}

func (c *Choice) unavailable(err error) {
	c.UnavailableReason = err.Error()
	if parts, ok := err.(incompleteSet); ok {
		c.MissingParts = parts.total - parts.found
		c.TotalParts = parts.total
	}
}

// Partition first so a broken series cannot suppress unrelated choices.
// Allocate only for observed files, never for untrusted declared counts.
func groups(names []string) []weightSet {
	var sets []weightSet
	byStem := map[string]int{}
	for _, p := range names {
		m := shard.FindStringSubmatch(p)
		if m == nil {
			sets = append(sets, weightSet{paths: []string{p}})
			continue
		}
		key := m[1] + m[4]
		i, ok := byStem[key]
		if !ok {
			i = len(sets)
			byStem[key] = i
			sets = append(sets, weightSet{})
		}
		sets[i].paths = append(sets[i].paths, p)
	}
	for i := range sets {
		set := &sets[i]
		slices.Sort(set.paths) // five-digit ordinals sort numerically
		var total, previous int
		for j, p := range set.paths {
			m := shard.FindStringSubmatch(p)
			if m == nil {
				continue
			}
			pos, _ := strconv.Atoi(m[2])
			count, _ := strconv.Atoi(m[3])
			if j > 0 && count != total {
				set.issue = fmt.Errorf("inconsistent shard count for %s: expected %d", p, total)
				break
			}
			if pos <= previous || pos > count {
				set.issue = fmt.Errorf("invalid shard position for %s", p)
				break
			}
			total, previous = count, pos
		}
		if set.issue == nil && total > len(set.paths) {
			set.issue = incompleteSet{set.paths[0], len(set.paths), total}
		}
	}
	return sets
}

func shardIssue(names []string) error {
	for _, set := range groups(names) {
		if set.issue != nil {
			return set.issue
		}
	}
	return nil
}

func weightIndex(name string) bool {
	stem, _, ok := strings.Cut(path.Base(name), ".index.")
	return ok && weight(stem) && strings.HasSuffix(name, ".json")
}

type metadataReader func(string, any) error

// Index members are relative to the index directory and must exist in the pinned tree.
func indexFiles(p string, sizes map[string]int64, read metadataReader) ([]string, error) {
	if read == nil {
		return indexedSeries(p, sizes)
	}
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
	if err := shardIssue(names); err != nil {
		return nil, err
	}
	return names, nil
}

const maxAutoCompanion = 64 << 20

// Required companions are selected by name, independently of the analysis
// read limit. Weight indexes are attached directly to their own shard sets.
func loadCompanion(name string) bool {
	switch name {
	case "tokenizer.model", "merges.txt", "chat_template.json", "params.json", "special_tokens_map.json", "added_tokens.json":
		return true
	}
	switch path.Ext(name) {
	case ".tiktoken", ".jinja", ".py":
		return true
	case ".json":
		for _, key := range []string{"config", "tokenizer", "processor", "generation"} {
			if strings.Contains(name, key) {
				return true
			}
		}
	}
	return strings.HasPrefix(name, "vocab.")
}

// Tree metadata provides filenames and sizes without fetching file contents.
func optionalCompanion(f File) bool {
	name := strings.ToLower(path.Base(f.Path))
	if strings.Contains(name, "imatrix") {
		return true
	}
	ext := path.Ext(name)
	kind, _, _ := strings.Cut(mime.TypeByExtension(ext), "/")
	switch kind {
	case "image", "video", "audio":
		return true
	}
	// Minimal containers may have no system MIME database.
	switch ext {
	case ".jpg", ".jpeg", ".png", ".gif", ".bmp", ".webp", ".svg", ".svgz", ".tiff", ".tif", ".ico", ".avif", ".heic", ".heif", ".jxl", ".jp2", ".apng", ".psd",
		".mp4", ".m4v", ".avi", ".mov", ".webm", ".mkv", ".mpeg", ".mpg", ".ogv", ".flv", ".wmv", ".3gp", ".m2ts",
		".mp3", ".wav", ".flac", ".ogg", ".oga", ".m4a", ".opus", ".aac", ".aiff", ".wma", ".mid", ".midi",
		".zip", ".rar", ".7z", ".tar", ".gz", ".tgz", ".bz2", ".tbz", ".tbz2", ".xz", ".txz", ".zst", ".tzst", ".lz", ".lz4", ".lzma", ".br", ".jar", ".whl", ".npz", ".iso", ".cab", ".ar", ".cpio", ".bz", ".z":
		return true
	}
	return f.Size > maxAutoCompanion && !loadCompanion(name)
}

func (a *Analysis) buildChoices(components map[string]bool, sizes map[string]int64, read metadataReader) {
	var regular []string
	metadata := map[string][]string{}
	extras := map[string][]File{}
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
		name := strings.ToLower(path.Base(p))
		switch {
		case weightIndex(p):
			indexes = append(indexes, p)
			continue
		case strings.HasPrefix(name, "vocab.") || strings.HasSuffix(name, "imatrix.bin"):
		// These may have a weight-like extension despite being companion files.
		case weight(p):
			regular = append(regular, p)
			continue
		case otherExport(p) || otherExport(strings.TrimSuffix(p, ".index.json")):
			continue
		}
		folder := path.Dir(p)
		if optionalCompanion(f) {
			extras[folder] = append(extras[folder], f)
		} else {
			metadata[folder] = append(metadata[folder], p)
		}
	}
	add := func(id string, names []string, issue error) {
		c := Choice{ID: id, Family: a.family(id), Paths: slices.Clone(names)}
		var bytes int64
		for _, p := range names {
			bytes += sizes[p]
		}
		if weightIndex(id) {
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
			c.Paths = append(c.Paths, metadata[path.Dir(id)]...)
			c.OptionalExtras = extras[path.Dir(id)]
		}
		if issue != nil {
			c.unavailable(issue)
		} else {
			c.estimate(bytes)
		}
		a.Choices = append(a.Choices, c)
	}
	for _, p := range indexes {
		names, err := indexFiles(p, sizes, read)
		if err != nil {
			add(p, nil, err)
			continue
		}
		for _, name := range names {
			indexed[name] = true
		}
		add(p, names, nil)
	}
	regular = slices.DeleteFunc(regular, func(p string) bool { return indexed[p] })
	for _, set := range groups(regular) {
		add(set.paths[0], set.paths, set.issue)
	}
	for _, dir := range sortedKeys(dirs) {
		a.component(dir, dirs[dir], sizes, read)
	}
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
func (a *Analysis) component(dir string, paths []string, sizes map[string]int64, read metadataReader) {
	shared := []string{"model_index.json"}
	variants := map[string][]string{}
	issues := map[string]error{}
	for _, p := range paths {
		v := "default"
		if m := precision.FindStringSubmatch(path.Base(p)); m != nil {
			v = strings.ToLower(m[1])
		}
		switch {
		case weight(p):
			variants[v] = append(variants[v], p)
		case weightIndex(p):
			names, err := indexFiles(p, sizes, read)
			if err != nil {
				issues[v] = err
			}
			variants[v] = append(variants[v], p)
			variants[v] = append(variants[v], names...)
		case slices.Contains([]string{".json", ".txt", ".model", ".jinja", ".bpe", ".vocab", ".spm"}, path.Ext(p)):
			shared = append(shared, p)
		}
	}
	if len(variants) == 0 {
		if len(shared) == 1 {
			return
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
		if issues[v] == nil {
			issues[v] = shardIssue(weights)
		}
		c := Choice{ID: "component:" + dir + ":" + v, Family: "Diffusers", Component: dir, Variant: v, Paths: append(slices.Clone(shared), names...)}
		if err := issues[v]; err != nil {
			c.unavailable(err)
		}
		a.Choices = append(a.Choices, c)
	}
}
