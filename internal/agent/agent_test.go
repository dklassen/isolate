package agent

import (
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/dklassen/isolate/internal/network"
)

func TestLookupAgent(t *testing.T) {
	for name := range harnesses {
		t.Run(name, func(t *testing.T) {
			agent, err := Lookup(name)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if agent.Name != name {
				t.Fatalf("agent.Name = %q, want %q", agent.Name, name)
			}
		})
	}
}

func TestLookupAgentUnknown(t *testing.T) {
	_, err := Lookup("bogus")
	if !errors.Is(err, errUnknownAgent) {
		t.Fatalf("err = %v, want %v", err, errUnknownAgent)
	}
	// The known list must be derived from the registry, not hardcoded: any
	// agent in harnesses[] has to appear in the failure message for the hint to
	// stay true.
	for name := range harnesses {
		if !strings.Contains(err.Error(), name) {
			t.Fatalf("lookupAgent(bogus) error %q does not mention registered agent %q", err.Error(), name)
		}
	}
}

// Profile settings live here, in the registry, beside the agent they belong
// to; assets/ holds only the files a profile copies.
func TestProfileSettings(t *testing.T) {
	want := map[string]map[string]Profile{
		"pi": {
			"default": NewProfile(WithSharedInstructions()),
			"ablated": NewProfile(WithModel("ollama/qwen3-coder:30b"), WithNetwork(network.Ollama)),
		},
		"claude": {
			"default": NewProfile(WithSharedInstructions()),
		},
	}
	for name, tmpls := range want {
		ag, err := Lookup(name)
		if err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(ag.Profiles, tmpls) {
			t.Errorf("%s Profiles = %v, want %v", name, ag.Profiles, tmpls)
		}
	}
}

// With no options a profile changes nothing: the agent's own model, the
// --network default, and no isolate instructions.
func TestNewProfileDefaults(t *testing.T) {
	p := NewProfile()
	if p.Model() != "" || p.Network() != (network.Mode{}) || p.SharedInstructions() {
		t.Fatalf("NewProfile() = model %q, network %q, shared %v; want all unset",
			p.Model(), p.Network(), p.SharedInstructions())
	}
}

func TestNewProfileOptions(t *testing.T) {
	p := NewProfile(WithModel("m"), WithNetwork(network.Host), WithSharedInstructions())
	if got := p.Model(); got != "m" {
		t.Errorf("Model() = %q, want m", got)
	}
	if got := p.Network(); got != network.Host {
		t.Errorf("Network() = %v, want %v", got, network.Host)
	}
	if !p.SharedInstructions() {
		t.Error("SharedInstructions() = false, want true")
	}
}
