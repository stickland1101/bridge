package a2aserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2acrypto"
)

// Backend identifies a coding agent behind an ACP adapter. Cards are per
// backend because Claude, Pi, OpenCode and Codex differ in adapters,
// credentials and tool behaviour (design §3.4).
type Backend string

const (
	BackendClaude   Backend = "claude"
	BackendPi       Backend = "pi"
	BackendOpenCode Backend = "opencode"
	BackendCodex    Backend = "codex"
)

func (b Backend) displayName() (string, bool) {
	switch b {
	case BackendClaude:
		return "claude-code", true
	case BackendPi:
		return "pi", true
	case BackendOpenCode:
		return "opencode", true
	case BackendCodex:
		return "codex", true
	default:
		return "", false
	}
}

func backendDescription(b Backend) string {
	switch b {
	case BackendClaude:
		return "Edits code, runs shell commands and tests through the claude-agent-acp adapter."
	case BackendPi:
		return "Edits code and runs project skills through the pi-acp adapter."
	case BackendOpenCode:
		return "Edits and searches code through the native opencode acp server."
	case BackendCodex:
		return "Edits code and runs shell commands through the codex-acp adapter."
	default:
		return "Coding agent exposed over ACP."
	}
}

// RuntimeKind classifies where a runtime lives.
type RuntimeKind string

const (
	// RuntimeControl is the control-plane host.
	RuntimeControl RuntimeKind = "control"
	// RuntimeExec is a long-lived execution host.
	RuntimeExec RuntimeKind = "exec"
	// RuntimeColab is an ephemeral Colab lease that can be rotated away.
	RuntimeColab RuntimeKind = "colab"
)

// RuntimeInfo describes one runtime instance.
type RuntimeInfo struct {
	// ID is a short, stable runtime identifier (for example a Colab lease id).
	ID string
	// Kind is the runtime class.
	Kind RuntimeKind
	// URL is the absolute base URL where this runtime's JSON-RPC endpoint is
	// mounted.
	URL string
	// Ephemeral marks a runtime that can disappear on short notice. Ephemeral
	// runtimes get the colab-ephemeral tag.
	Ephemeral bool
}

func (r RuntimeInfo) label() string {
	if r.ID != "" {
		return r.ID
	}
	if r.Kind != "" {
		return string(r.Kind)
	}
	return "runtime"
}

// Extension URIs advertised by every bridge runtime.
const (
	ExtensionMCPTools   = "https://bridge.example/extensions/mcp-tools/v1"
	ExtensionACPSession = "https://bridge.example/extensions/acp-session/v1"

	// ColabEphemeralTag marks skills that live on a disposable Colab lease.
	ColabEphemeralTag = "colab-ephemeral"

	// BearerSchemeName is the security scheme name used by bridge runtimes.
	BearerSchemeName = a2a.SecuritySchemeName("bridge-bearer")
)

// CardConfig configures one AgentCard for a (backend, runtime) pair.
type CardConfig struct {
	Backend Backend
	// BackendVersion is the backend's own version, prefixed onto the card
	// version. Optional.
	BackendVersion string
	Runtime        RuntimeInfo
	ProviderOrg    string
	ProviderURL    string
	// Bindings selects the transports advertised on the card. The zero value
	// keeps the historical JSON-RPC-only card.
	Bindings Bindings
	// Extensions overrides the default extension URIs. Empty means the default
	// set (mcp-tools + acp-session).
	Extensions []string
	// Signers, when set, sign the produced card with a2acrypto. Signatures are
	// tamper evidence, not a request credential.
	Signers []*a2acrypto.Signer
}

func (c CardConfig) validate() error {
	if _, ok := c.Backend.displayName(); !ok {
		return fmt.Errorf("a2aserver: unknown backend %q", c.Backend)
	}
	if strings.TrimSpace(c.Runtime.URL) == "" {
		return fmt.Errorf("a2aserver: runtime URL is required")
	}
	if c.Runtime.Kind == "" {
		return fmt.Errorf("a2aserver: runtime kind is required")
	}
	return c.Bindings.Validate()
}

// skill is the code-free advertisement of a capability. It maps 1:1 onto
// a2a.AgentSkill and never carries a schema or code (design §3.4).
type skill struct {
	id      string
	name    string
	desc    string
	tags    []string
	example string
}

func publicSkills(b Backend) []skill {
	switch b {
	case BackendClaude:
		return []skill{
			{id: "claude-code-edit", name: "Edit code", desc: "Read, edit and patch files inside the session working directory.", tags: []string{"edit", "patch"}, example: "Fix the failing test in internal/foo."},
			{id: "claude-shell-test", name: "Run shell and tests", desc: "Run shell commands and project test suites.", tags: []string{"shell", "test"}, example: "Run go test ./... and report failures."},
			{id: "claude-repo-search", name: "Search repository", desc: "Search code with ripgrep and git history.", tags: []string{"search"}, example: "Where is the A2A server handler wired?"},
		}
	case BackendPi:
		return []skill{
			{id: "pi-code-edit", name: "Edit code", desc: "Read and edit files inside the session working directory.", tags: []string{"edit"}, example: "Add a unit test for ParseCard."},
			{id: "pi-skill-run", name: "Run Pi skill", desc: "Invoke an installed Pi project skill.", tags: []string{"skills"}, example: "Run the colab-heavy-task skill."},
			{id: "pi-shell", name: "Run shell", desc: "Run shell commands in the repo.", tags: []string{"shell"}, example: "List the top-level directories."},
		}
	case BackendOpenCode:
		return []skill{
			{id: "opencode-edit", name: "Edit code", desc: "Edit files via the native opencode ACP server.", tags: []string{"edit"}, example: "Rename RenameMe to Renamed."},
			{id: "opencode-search", name: "Search code", desc: "Semantic and text search over the repository.", tags: []string{"search"}, example: "Find callers of NewServer."},
		}
	case BackendCodex:
		return []skill{
			{id: "codex-edit", name: "Edit code", desc: "Apply code edits via the codex-acp adapter.", tags: []string{"edit"}, example: "Implement the retry loop."},
			{id: "codex-shell", name: "Run shell", desc: "Run commands and capture output.", tags: []string{"shell"}, example: "Build the project and show errors."},
		}
	default:
		return nil
	}
}

// privilegedSkills are only served by GetExtendedAgentCard to authenticated
// callers (design §3.4). They are never advertised on the public card.
func privilegedSkills() []skill {
	return []skill{
		{id: "deploy", name: "Deploy", desc: "Deploy the workspace to a remote host and restart services.", tags: []string{"privileged", "deploy"}, example: "Deploy the current branch to staging."},
		{id: "secrets", name: "Secret access", desc: "Read and rotate entries in the secret store.", tags: []string{"privileged", "secrets"}, example: "Rotate the model API token."},
	}
}

func toAgentSkills(skills []skill, backend Backend, runtime RuntimeInfo) []a2a.AgentSkill {
	out := make([]a2a.AgentSkill, 0, len(skills))
	for _, s := range skills {
		tags := append([]string(nil), s.tags...)
		tags = append(tags, string(backend), string(runtime.Kind))
		if runtime.Ephemeral {
			tags = append(tags, ColabEphemeralTag)
		}
		out = append(out, a2a.AgentSkill{
			ID:          s.id,
			Name:        s.name,
			Description: s.desc,
			Tags:        tags,
			Examples:    []string{s.example},
		})
	}
	return out
}

func extensionDecls(uris []string) []a2a.AgentExtension {
	if len(uris) == 0 {
		uris = []string{ExtensionMCPTools, ExtensionACPSession}
	}
	out := make([]a2a.AgentExtension, 0, len(uris))
	for _, u := range uris {
		out = append(out, a2a.AgentExtension{URI: u})
	}
	return out
}

func cardVersion(cfg CardConfig) string {
	v := cfg.BackendVersion
	if v == "" {
		v = string(cfg.Backend)
	}
	id := cfg.Runtime.ID
	if len(id) > 8 {
		id = id[:8]
	}
	if id == "" {
		id = string(cfg.Runtime.Kind)
	}
	return fmt.Sprintf("%s+%s.%s", v, cfg.Runtime.Kind, id)
}

// BuildCard produces the public AgentCard for one (backend, runtime). The
// card is code-free: skills carry only id/name/description/tags/examples.
func BuildCard(ctx context.Context, cfg CardConfig) (*a2a.AgentCard, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	interfaces, err := cfg.Bindings.interfaces(cfg.Runtime.URL)
	if err != nil {
		return nil, err
	}
	display, _ := cfg.Backend.displayName()
	card := &a2a.AgentCard{
		Name:                fmt.Sprintf("%s @ %s", display, cfg.Runtime.label()),
		Description:         fmt.Sprintf("%s via ACP in a %s runtime. %s", display, cfg.Runtime.Kind, backendDescription(cfg.Backend)),
		Version:             cardVersion(cfg),
		SupportedInterfaces: interfaces,
		Capabilities: a2a.AgentCapabilities{
			Streaming:         true,
			PushNotifications: false,
			ExtendedAgentCard: true,
			Extensions:        extensionDecls(cfg.Extensions),
		},
		DefaultInputModes:  []string{"text/plain", "application/json"},
		DefaultOutputModes: []string{"text/plain", "application/json"},
		Skills:             toAgentSkills(publicSkills(cfg.Backend), cfg.Backend, cfg.Runtime),
		SecuritySchemes: a2a.NamedSecuritySchemes{
			BearerSchemeName: a2a.HTTPAuthSecurityScheme{Scheme: "bearer", Description: "bridge bearer token"},
		},
		SecurityRequirements: a2a.SecurityRequirementsOptions{
			a2a.SecurityRequirements{BearerSchemeName: a2a.SecuritySchemeScopes{}},
		},
		Provider: &a2a.AgentProvider{Org: cfg.ProviderOrg, URL: cfg.ProviderURL},
	}
	if len(cfg.Signers) > 0 {
		return SignCard(ctx, card, cfg.Signers)
	}
	return card, nil
}

// BuildExtendedCard produces the authenticated card: the public card plus the
// privileged skills. It is served only by GetExtendedAgentCard.
func BuildExtendedCard(ctx context.Context, cfg CardConfig) (*a2a.AgentCard, error) {
	card, err := BuildCard(ctx, cfg)
	if err != nil {
		return nil, err
	}
	card.Skills = append(card.Skills, toAgentSkills(privilegedSkills(), cfg.Backend, cfg.Runtime)...)
	return card, nil
}

// SignCard signs card with each signer and returns a copy carrying the
// signatures. The input card is not modified. Signers are resolved by the
// caller, so keys can be rotated without rebuilding the card template.
func SignCard(ctx context.Context, card *a2a.AgentCard, signers []*a2acrypto.Signer) (*a2a.AgentCard, error) {
	if card == nil {
		return nil, fmt.Errorf("a2aserver: nil card")
	}
	if len(signers) == 0 {
		return card, nil
	}
	bare := *card
	bare.Signatures = nil
	raw, err := json.Marshal(&bare)
	if err != nil {
		return nil, fmt.Errorf("a2aserver: marshal card: %w", err)
	}
	sigs := append([]a2a.AgentCardSignature(nil), card.Signatures...)
	for i, signer := range signers {
		if signer == nil {
			return nil, fmt.Errorf("a2aserver: nil signer at index %d", i)
		}
		sig, err := signer.Sign(ctx, raw)
		if err != nil {
			return nil, fmt.Errorf("a2aserver: sign card with key %d: %w", i, err)
		}
		sigs = append(sigs, *sig)
	}
	out := bare
	out.Signatures = sigs
	return &out, nil
}
