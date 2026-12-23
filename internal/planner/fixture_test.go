package planner_test

import (
	iofs "io/fs"
	"slices"
	"testing"
	"time"

	"github.com/dklassen/isolate/internal/agent"
	"github.com/dklassen/isolate/internal/network"
	"github.com/dklassen/isolate/internal/ollama"
	"github.com/dklassen/isolate/internal/planner"
	"github.com/dklassen/isolate/internal/service"
)

// The planner tests' own models and profiles: changing the profiles isolate
// ships never changes what these tests expect.
const (
	// fixtureDefault is pi/default's marked default, pinned.
	fixtureDefault       = "test-default:1"
	fixtureDefaultDigest = "d1d1d1"
	// fixtureOther is pi/default's other allowed model, pinned.
	fixtureOther       = "test-other:1"
	fixtureOtherDigest = "d2d2d2"
	// fixtureAblated is pi/ablated's default, allowed by name.
	fixtureAblated = "test-ablated:1"
	// fixtureUnvetted is on the server, but no profile allows it.
	fixtureUnvetted = "unvetted:latest"
)

// fixtureAgents is a registry of pi and claude as isolate defines them (their
// paths, catalogs and dispatch names are the agents' structure), with the
// tests' own profiles in place of the shipped ones.
func fixtureAgents(t *testing.T) agent.Harnesses {
	t.Helper()
	builtin, err := agent.Builtin()
	if err != nil {
		t.Fatal(err)
	}
	pi := *builtin["pi"]
	pi.Profiles = map[string]agent.Profile{
		"default": profile(t, agent.WithSharedInstructions(), agent.WithNetwork(network.Services()), agent.WithServices(ollama.ServiceName), agent.WithModels(
			agent.Default(ollama.Pinned(fixtureDefault, fixtureDefaultDigest)),
			ollama.Pinned(fixtureOther, fixtureOtherDigest),
		)),
		"ablated": profile(t, agent.WithModels(agent.Default(ollama.Named(fixtureAblated))), agent.WithNetwork(network.Services()), agent.WithServices(ollama.ServiceName)),
	}
	claude := *builtin["claude"]
	claude.Profiles = map[string]agent.Profile{
		"default": profile(t, agent.WithSharedInstructions(), agent.WithoutModelResolution(), agent.WithNetwork(network.Open())),
		"host":    profile(t, agent.WithoutModelResolution(), agent.WithNetwork(network.Host())),
	}
	return agent.Harnesses{"pi": &pi, "claude": &claude}
}

// profile is a profile built from opts, failing the test if it can't be.
func profile(t *testing.T, opts ...agent.ProfileOption) agent.Profile {
	t.Helper()
	p, err := agent.NewProfile(opts...)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// fixtureServer is an Ollama server with every fixture model, under the
// pinned digests, plus one no profile allows.
func fixtureServer() fakeCatalog {
	model := func(name, digest string) ollama.Model {
		return ollama.Model{Name: name, Digest: digest, Capabilities: []ollama.Capability{ollama.Tools}, ContextLength: 32768}
	}
	return fakeCatalog{models: []ollama.Model{
		model(fixtureDefault, fixtureDefaultDigest),
		model(fixtureOther, fixtureOtherDigest),
		model(fixtureAblated, "abab"),
		model(fixtureUnvetted, "ffff"),
	}}
}

// without is the server lacking the model called name.
func (f fakeCatalog) without(name string) fakeCatalog {
	f.models = slices.DeleteFunc(slices.Clone(f.models), func(m ollama.Model) bool { return m.Name == name })
	return f
}

// withDigest is the server holding the model called name under digest.
func (f fakeCatalog) withDigest(name, digest string) fakeCatalog {
	f.models = slices.Clone(f.models)
	for i := range f.models {
		if f.models[i].Name == name {
			f.models[i].Digest = digest
		}
	}
	return f
}

// newPlanner is NewForTest, failing the test if New's checks refuse.
func newPlanner(t *testing.T, lookPath func(string) (string, error), now func() time.Time, assets iofs.FS, agents planner.Agents, services ...service.Service) planner.Planner {
	t.Helper()
	p, err := planner.NewForTest(lookPath, now, assets, agents, services...)
	if err != nil {
		t.Fatalf("NewForTest: %v", err)
	}
	return p
}
