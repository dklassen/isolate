package agent

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/dklassen/isolate/internal/network"
	"github.com/dklassen/isolate/internal/ollama"
)

// fixture is a registry of two agents, independent of isolate's own.
var fixture = Harnesses{"a": {Name: "a"}, "b": {Name: "b"}}

func TestLookupAgent(t *testing.T) {
	for name := range fixture {
		t.Run(name, func(t *testing.T) {
			agent, err := fixture.Lookup(name)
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
	_, err := fixture.Lookup("bogus")
	if !errors.Is(err, errUnknownAgent) {
		t.Fatalf("err = %v, want %v", err, errUnknownAgent)
	}
	// The known list must be derived from the registry, not hardcoded: every
	// registered agent has to appear in the failure message for the hint to
	// stay true.
	for name := range fixture {
		if !strings.Contains(err.Error(), name) {
			t.Fatalf("Lookup(bogus) error %q does not mention registered agent %q", err.Error(), name)
		}
	}
}

// A profile's settings are what its options say; with none it changes
// nothing (the --network default, no isolate instructions) and resolves
// models with an empty allowlist; a later option of the same kind wins.
func TestNewProfile(t *testing.T) {
	type settings struct {
		// defaultModel is the Ollama model the run starts with.
		defaultModel string
		network      network.Mode
		shared       bool
		// skipsModels: the profile opted out of model resolution; by
		// default a profile resolves its models, and allows none unless
		// WithModels lists them.
		skipsModels bool
	}
	tests := []struct {
		name string
		opts []ProfileOption
		want settings
	}{{
		name: "no options",
	}, {
		name: "network",
		opts: []ProfileOption{WithNetwork(network.Host)},
		want: settings{network: network.Host},
	}, {
		name: "shared instructions",
		opts: []ProfileOption{WithSharedInstructions()},
		want: settings{shared: true},
	}, {
		name: "models: the marked default, wherever it is listed",
		opts: []ProfileOption{WithModels(ollama.Named("a:1"), Default(ollama.Named("b:2")), ollama.Named("c:3"))},
		want: settings{defaultModel: "b:2"},
	}, {
		name: "all",
		opts: []ProfileOption{WithModels(Default(ollama.Named("a:1"))), WithNetwork(network.Ollama), WithSharedInstructions()},
		want: settings{defaultModel: "a:1", network: network.Ollama, shared: true},
	}, {
		name: "without model resolution",
		opts: []ProfileOption{WithoutModelResolution()},
		want: settings{skipsModels: true},
	}, {
		name: "the last of a kind wins",
		opts: []ProfileOption{WithNetwork(network.Open), WithNetwork(network.Host)},
		want: settings{network: network.Host},
	}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := NewProfile(tt.opts...)
			if got := (settings{p.DefaultModel(), p.Network(), p.SharedInstructions(), !p.ResolvesModels()}); got != tt.want {
				t.Errorf("NewProfile() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// The allowlist is every listed rule, the default included, in the order
// given.
func TestWithModelsKeepsOrder(t *testing.T) {
	p := NewProfile(WithModels(ollama.Named("a:1"), Default(ollama.Pinned("b:2", "bb")), ollama.Named("c:3")))
	want := []ollama.Rule{ollama.Named("a:1"), ollama.Pinned("b:2", "bb"), ollama.Named("c:3")}
	if !reflect.DeepEqual(p.Models(), want) {
		t.Errorf("Models() = %v, want %v", p.Models(), want)
	}
}

// Exactly one listed model is the default: none or two is a registry
// mistake, caught when the registry is built.
func TestWithModelsNeedsExactlyOneDefault(t *testing.T) {
	for name, rules := range map[string][]ModelRule{
		"none": {ollama.Named("a:1"), ollama.Named("b:2")},
		"two":  {Default(ollama.Named("a:1")), Default(ollama.Named("b:2"))},
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				r := recover()
				if r == nil {
					t.Fatal("WithModels did not panic")
				}
				if msg := fmt.Sprint(r); !strings.Contains(msg, "exactly one") {
					t.Errorf("panic = %q, want it to say exactly one default", msg)
				}
			}()
			WithModels(rules...)
		})
	}
}
