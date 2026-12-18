// Package laneqsink implements the in-repo HTTP receiver ("sink") for
// lane-queue dispatch. It is intentionally small and fail-closed: shadow mode
// validates and accounts without touching settings or codeg; real mode runs
// the codeg acp_connect -> bypass mode -> acp_prompt sequence while holding
// the project and model critical sections.
package laneqsink

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Binding is the complete model identity switched as one unit: provider,
// model, thinking level, and compaction reserve tokens.
type Binding struct {
	Provider      string `json:"provider"`
	Model         string `json:"model"`
	Thinking      string `json:"thinking"`
	ReserveTokens int    `json:"reserve_tokens"`
}

// ErrBannedModel is returned for dead or forbidden model names/forms.
var ErrBannedModel = errors.New("laneqsink: banned model")

// ErrUnboundModel means ticket.model was not a configured placeholder or
// bound concrete model.
var ErrUnboundModel = errors.New("laneqsink: model is not bound in model config")

// DefaultModelBindings is the single built-in placeholder table. Production
// model names live in the config binding; this table only defines the two
// lane placeholders and their default semantics.
func DefaultModelBindings() map[string]Binding {
	return map[string]Binding{
		"STABLE_MODEL": {
			Provider: "gptload", Model: "deepseek-v4.1-flash",
			Thinking: "xhigh", ReserveTokens: 16384,
		},
		"TEMP_MODEL": {
			Provider: "gptload", Model: "deepseek-v4.1-flash",
			Thinking: "max", ReserveTokens: 868928,
		},
	}
}

// DefaultModelsPath returns the operator model-binding file.
func DefaultModelsPath(home string) string {
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	return filepath.Join(home, ".config", "bridge", "laneq-model-bindings.json")
}

// ModelsFile is the on-disk schema. A plain top-level placeholder map is also
// accepted for convenience.
type ModelsFile struct {
	Bindings map[string]Binding `json:"bindings"`
}

// ValidateModel enforces non-empty fields and the hard model denylist.
// Dead model names (including case/separator aliases) and dead gateway/agent
// forms are rejected before any settings or codeg call.
func ValidateModel(b Binding) error {
	b.Provider = strings.TrimSpace(b.Provider)
	b.Model = strings.TrimSpace(b.Model)
	b.Thinking = strings.TrimSpace(b.Thinking)
	if b.Provider == "" || b.Model == "" || b.Thinking == "" {
		return fmt.Errorf("model binding needs provider, model, thinking: %+v", b)
	}
	if b.ReserveTokens < 0 {
		return fmt.Errorf("model binding reserve_tokens must be >= 0")
	}
	p := normModelPart(b.Provider)
	m := normModelPart(b.Model)
	joined := p + "/" + m
	if strings.Contains(joined, "1214") {
		return fmt.Errorf("%w: dead model alias in %s/%s", ErrBannedModel, b.Provider, b.Model)
	}
	if strings.Contains(joined, "apimoor") {
		return fmt.Errorf("%w: apimoor model form", ErrBannedModel)
	}
	if strings.Contains(joined, "codex") {
		return fmt.Errorf("%w: codex model form", ErrBannedModel)
	}
	// Old direct GPT provider/model spellings are not valid Pi gateway
	// bindings. "gptload" is the gateway provider and is allowed; "gpt" and
	// "gpt-*" model names are rejected.
	if p == "gpt" || strings.HasPrefix(p, "gpt-") || strings.HasPrefix(m, "gpt-") ||
		strings.HasPrefix(m, "openai/") {
		return fmt.Errorf("%w: dead gpt model form in %s/%s", ErrBannedModel, b.Provider, b.Model)
	}
	if strings.Contains(m, "deepseek") && strings.Contains(m, "flash-1214") {
		return fmt.Errorf("%w: dead deepseek flash model", ErrBannedModel)
	}
	return nil
}

func normModelPart(s string) string {
	s = strings.TrimSpace(strings.ToLower(s))
	s = strings.ReplaceAll(s, "_", "-")
	return s
}

// LoadModelBindings merges the built-in placeholders with an optional config
// file. Every loaded binding is validated; a banned binding fails closed.
func LoadModelBindings(path string) (map[string]Binding, error) {
	out := DefaultModelBindings()
	if strings.TrimSpace(path) == "" {
		return out, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return out, nil
		}
		return nil, fmt.Errorf("read model bindings: %w", err)
	}
	raw = []byte(strings.TrimSpace(string(raw)))
	if len(raw) == 0 {
		return out, nil
	}
	var file ModelsFile
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("parse model bindings: %w", err)
	}
	entries := file.Bindings
	if len(entries) == 0 {
		// Accept a bare map too.
		var bare map[string]Binding
		if err := json.Unmarshal(raw, &bare); err != nil {
			return nil, fmt.Errorf("parse model bindings: %w", err)
		}
		entries = bare
	}
	for name, b := range entries {
		name = strings.TrimSpace(name)
		if name == "" {
			return nil, fmt.Errorf("model binding has empty placeholder name")
		}
		b.Provider = strings.TrimSpace(b.Provider)
		b.Model = strings.TrimSpace(b.Model)
		b.Thinking = strings.TrimSpace(b.Thinking)
		if err := ValidateModel(b); err != nil {
			return nil, fmt.Errorf("binding %s: %w", name, err)
		}
		out[name] = b
	}
	return out, nil
}

// ResolveModel resolves a ticket model placeholder ("STABLE_MODEL" /
// "TEMP_MODEL") or a concrete binding ("gptload/deepseek-v4.1-flash", or a
// configured model id) to a validated configured Binding. An empty model
// defaults to STABLE_MODEL. Unknown literals are rejected, never guessed.
func ResolveModel(raw string, bindings map[string]Binding) (Binding, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = "STABLE_MODEL"
	}
	normRaw := strings.ReplaceAll(strings.ToLower(raw), "_", "-")
	if strings.Contains(normRaw, "1214") || strings.Contains(normRaw, "apimoor") ||
		strings.Contains(normRaw, "codex") {
		return Binding{}, fmt.Errorf("%w: forbidden model form %q", ErrBannedModel, raw)
	}
	// Placeholder lookup (canonical uppercase, tolerant of case/underscores).
	for name, b := range bindings {
		if strings.EqualFold(name, raw) || strings.EqualFold(strings.ReplaceAll(strings.ToLower(name), "_", "-"), normRaw) {
			if err := ValidateModel(b); err != nil {
				return Binding{}, err
			}
			return b, nil
		}
	}
	// Reject "gptload/" style raw forms unless they resolve to a configured
	// binding below. Dead/unbound prefixed forms are never treated as model
	// names.
	provider, model := "", raw
	if i := strings.Index(raw, "/"); i >= 0 {
		provider, model = raw[:i], raw[i+1:]
		if strings.TrimSpace(provider) == "" || strings.TrimSpace(model) == "" {
			return Binding{}, fmt.Errorf("%w: malformed model %q", ErrUnboundModel, raw)
		}
	}
	for _, b := range bindings {
		if provider != "" {
			if strings.EqualFold(strings.TrimSpace(provider), strings.TrimSpace(b.Provider)) &&
				strings.EqualFold(strings.TrimSpace(model), strings.TrimSpace(b.Model)) {
				if err := ValidateModel(b); err != nil {
					return Binding{}, err
				}
				return b, nil
			}
			continue
		}
		if strings.EqualFold(strings.TrimSpace(model), strings.TrimSpace(b.Model)) {
			if err := ValidateModel(b); err != nil {
				return Binding{}, err
			}
			return b, nil
		}
	}
	return Binding{}, fmt.Errorf("%w: %q", ErrUnboundModel, raw)
}
