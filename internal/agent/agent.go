// Package agent is the registry of coding agents that can run inside the
// container.
package agent

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/dklassen/isolate/internal/network"
	"github.com/dklassen/isolate/internal/ollama"
)

var errUnknownAgent = errors.New("unknown agent")

// Harness describes how isolate runs a coding agent inside the container: its
// exec name (also the dispatch key entrypoint.sh uses to choose a binary)
// and the container-side paths its config mount flags target. A zero value
// for ConfigFile or SessionsDir means the agent has no such mount point,
// and the planner rejects the corresponding flag for that agent.
type Harness struct {
	// Name is the agent's exec name, also the dispatch key entrypoint.sh
	// uses to choose a binary.
	Name string
	// ConfigDir is the container-side config directory the config mounts
	// target.
	ConfigDir string
	// ConfigFile is the container-side top-level config file, or "" if the
	// agent has none.
	ConfigFile string
	// SessionsDir is the container-side session-history directory, or "" if
	// the agent has none.
	SessionsDir string
	// SkillsDir is the container-side directory the agent loads skills
	// from, inside ConfigDir, or "" if the agent has none.
	SkillsDir string
	// ProjectsDir is the container-side directory, inside ConfigDir, where
	// the agent keeps state per working directory (claude's memory and
	// transcripts), or "" if it has none. The working directory is always
	// /workspace, so without a per-folder mount every folder shares it.
	ProjectsDir string
	// InstructionsFile is the container-side path, inside ConfigDir, where the
	// agent reads user-level instructions; a profile WithSharedInstructions
	// gets assets/shared/AGENTS.md written there. "" if the agent has none.
	InstructionsFile string
	// Models is how the agent is told which Ollama models it may run, or nil
	// if it cannot be: a profile needs one unless it skips model resolution.
	Models ModelCatalog
	// Profiles are the ways to run the agent, by name (--profile; "default"
	// when none is named). Each profile has its own store per folder, built
	// from the files in assets/agents/<Name>/profiles/<name>/.
	Profiles map[string]Profile
}

// Profile is one way to run an agent: its run settings, here, and the files
// its stores are built from, in assets/. Command-line flags override the
// run settings. Build one with NewProfile.
type Profile struct {
	models             []ollama.Rule
	defaultModel       ollama.Rule
	skipModels         bool
	network            network.Mode
	sharedInstructions bool
}

// ProfileOption sets one of a Profile's run settings.
type ProfileOption func(*Profile)

// NewProfile returns a profile with opts applied. With none, it keeps the
// --network default, writes no isolate instructions, and resolves models with
// an empty allowlist, so it runs none.
func NewProfile(opts ...ProfileOption) Profile {
	var p Profile
	for _, opt := range opts {
		opt(&p)
	}
	return p
}

// ModelRule is one entry of WithModels: an ollama.Rule, or one marked as the
// profile's default with Default.
type ModelRule interface {
	Name() string
	Digest() string
}

// DefaultModel is a rule marked as the model a profile starts with. Being the
// default is the profile's choice, not the model's, so the mark lives here and
// not on ollama.Rule.
type DefaultModel struct{ ollama.Rule }

// Default marks rule as the model the profile starts with unless --model is
// given.
func Default(rule ollama.Rule) DefaultModel { return DefaultModel{rule} }

// WithModels lets the profile run only the Ollama models rules allow, and
// starts it with the one marked Default unless --model is given. isolate
// lists the allowed models the server has for the agent, and refuses to start
// a model that is not one of them. Pin a trusted profile's models with
// ollama.Pinned. It panics unless exactly one rule is marked Default: the
// registry is built at init, so a bad profile fails every run and test.
func WithModels(rules ...ModelRule) ProfileOption {
	allowed := make([]ollama.Rule, len(rules))
	var defaults []ollama.Rule
	for i, r := range rules {
		switch r := r.(type) {
		case DefaultModel:
			allowed[i] = r.Rule
			defaults = append(defaults, r.Rule)
		case ollama.Rule:
			allowed[i] = r
		default:
			panic(fmt.Sprintf("WithModels: %T is neither an ollama.Rule nor a Default", r))
		}
	}
	if len(defaults) != 1 {
		panic(fmt.Sprintf("WithModels: want exactly one rule marked Default, got %d", len(defaults)))
	}
	return func(p *Profile) {
		p.models = allowed
		p.defaultModel = defaults[0]
	}
}

// WithoutModelResolution skips model resolution for the profile: isolate does
// not ask Ollama, check the run's model, or write the agent a catalog, and
// --model passes through as given. For agents whose models are not Ollama's.
// Without it (or WithModels) a profile resolves models and allows none.
func WithoutModelResolution() ProfileOption {
	return func(p *Profile) { p.skipModels = true }
}

// WithNetwork runs in mode unless --network is given.
func WithNetwork(mode network.Mode) ProfileOption {
	return func(p *Profile) { p.network = mode }
}

// WithSharedInstructions writes assets/shared/AGENTS.md to the agent's
// InstructionsFile on every run.
func WithSharedInstructions() ProfileOption {
	return func(p *Profile) { p.sharedInstructions = true }
}

// DefaultModel is the Ollama model the run starts with unless --model is
// given; "" when the profile lists none.
func (p Profile) DefaultModel() string { return p.defaultModel.Name() }

// Models is the profile's model allowlist; empty allows none.
func (p Profile) Models() []ollama.Rule { return p.models }

// ResolvesModels reports whether isolate resolves the profile's models before
// a run; false only WithoutModelResolution.
func (p Profile) ResolvesModels() bool { return !p.skipModels }

// Network is the network mode unless --network is given; the zero Mode
// leaves the flag default.
func (p Profile) Network() network.Mode { return p.network }

// SharedInstructions reports whether assets/shared/AGENTS.md is written to
// the agent's InstructionsFile on every run.
func (p Profile) SharedInstructions() bool { return p.sharedInstructions }

// agentHome is the home of the unprivileged user entrypoint.sh runs agents as;
// keep in sync with assets/Containerfile.
const agentHome = "/home/agent"

// Registry finds a coding agent by name: the built-in one for runs, a fixture
// in tests, so tests don't depend on how isolate's own profiles are set.
type Registry interface {
	Lookup(name string) (*Harness, error)
}

// Harnesses is a Registry of agents by name.
type Harnesses map[string]*Harness

// Builtin is isolate's own registry: the agents and profiles it ships.
func Builtin() Harnesses { return harnesses }

var harnesses = Harnesses{
	"pi": {
		Name:             "pi",
		ConfigDir:        agentHome + "/.pi",
		SessionsDir:      agentHome + "/.pi/agent/sessions",
		SkillsDir:        agentHome + "/.pi/agent/skills",
		InstructionsFile: agentHome + "/.pi/agent/AGENTS.md",
		Models:           piModels{file: agentHome + "/.pi/agent/models.json"},
		Profiles: map[string]Profile{
			// Trusted: only these exact weights, by digest, whichever
			// Ollama server is serving them. Re-pin after pulling a new
			// version (`ollama list` shows the digest).
			"default": NewProfile(WithSharedInstructions(), WithModels(
				Default(ollama.Pinned("muse-glimmer-1.5:latest", "48d59e0e5f2db7772de3d77408f35ee67da3ee92d29a181ff4fed31e64c1e156")),
			)),
			// A local ablated model: offline but for the host's Ollama,
			// and it never sees isolate's instructions. Untrusted, so
			// allowed by name.
			"ablated": NewProfile(WithModels(Default(ollama.Named("qwen3-coder:30b"))), WithNetwork(network.Ollama)),
		},
	},
	"claude": {
		Name:      "claude",
		ConfigDir: agentHome + "/.claude",
		// Inside ConfigDir, not claude's usual ~/.claude.json, so the
		// folder's store holds it with no mount of its own: start.sh sets
		// CLAUDE_CONFIG_DIR, which moves the file there.
		ConfigFile:  agentHome + "/.claude/.claude.json",
		SkillsDir:   agentHome + "/.claude/skills",
		ProjectsDir: agentHome + "/.claude/projects",
		// claude reads ~/.claude/CLAUDE.md, never ~/.claude/AGENTS.md: its
		// AGENTS.md fallback looks only in the project's own dirs.
		InstructionsFile: agentHome + "/.claude/CLAUDE.md",
		Profiles: map[string]Profile{
			// claude runs Anthropic's models, not Ollama's.
			"default": NewProfile(WithSharedInstructions(), WithoutModelResolution()),
		},
	},
}

// Lookup returns the agent registered under name. An unknown name is an
// error listing the registered agents.
func (h Harnesses) Lookup(name string) (*Harness, error) {
	agent, ok := h[name]
	if !ok {
		// Derive the known list from the registry so adding an agent can't
		// leave a stale hint behind.
		names := make([]string, 0, len(h))
		for n := range h {
			names = append(names, n)
		}
		sort.Strings(names)
		return nil, fmt.Errorf("%w %q (known: %s)", errUnknownAgent, name, strings.Join(names, ", "))
	}
	return agent, nil
}
