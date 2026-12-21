package a2aserver

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"testing"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/a2aproject/a2a-go/v2/a2acrypto"
)

func testCardConfig(backend Backend) CardConfig {
	return CardConfig{
		Backend: backend,
		Runtime: RuntimeInfo{
			ID:        "lease012345",
			Kind:      RuntimeColab,
			URL:       "https://runtime.example/a2a",
			Ephemeral: true,
		},
		ProviderOrg: "bridge",
		ProviderURL: "https://github.com/stickland1101/bridge",
	}
}

func TestAgentCardDiffersPerBackend(t *testing.T) {
	backends := []Backend{BackendClaude, BackendPi, BackendOpenCode, BackendCodex}
	seenVersions := make(map[string]Backend, len(backends))
	seenNames := make(map[string]Backend, len(backends))

	for _, backend := range backends {
		card, err := BuildCard(context.Background(), testCardConfig(backend))
		if err != nil {
			t.Fatalf("BuildCard(%s): %v", backend, err)
		}
		if card.Name == "" || card.Description == "" || card.Version == "" {
			t.Fatalf("BuildCard(%s): name/description/version must be non-empty: %+v", backend, card)
		}
		if prev, dup := seenVersions[card.Version]; dup {
			t.Errorf("BuildCard: %s and %s share version %q", prev, backend, card.Version)
		}
		seenVersions[card.Version] = backend
		if prev, dup := seenNames[card.Name]; dup {
			t.Errorf("BuildCard: %s and %s share name %q", prev, backend, card.Name)
		}
		seenNames[card.Name] = backend

		if !card.Capabilities.Streaming {
			t.Errorf("BuildCard(%s): streaming must be true", backend)
		}
		if card.Capabilities.PushNotifications {
			t.Errorf("BuildCard(%s): pushNotifications must be false on Colab runtimes", backend)
		}
		if !card.Capabilities.ExtendedAgentCard {
			t.Errorf("BuildCard(%s): extendedAgentCard must be true", backend)
		}
		if len(card.Capabilities.Extensions) != 2 {
			t.Errorf("BuildCard(%s): want 2 default extensions, got %d", backend, len(card.Capabilities.Extensions))
		}
		if len(card.SupportedInterfaces) != 1 {
			t.Fatalf("BuildCard(%s): want exactly 1 interface, got %d", backend, len(card.SupportedInterfaces))
		}
		iface := card.SupportedInterfaces[0]
		if iface.URL != "https://runtime.example/a2a" {
			t.Errorf("BuildCard(%s): interface URL = %q", backend, iface.URL)
		}
		if iface.ProtocolBinding != a2a.TransportProtocolJSONRPC {
			t.Errorf("BuildCard(%s): protocol binding = %q, want JSONRPC", backend, iface.ProtocolBinding)
		}
		if iface.ProtocolVersion != a2a.Version {
			t.Errorf("BuildCard(%s): protocol version = %q, want %q", backend, iface.ProtocolVersion, a2a.Version)
		}

		scheme, ok := card.SecuritySchemes[BearerSchemeName]
		if !ok {
			t.Fatalf("BuildCard(%s): missing bearer security scheme", backend)
		}
		bearer, ok := scheme.(a2a.HTTPAuthSecurityScheme)
		if !ok || bearer.Scheme != "bearer" {
			t.Errorf("BuildCard(%s): security scheme is not bearer: %#v", backend, scheme)
		}

		if len(card.Skills) == 0 {
			t.Fatalf("BuildCard(%s): no skills advertised", backend)
		}
		for _, s := range card.Skills {
			if s.ID == "" || s.Name == "" || s.Description == "" || len(s.Tags) == 0 || len(s.Examples) == 0 {
				t.Errorf("BuildCard(%s): incomplete skill %+v", backend, s)
			}
			if !hasTag(s.Tags, ColabEphemeralTag) {
				t.Errorf("BuildCard(%s): skill %q missing %q tag: %v", backend, s.ID, ColabEphemeralTag, s.Tags)
			}
		}
	}
}

func hasTag(tags []string, want string) bool {
	for _, tag := range tags {
		if tag == want {
			return true
		}
	}
	return false
}

func TestAgentCardDiffersPerRuntime(t *testing.T) {
	controlCfg := CardConfig{
		Backend: BackendClaude,
		Runtime: RuntimeInfo{
			ID:   "ctrl-01",
			Kind: RuntimeControl,
			URL:  "https://control.example/a2a",
		},
		ProviderOrg: "bridge",
	}
	colabCfg := testCardConfig(BackendClaude)

	control, err := BuildCard(context.Background(), controlCfg)
	if err != nil {
		t.Fatalf("control card: %v", err)
	}
	colab, err := BuildCard(context.Background(), colabCfg)
	if err != nil {
		t.Fatalf("colab card: %v", err)
	}

	if control.Version == colab.Version {
		t.Errorf("control and colab cards share version %q", control.Version)
	}
	if control.Name == colab.Name {
		t.Errorf("control and colab cards share name %q", control.Name)
	}
	if len(control.Skills) == 0 || hasTag(control.Skills[0].Tags, ColabEphemeralTag) {
		t.Errorf("control card must not carry %q: %v", ColabEphemeralTag, control.Skills[0].Tags)
	}
	if !hasTag(colab.Skills[0].Tags, ColabEphemeralTag) {
		t.Errorf("colab card must carry %q: %v", ColabEphemeralTag, colab.Skills[0].Tags)
	}
	for _, card := range []*a2a.AgentCard{control, colab} {
		if card.Capabilities.PushNotifications {
			t.Errorf("%s advertises push notifications; the bridge cannot accept inbound webhooks", card.Name)
		}
	}
}

func TestPublicCardHidesPrivilegedSkills(t *testing.T) {
	public, err := BuildCard(context.Background(), testCardConfig(BackendClaude))
	if err != nil {
		t.Fatalf("BuildCard: %v", err)
	}
	extended, err := BuildExtendedCard(context.Background(), testCardConfig(BackendClaude))
	if err != nil {
		t.Fatalf("BuildExtendedCard: %v", err)
	}

	if skillByID(public, "deploy") != nil || skillByID(public, "secrets") != nil {
		t.Errorf("public card advertises privileged skills: %+v", public.Skills)
	}
	if skillByID(extended, "deploy") == nil || skillByID(extended, "secrets") == nil {
		t.Errorf("extended card is missing privileged skills")
	}
	if len(extended.Skills) != len(public.Skills)+2 {
		t.Errorf("extended skills = %d, public skills = %d, want public+2", len(extended.Skills), len(public.Skills))
	}
}

func skillByID(card *a2a.AgentCard, id string) *a2a.AgentSkill {
	for i := range card.Skills {
		if card.Skills[i].ID == id {
			return &card.Skills[i]
		}
	}
	return nil
}

func TestBuildCardRejectsIncompleteConfig(t *testing.T) {
	cases := map[string]CardConfig{
		"unknown backend": {Backend: "copilot", Runtime: RuntimeInfo{Kind: RuntimeColab, URL: "https://x.example"}},
		"missing url":     {Backend: BackendClaude, Runtime: RuntimeInfo{Kind: RuntimeColab}},
		"missing kind":    {Backend: BackendClaude, Runtime: RuntimeInfo{URL: "https://x.example"}},
	}
	for name, cfg := range cases {
		if _, err := BuildCard(context.Background(), cfg); err == nil {
			t.Errorf("%s: BuildCard succeeded, want validation error", name)
		}
	}
}

func TestCardSigning(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	signer, err := a2acrypto.NewSigner(a2acrypto.SignerConfig{PrivateKey: key, KeyID: "test-key"})
	if err != nil {
		t.Fatalf("NewSigner: %v", err)
	}
	cfg := testCardConfig(BackendCodex)
	cfg.Signers = []*a2acrypto.Signer{signer}

	card, err := BuildCard(context.Background(), cfg)
	if err != nil {
		t.Fatalf("BuildCard: %v", err)
	}
	if len(card.Signatures) != 1 {
		t.Fatalf("signatures = %d, want 1", len(card.Signatures))
	}

	bare := *card
	bare.Signatures = nil
	raw, err := json.Marshal(&bare)
	if err != nil {
		t.Fatalf("marshal card: %v", err)
	}
	pub, ok := key.Public().(*ecdsa.PublicKey)
	if !ok {
		t.Fatalf("public key has type %T", key.Public())
	}
	verifier := a2acrypto.NewVerifier(a2acrypto.VerifierConfig{
		KeyResolver: a2acrypto.KeyResolverFunc(func(context.Context, string) (crypto.PublicKey, error) {
			return pub, nil
		}),
	})
	if err := verifier.Verify(context.Background(), raw, &card.Signatures[0]); err != nil {
		t.Fatalf("Verify: %v", err)
	}
}
