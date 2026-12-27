package hub

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"
)

type Transformer struct {
	Architectures []string
	ModelType     string        `json:"model_type"`
	Context       int64         `json:"max_position_embeddings"`
	Vocab         int64         `json:"vocab_size"`
	Parameters    int64         `json:"-"`
	Quantization  *Quantization `json:"quantization_config"`
}
type Quantization struct {
	Method    string `json:"quant_method"`
	Bits      int
	GroupSize int `json:"group_size"`
}
type Adapter struct {
	Base    string   `json:"base_model_name_or_path"`
	Rank    int      `json:"r"`
	Alpha   float64  `json:"lora_alpha"`
	Targets []string `json:"-"`
}

// Choice.ID is an exact file path or a component and variant pair.
// Paths includes required metadata. Estimates apply only to weight bytes.
type Choice struct {
	OptionalExtras                              []File // Excluded from Paths unless explicitly picked via Select.
	UnavailableReason                           string // Technical detail. Empty when selectable.
	MissingParts                                int    `json:",omitempty"`
	TotalParts                                  int    `json:",omitempty"`
	ID, Family, Component, Variant, Quant, Hint string
	Paths                                       []string
	EstimateBytes                               int64
	EstimateLabel                               string
}
type Analysis struct {
	Revision    Revision
	Files       []File
	Transformer *Transformer
	LoRA        *Adapter
	Pipeline    string
	Choices     []Choice
}
type Selection struct {
	ChoiceIDs []string
	Explicit  []string // Individually picked paths, including optional extras.
	Revision  Revision
	Files     []File
	Bytes     int64
}

// Select unions choices in tree order. Explicit paths are for raw file picks.
func (a Analysis) Select(ids, explicit []string) (Selection, error) {
	wanted := map[string]bool{}
	for _, p := range explicit {
		wanted[p] = true
	}
	for _, id := range ids {
		i := slices.IndexFunc(a.Choices, func(c Choice) bool { return c.ID == id })
		if i < 0 {
			return Selection{}, fmt.Errorf("unknown choice %q", id)
		}
		if reason := a.Choices[i].UnavailableReason; reason != "" {
			return Selection{}, fmt.Errorf("choice %q unavailable: %s", id, reason)
		}
		for _, p := range a.Choices[i].Paths {
			wanted[p] = true
		}
	}
	s := Selection{Revision: a.Revision, ChoiceIDs: slices.Clone(ids), Explicit: slices.Clone(explicit)}
	for _, f := range a.Files {
		if wanted[f.Path] {
			s.Files = append(s.Files, f)
			s.Bytes += f.Size
			delete(wanted, f.Path)
		}
	}
	if len(wanted) > 0 || len(s.Files) == 0 || s.Bytes < 0 {
		return Selection{}, errors.New("empty or unresolved file selection")
	}
	return s, nil
}

// Analyze only reads the tree, small JSON configs and shard indexes.
func (c *Client) Analyze(ctx context.Context, r Revision) (Analysis, error) {
	files, err := c.tree(ctx, &r)
	if err != nil {
		return Analysis{}, err
	}
	a := Analysis{Revision: r, Files: files}
	sizes := map[string]int64{}
	for _, f := range files {
		sizes[f.Path] = f.Size
	}
	read := func(name string, out any) error {
		size, ok := sizes[name]
		if !ok {
			return nil
		}
		if size > maxMetadata {
			return fmt.Errorf("oversized metadata %s", name)
		}
		_, err := c.get(ctx, "/"+r.Repo+"/resolve/"+r.SHA+"/"+(&url.URL{Path: name}).EscapedPath(), out)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		return nil
	}
	var config struct {
		Transformer
		Text      *Transformer  `json:"text_config"`
		MLX       *Quantization `json:"quantization"`
		Positions int64         `json:"n_positions"`
	}
	// Large configs still belong in the selection even when too large to inspect.
	if sizes["config.json"] <= maxMetadata {
		if err := read("config.json", &config); err != nil {
			return Analysis{}, err
		}
	}
	t := &config.Transformer
	if config.Text != nil {
		if t.Context == 0 {
			t.Context = config.Text.Context
		}
		if t.Vocab == 0 {
			t.Vocab = config.Text.Vocab
		}
	}
	if t.Context == 0 {
		t.Context = config.Positions
	}
	if t.Quantization == nil && config.MLX != nil && (r.Library == "mlx" || slices.Contains(r.Tags, "mlx")) {
		t.Quantization = config.MLX
	}
	t.Parameters = r.Safetensors.Total
	if t.Quantization == nil {
		if _, ok := sizes["quantize_config.json"]; ok {
			q := &Quantization{Method: "gptq"}
			if err := read("quantize_config.json", q); err != nil {
				return Analysis{}, err
			}
			t.Quantization = q
		}
	}
	if _, ok := sizes["config.json"]; ok || t.Quantization != nil || t.Parameters > 0 {
		a.Transformer = t
	}
	if _, ok := sizes["adapter_config.json"]; ok {
		var cfg struct {
			Adapter
			Modules json.RawMessage `json:"target_modules"`
			Type    string          `json:"peft_type"`
		}
		if err := read("adapter_config.json", &cfg); err != nil {
			return Analysis{}, err
		}
		if cfg.Type == "" || strings.EqualFold(cfg.Type, "lora") {
			if len(cfg.Modules) > 0 && json.Unmarshal(cfg.Modules, &cfg.Targets) != nil {
				var target string
				if err := json.Unmarshal(cfg.Modules, &target); err != nil {
					return Analysis{}, err
				}
				cfg.Targets = []string{target}
			}
			a.LoRA = &cfg.Adapter
		}
	}
	var pipeline map[string]json.RawMessage
	if err := read("model_index.json", &pipeline); err != nil {
		return Analysis{}, err
	}
	components := map[string]bool{}
	for k, v := range pipeline {
		if k == "_class_name" {
			if err := json.Unmarshal(v, &a.Pipeline); err != nil {
				return Analysis{}, err
			}
		} else if !strings.HasPrefix(k, "_") {
			var pair []string
			if json.Unmarshal(v, &pair) == nil && len(pair) == 2 && pair[1] != "" {
				components[k] = true
			}
		}
	}
	a.buildChoices(components, sizes, read)
	if err := ctx.Err(); err != nil {
		return Analysis{}, err
	}
	return a, nil
}

func (a Analysis) family(name string) string {
	if strings.HasPrefix(path.Base(name), "adapter_model") && a.LoRA != nil {
		return "LoRA"
	}
	if a.Transformer != nil && a.Transformer.Quantization != nil {
		switch m := strings.ToUpper(a.Transformer.Quantization.Method); m {
		case "GPTQ", "AWQ":
			return m
		}
	}
	if a.Revision.Library == "mlx" || slices.Contains(a.Revision.Tags, "mlx") {
		return "MLX"
	}
	return "Transformers"
}
