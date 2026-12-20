package ollama_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/dklassen/isolate/internal/ollama"
)

const (
	coderDigest   = "06c1097efce0431c2045fe7b2e5108366e43bee1b4603a7aded8f21689e90bca"
	glimmerDigest = "48d59e0e5f2db7772de3d77408f35ee67da3ee92d29a181ff4fed31e64c1e156"
)

var installed = []ollama.Model{
	{Name: "qwen3-coder:30b", Digest: coderDigest},
	{Name: "muse-glimmer-1.5:latest", Digest: glimmerDigest},
	{Name: "llama3.3:latest", Digest: "a6eb4748fd2990ad2952b2335a95a7f952d1a06119a0aa6a2df6cd052a93a3fa"},
}

func names(models []ollama.Model) []string {
	out := make([]string, len(models))
	for i, m := range models {
		out[i] = m.Name
	}
	return out
}

// A profile sees only models that are both on its allowlist and installed on
// the server, whatever else the server has.
func TestResolveOffersOnlyAllowedInstalledModels(t *testing.T) {
	rules := []ollama.Rule{
		ollama.Pinned("qwen3-coder:30b", coderDigest),
		ollama.Named("muse-glimmer-1.5:latest"),
		ollama.Named("qwen4:35b-a3b"), // allowed, but not on this server
	}
	got, err := ollama.Resolve(installed, rules, "qwen3-coder:30b")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if want := []string{"qwen3-coder:30b", "muse-glimmer-1.5:latest"}; !slices.Equal(names(got.Allowed), want) {
		t.Errorf("Allowed = %q, want %q", names(got.Allowed), want)
	}
	if got.Run.Name != "qwen3-coder:30b" {
		t.Errorf("Run = %q, want qwen3-coder:30b", got.Run.Name)
	}
}

// A pinned model is only the model its digest names: under another digest
// it is neither offered nor run.
func TestResolveRefusesPinnedModelWithOtherDigest(t *testing.T) {
	rules := []ollama.Rule{
		ollama.Pinned("qwen3-coder:30b", "0000000000000000000000000000000000000000000000000000000000000000"),
		ollama.Named("muse-glimmer-1.5:latest"),
	}
	_, err := ollama.Resolve(installed, rules, "qwen3-coder:30b")
	if !errors.Is(err, ollama.ErrDigestMismatch) {
		t.Fatalf("err = %v, want ErrDigestMismatch", err)
	}

	got, err := ollama.Resolve(installed, rules, "muse-glimmer-1.5:latest")
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if want := []string{"muse-glimmer-1.5:latest"}; !slices.Equal(names(got.Allowed), want) {
		t.Errorf("Allowed = %q, want %q (the mismatched pin must not be offered)", names(got.Allowed), want)
	}
}

// Digests compare the same with or without Ollama's "sha256:" prefix.
func TestResolveAcceptsPrefixedDigest(t *testing.T) {
	rules := []ollama.Rule{ollama.Pinned("qwen3-coder:30b", "sha256:"+coderDigest)}
	if _, err := ollama.Resolve(installed, rules, "qwen3-coder:30b"); err != nil {
		t.Fatalf("Resolve: %v", err)
	}
}

// Installed is not allowed: a model the profile does not list never runs.
func TestResolveRefusesModelNotOnAllowlist(t *testing.T) {
	rules := []ollama.Rule{ollama.Named("qwen3-coder:30b")}
	_, err := ollama.Resolve(installed, rules, "llama3.3:latest")
	if !errors.Is(err, ollama.ErrNotAllowed) {
		t.Fatalf("err = %v, want ErrNotAllowed", err)
	}
}

// Allowed but absent from this server is its own error, so the user knows
// to pull it rather than to edit the profile.
func TestResolveRefusesAllowedModelNotInstalled(t *testing.T) {
	rules := []ollama.Rule{ollama.Named("qwen4:35b-a3b")}
	_, err := ollama.Resolve(installed, rules, "qwen4:35b-a3b")
	if !errors.Is(err, ollama.ErrNotInstalled) {
		t.Fatalf("err = %v, want ErrNotInstalled", err)
	}
}

// A profile that lists no models allows none: an allowlist fails closed.
func TestResolveWithNoRulesAllowsNothing(t *testing.T) {
	_, err := ollama.Resolve(installed, nil, "qwen3-coder:30b")
	if !errors.Is(err, ollama.ErrNotAllowed) {
		t.Fatalf("err = %v, want ErrNotAllowed", err)
	}
	if !strings.Contains(err.Error(), "allows no models") {
		t.Errorf("err = %q, want it to say the profile allows no models", err)
	}
}
