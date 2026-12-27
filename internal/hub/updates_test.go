package hub

import (
	"encoding/json"
	"slices"
	"testing"
)

func updateTree(names ...string) []File {
	var files []File
	for _, name := range names {
		files = append(files, File{Path: name, Size: 1})
	}
	return files
}

func TestReapplyQuantAndRawPicks(t *testing.T) {
	old := Selection{ChoiceIDs: []string{"a-Q4_K_M-00001-of-00002.gguf"}, Explicit: []string{"manual.bin", "removed.txt"}}
	next := updateTree("a-Q4_K_M-00001-of-00003.gguf", "a-Q4_K_M-00002-of-00003.gguf", "a-Q4_K_M-00003-of-00003.gguf", "manual.bin", "b-Q4_K_M.gguf", "c-Q8_0.gguf")
	s, err := UpdateSelection(old, Revision{}, next)
	if err != nil || !slices.Equal(s.Files, next[:4]) || !slices.Equal(s.Explicit, []string{"manual.bin"}) || !slices.Equal(s.ChoiceIDs, []string{next[0].Path}) {
		t.Fatal(s, err)
	}
	for _, tree := range [][]File{next[:2], updateTree("b-Q4_K_M.gguf", "c-Q4_K_M.gguf"), updateTree("other/b-Q4_K_M.gguf")} {
		if _, err := UpdateSelection(old, Revision{}, tree); err == nil {
			t.Fatal("unsafe match", tree)
		}
	}
}

func TestReapplyComponentAndVariant(t *testing.T) {
	old := Selection{ChoiceIDs: []string{"component:unet:fp16"}, Explicit: []string{"notes.md"}}
	next := updateTree("model_index.json", "unet/config.json", "unet/weights.fp16.safetensors", "notes.md", "unet/weights.bf16.safetensors", "vae/model.safetensors", "demo.mp4")
	s, err := UpdateSelection(old, Revision{}, next)
	if err != nil || !slices.Equal(s.Files, next[:4]) {
		t.Fatal(s, err)
	}
	if _, err = UpdateSelection(old, Revision{}, next[3:]); err == nil {
		t.Fatal("missing component accepted")
	}
}

func TestReapplyIndexAndOptionalExtras(t *testing.T) {
	old := Selection{ChoiceIDs: []string{"model.safetensors"}, Explicit: []string{"picked.mp4"}}
	const index = "model.safetensors.index.json"
	next := updateTree(index, "model-00001-of-00002.safetensors", "model-00002-of-00002.safetensors", "config.json", "picked.mp4", "demo.mp4", "other.safetensors")
	s, err := UpdateSelection(old, Revision{}, next)
	if err != nil || !slices.Equal(s.Files, next[:5]) || !slices.Equal(s.ChoiceIDs, []string{index}) {
		t.Fatal(s, err)
	}
	for _, valid := range []bool{true, false} {
		err := ValidateIndexes(s, func(p string, v any) error {
			if p != index {
				t.Fatal(p)
			}
			names := map[string]string{"a": next[1].Path, "b": next[2].Path}
			if !valid {
				names["b"] = "other.safetensors"
			}
			raw, _ := json.Marshal(map[string]any{"weight_map": names})
			return json.Unmarshal(raw, v)
		})
		if valid != (err == nil) {
			t.Fatal(valid, err)
		}
	}
}
