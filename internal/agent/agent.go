// Package agent is the registry of coding agents that can run inside the
// container.
package agent

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/dklassen/isolate/internal/network"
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
	// Profiles are the ways to run the agent, by name (--profile; "default"
	// when none is named). Each profile has its own store per folder, built
	// from the files in assets/agents/<Name>/profiles/<name>/.
	Profiles map[string]Profile
}

// Profile is one way to run an agent: its run settings, here, and the files
// its stores are built from, in assets/. Command-line flags override the
// run settings. Build one with NewProfile.
type Profile struct {
	model              string
	network            network.Mode
	sharedInstructions bool
}

// ProfileOption sets one of a Profile's run settings.
type ProfileOption func(*Profile)

// NewProfile returns a profile with opts applied. With none, it leaves the
// agent's own model and the --network default, and writes no isolate
// instructions.
func NewProfile(opts ...ProfileOption) Profile {
	var p Profile
	for _, opt := range opts {
		opt(&p)
	}
	return p
}

// WithModel passes model to the agent as --model unless --model is given.
func WithModel(model string) ProfileOption {
	return func(p *Profile) { p.model = model }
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

// Model is passed to the agent as --model unless --model is given; ""
// leaves the agent's own default.
func (p Profile) Model() string { return p.model }

// Network is the network mode unless --network is given; the zero Mode
// leaves the flag default.
func (p Profile) Network() network.Mode { return p.network }

// SharedInstructions reports whether assets/shared/AGENTS.md is written to
// the agent's InstructionsFile on every run.
func (p Profile) SharedInstructions() bool { return p.sharedInstructions }

// agentHome is the home of the unprivileged user entrypoint.sh runs agents as;
// keep in sync with assets/Containerfile.
const agentHome = "/home/agent"

var harnesses = map[string]*Harness{
	"pi": {
		Name:             "pi",
		ConfigDir:        agentHome + "/.pi",
		SessionsDir:      agentHome + "/.pi/agent/sessions",
		SkillsDir:        agentHome + "/.pi/agent/skills",
		InstructionsFile: agentHome + "/.pi/agent/AGENTS.md",
		Profiles: map[string]Profile{
			"default": NewProfile(WithSharedInstructions()),
			// A local ablated model: offline but for the host's Ollama,
			// and it never sees isolate's instructions.
			"ablated": NewProfile(WithModel("ollama/qwen3-coder:30b"), WithNetwork(network.Ollama)),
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
			"default": NewProfile(WithSharedInstructions()),
		},
	},
}

// Lookup returns the agent registered under name. An unknown name is an
// error listing the registered agents.
func Lookup(name string) (*Harness, error) {
	agent, ok := harnesses[name]
	if !ok {
		// Derive the known list from the registry so adding an agent can't
		// leave a stale hint behind.
		names := make([]string, 0, len(harnesses))
		for n := range harnesses {
			names = append(names, n)
		}
		sort.Strings(names)
		return nil, fmt.Errorf("%w %q (known: %s)", errUnknownAgent, name, strings.Join(names, ", "))
	}
	return agent, nil
}
