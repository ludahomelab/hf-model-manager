package hub

import (
	"slices"
	"strings"
	"testing"
)

func exact(t *testing.T, a Analysis, ids []string, want ...string) {
	t.Helper()
	s, err := a.Select(ids, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range s.Files {
		got = append(got, f.Path)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) || s.Bytes != int64(len(want)*10) {
		t.Fatalf("got %v (%d bytes), want %v", got, s.Bytes, want)
	}
}

func TestGGUF(t *testing.T) {
	first := "q/model-Q4_K_M-00001-of-00002.gguf"
	second := "q/model-Q4_K_M-00002-of-00002.gguf"
	other := "model.IQ3_XS.gguf"
	a, err := analyze(t, nil, second, other, first, "model-Q8_0.gguf", "mmproj-F16.gguf")
	if err != nil || len(a.Choices) != 4 {
		t.Fatal(a, err)
	}
	q := a.Choices[0]
	if q.Family != "GGUF" || q.Quant != "Q4_K_M" || q.Hint == "" || q.EstimateBytes != 22 || !strings.Contains(q.EstimateLabel, "VRAM") || a.Choices[1].Quant != "IQ3_XS" {
		t.Fatal(a.Choices)
	}
	exact(t, a, []string{first, other, first}, first, second, other)
	if _, err = a.Select([]string{"Q4"}, nil); err == nil {
		t.Fatal("accepted fuzzy choice")
	}
	if s, err := a.Select(nil, []string{other}); err != nil || s.Bytes != 10 {
		t.Fatal(s, err)
	}
}

func unavailable(t *testing.T, a Analysis, id string) {
	t.Helper()
	for _, choice := range a.Choices {
		if choice.ID != id {
			continue
		}
		if choice.UnavailableReason == "" {
			t.Fatalf("missing reason for %s", id)
		}
		if _, err := a.Select([]string{id}, nil); err == nil || !strings.Contains(err.Error(), choice.UnavailableReason) {
			t.Fatalf("expected selection rejection for %s, got %v", id, err)
		}
		return
	}
	t.Fatalf("missing choice %s", id)
}

func TestIncompleteQuantIsIsolated(t *testing.T) {
	first := "model-Q4_K_M-00001-of-00002.gguf"
	second := "model-Q4_K_M-00002-of-00002.gguf"
	partial := "model-Q8_0-00002-of-00002.gguf"
	a, err := analyze(t, nil, partial, second, first)
	if err != nil || len(a.Choices) != 2 || a.Choices[0].Quant != "Q8_0" || a.Choices[1].Quant != "Q4_K_M" {
		t.Fatal(a, err)
	}
	unavailable(t, a, partial)
	if c := a.Choices[0]; c.MissingParts != 1 || c.TotalParts != 2 {
		t.Fatal(c)
	}
	exact(t, a, []string{first}, first, second)
}

func TestInconsistentPartsHaveNoMissingCount(t *testing.T) {
	first := "q-00001-of-00003.gguf"
	a, err := analyze(t, nil, first, "q-00002-of-00004.gguf")
	if err != nil {
		t.Fatal(err)
	}
	unavailable(t, a, first)
	if c := a.Choices[0]; c.MissingParts != 0 || c.TotalParts != 0 {
		t.Fatal(c)
	}
}

func TestDirectoryMetadata(t *testing.T) {
	weights := "mlx/model.safetensors"
	want := []string{weights, "mlx/chat_template.json", "mlx/processor_config.json", "mlx/params.json", "mlx/tok.tiktoken", "mlx/modeling_custom.py", "mlx/configuration_custom.py", "mlx/notes.md"}
	files := append(slices.Clone(want), "other.txt", "mlx/sub/file.txt", "mlx/other.bin", "mlx/other.onnx", "mlx/other.gguf")
	a, err := analyze(t, map[string]string{"mlx/other.bin.index.json": `{"weight_map":{"a":"other.bin"}}`}, files...)
	if err != nil {
		t.Fatal(err)
	}
	exact(t, a, []string{weights}, want...)
}

func TestTransformersIndex(t *testing.T) {
	idx := "model.safetensors.index.json"
	cfg := map[string]string{
		"config.json":    `{"architectures":["Gemma"],"model_type":"gemma","text_config":{"max_position_embeddings":8192,"vocab_size":42}}`,
		"tokenizer.json": "{}",
		idx:              `{"weight_map":{"a":"a.safetensors","b":"b.safetensors","c":"a.safetensors"}}`,
	}
	a, err := analyze(t, cfg, "a.safetensors", "b.safetensors", "pytorch_model.bin")
	if err != nil {
		t.Fatal(err)
	}
	m := a.Transformer
	if m.Architectures[0] != "Gemma" || m.ModelType != "gemma" || m.Context != 8192 || m.Vocab != 42 || a.Choices[0].Family != "Transformers" {
		t.Fatal(a)
	}
	exact(t, a, []string{idx}, idx, "a.safetensors", "b.safetensors", "config.json", "tokenizer.json")
	for _, body := range []string{cfg[idx], "{bad json", "{}"} {
		cfg[idx] = body
		partial, err := analyze(t, cfg, "a.safetensors", "pytorch_model.bin")
		if err != nil {
			t.Fatal(err)
		}
		unavailable(t, partial, idx)
		exact(t, partial, []string{"pytorch_model.bin"}, "pytorch_model.bin", "config.json", "tokenizer.json")
	}
}

func TestBrokenComponentIsIsolated(t *testing.T) {
	a, err := analyze(t, map[string]string{
		"model_index.json":                       `{"unet":["diffusers","UNet"]}`,
		"unet/model.fp16.safetensors.index.json": "{}",
	}, "unet/model.bf16.safetensors", "unet/model-00001-of-00002.safetensors")
	if err != nil {
		t.Fatal(err)
	}
	unavailable(t, a, "component:unet:fp16")
	unavailable(t, a, "component:unet:default")
	exact(t, a, []string{"component:unet:bf16"}, "model_index.json", "unet/model.bf16.safetensors")
}

func TestLoRA(t *testing.T) {
	a, err := analyze(t, map[string]string{"adapter_config.json": `{"peft_type":"LORA","base_model_name_or_path":"org/base","r":16,"lora_alpha":32,"target_modules":["q_proj","v_proj"]}`}, "adapter_model.safetensors", "model.bin")
	if err != nil {
		t.Fatal(err)
	}
	l := a.LoRA
	if l.Base != "org/base" || l.Rank != 16 || l.Alpha != 32 || len(l.Targets) != 2 || a.Choices[0].Family != "LoRA" {
		t.Fatal(a)
	}
	exact(t, a, []string{"adapter_model.safetensors"}, "adapter_config.json", "adapter_model.safetensors")
}

func TestQuantized(t *testing.T) {
	for family, cfg := range map[string]map[string]string{
		"GPTQ": {"quantize_config.json": `{"bits":4,"group_size":128}`},
		"AWQ":  {"config.json": `{"quantization_config":{"quant_method":"awq","bits":4,"group_size":128}}`},
	} {
		a, err := analyze(t, cfg, "model.safetensors")
		if err != nil {
			t.Fatal(err)
		}
		q := a.Transformer.Quantization
		choice := a.Choices[0]
		if choice.Family != family || q.Bits != 4 || q.GroupSize != 128 || choice.EstimateBytes != 11 || !strings.Contains(choice.EstimateLabel, "VRAM") {
			t.Fatal(a)
		}
		exact(t, a, []string{choice.ID}, "model.safetensors", sortedKeys(cfg)[0])
	}
}

func TestDiffusers(t *testing.T) {
	a, err := analyze(t, map[string]string{
		"model_index.json":                `{"_class_name":"StableDiffusionPipeline","unet":["diffusers","UNet"],"vae":["diffusers","VAE"],"scheduler":["diffusers","Scheduler"],"disabled":[null,null]}`,
		"scheduler/scheduler_config.json": "{}", "unet/config.json": "{}", "vae/config.json": "{}",
	}, "unet/model.fp16.safetensors", "unet/model.bf16.safetensors", "unet/model.safetensors", "unet/model.fp16.bin", "vae/model.fp16.safetensors")
	if err != nil || a.Pipeline != "StableDiffusionPipeline" || len(a.Choices) != 5 {
		t.Fatal(a, err)
	}
	exact(t, a, []string{"component:unet:fp16", "component:scheduler:default"}, "model_index.json", "unet/config.json", "unet/model.fp16.safetensors", "scheduler/scheduler_config.json")
	exact(t, a, []string{"component:unet:bf16"}, "model_index.json", "unet/config.json", "unet/model.bf16.safetensors")
}

func TestOptionalCompanions(t *testing.T) {
	const model = "model.safetensors"
	sizes := map[string]int64{"tokenizer.json": 11 << 20, "demo.mp4": 450 << 20, "imatrix.dat": 30 << 20}
	a, err := analyzeSized(t, map[string]string{"config.json": "{}"}, sizes, model, "tokenizer.json", "README.md", "demo.mp4", "imatrix.dat")
	if err != nil || len(a.Choices) != 1 {
		t.Fatal(a, err)
	}
	defaults, err := a.Select([]string{model}, nil)
	if err != nil || len(defaults.Files) != 4 || defaults.Bytes != 30+(11<<20) {
		t.Fatal(defaults, err)
	}
	if !slices.ContainsFunc(defaults.Files, func(f File) bool { return f.Path == "tokenizer.json" && f.Size == 11<<20 }) {
		t.Fatal(defaults.Files)
	}
	extras := a.Choices[0].OptionalExtras
	if len(extras) != 2 {
		t.Fatal(extras)
	}
	for _, f := range extras {
		if want, ok := sizes[f.Path]; !ok || f.Size != want {
			t.Fatal(f)
		}
		delete(sizes, f.Path)
	}
	if len(sizes) != 1 || sizes["tokenizer.json"] != 11<<20 {
		t.Fatal("expected only demo.mp4 and imatrix.dat as extras", extras)
	}
	s, err := a.Select([]string{model}, []string{"imatrix.dat"})
	if err != nil || len(s.Files) != 5 || s.Bytes != defaults.Bytes+(30<<20) {
		t.Fatal(s, err)
	}
}

func TestCompanionBoundaryAndMedia(t *testing.T) {
	for _, p := range []string{"small.JPG", "a.webm", "b.wav", "c.tar.gz", "d.ZIP", "model-IMATRIX.dat", "vocab.zip"} {
		if !optionalCompanion(File{Path: p, Size: 1}) {
			t.Errorf("auto-included %s", p)
		}
	}
	if optionalCompanion(File{Path: "notes.dat", Size: 64 << 20}) || !optionalCompanion(File{Path: "notes.dat", Size: (64 << 20) + 1}) {
		t.Error("expected inclusive 64 MiB limit")
	}
}

func TestLargeLoadCompanions(t *testing.T) {
	names := []string{"config.json", "tokenizer.json", "tokenizer_config.json", "processor_config.json", "preprocessor_config.json", "generation_config.json", "tokenizer.model", "model.tiktoken", "vocab.bin", "vocab.txt", "merges.txt", "template.jinja", "chat_template.json", "params.json", "modeling_custom.py"}
	sizes := map[string]int64{}
	for _, name := range names {
		sizes[name] = 100 << 20
	}
	a, err := analyzeSized(t, nil, sizes, append(names, "model.safetensors")...)
	if err != nil {
		t.Fatal(err)
	}
	s, err := a.Select([]string{"model.safetensors"}, nil)
	if err != nil || len(s.Files) != len(names)+1 || s.Bytes != int64(len(names))*(100<<20)+10 {
		t.Fatal(s, err)
	}
}
