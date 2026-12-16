// Package agent is the registry of coding agents that can run inside the
// container.
package agent

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

var errUnknownAgent = errors.New("unknown agent")

// Agent describes a coding agent that can run inside the container: its
// exec name (also the dispatch key entrypoint.sh uses to choose a binary)
// and the container-side paths its config mount flags target. A zero value
// for ConfigFile or SessionsDir means the agent has no such mount point,
// and the planner rejects the corresponding flag for that agent.
type Agent struct {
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
}

// agentHome is the home of the unprivileged user entrypoint.sh runs agents as;
// keep in sync with assets/Containerfile.
const agentHome = "/home/agent"

var agents = map[string]*Agent{
	"pi": {
		Name:        "pi",
		ConfigDir:   agentHome + "/.pi",
		SessionsDir: agentHome + "/.pi/agent/sessions",
		SkillsDir:   agentHome + "/.pi/agent/skills",
	},
	"claude": {
		Name:        "claude",
		ConfigDir:   agentHome + "/.claude",
		ConfigFile:  agentHome + "/.claude.json",
		ProjectsDir: agentHome + "/.claude/projects",
	},
}

// Lookup returns the agent registered under name. An unknown name is an
// error listing the registered agents.
func Lookup(name string) (*Agent, error) {
	agent, ok := agents[name]
	if !ok {
		// Derive the known list from the registry so adding an agent can't
		// leave a stale hint behind.
		names := make([]string, 0, len(agents))
		for n := range agents {
			names = append(names, n)
		}
		sort.Strings(names)
		return nil, fmt.Errorf("%w %q (known: %s)", errUnknownAgent, name, strings.Join(names, ", "))
	}
	return agent, nil
}
