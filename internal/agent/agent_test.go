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

// A profile's settings are what its options say; with none it changes
// nothing (the agent's own model, the --network default, no isolate
// instructions), and a later option of the same kind wins.
func TestNewProfile(t *testing.T) {
	type settings struct {
		model   string
		network network.Mode
		shared  bool
	}
	tests := []struct {
		name string
		opts []ProfileOption
		want settings
	}{{
		name: "no options",
	}, {
		name: "model",
		opts: []ProfileOption{WithModel("m")},
		want: settings{model: "m"},
	}, {
		name: "network",
		opts: []ProfileOption{WithNetwork(network.Host)},
		want: settings{network: network.Host},
	}, {
		name: "shared instructions",
		opts: []ProfileOption{WithSharedInstructions()},
		want: settings{shared: true},
	}, {
		name: "all",
		opts: []ProfileOption{WithModel("m"), WithNetwork(network.Ollama), WithSharedInstructions()},
		want: settings{model: "m", network: network.Ollama, shared: true},
	}, {
		name: "the last of a kind wins",
		opts: []ProfileOption{WithModel("a"), WithNetwork(network.Open), WithModel("b"), WithNetwork(network.Host)},
		want: settings{model: "b", network: network.Host},
	}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := NewProfile(tt.opts...)
			if got := (settings{p.Model(), p.Network(), p.SharedInstructions()}); got != tt.want {
				t.Errorf("NewProfile() = %+v, want %+v", got, tt.want)
			}
		})
	}
}
