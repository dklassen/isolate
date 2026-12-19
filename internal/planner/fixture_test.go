package planner_test

import (
	"slices"

	"github.com/dklassen/isolate/internal/agent"
	"github.com/dklassen/isolate/internal/network"
	"github.com/dklassen/isolate/internal/ollama"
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
func fixtureAgents() agent.Harnesses {
	builtin := agent.Builtin()
	pi := *builtin["pi"]
	pi.Profiles = map[string]agent.Profile{
		"default": agent.NewProfile(agent.WithSharedInstructions(), agent.WithModels(
			agent.Default(ollama.Pinned(fixtureDefault, fixtureDefaultDigest)),
			ollama.Pinned(fixtureOther, fixtureOtherDigest),
		)),
		"ablated": agent.NewProfile(agent.WithModels(agent.Default(ollama.Named(fixtureAblated))), agent.WithNetwork(network.Ollama)),
	}
	claude := *builtin["claude"]
	claude.Profiles = map[string]agent.Profile{
		"default": agent.NewProfile(agent.WithSharedInstructions(), agent.WithoutModelResolution()),
	}
	return agent.Harnesses{"pi": &pi, "claude": &claude}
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
