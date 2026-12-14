package main

import "github.com/spf13/pflag"

// RunRequest is the resolved intent of one `isolate run` invocation:
// everything the CLI and profile expressed, as data.
type RunRequest struct {
	// ProfilePath is the --profile JSON file that fills in the other
	// fields, or "" for none. Its own relative paths are resolved
	// relative to the profile file, not the working directory.
	ProfilePath string

	// Folder is the one host folder the agent may write to, relative
	// or absolute as typed. Planning creates it if missing.
	Folder string

	// Agent names the agent to run inside the container (pi, claude);
	// the flag default is "pi". Unknown names are a planning error.
	Agent string

	// Model is passed to the agent as --model (e.g.
	// "ollama/qwen3-coder:30b"); "" means use the agent's configured
	// default.
	Model string

	// Network is the network mode: "ollama" (only the host's Ollama
	// port, behind the firewall), "host" (host only, no internet), or
	// "open" (internet and host). The flag default is "ollama".
	Network string

	// Config is an existing host config directory, live-mounted
	// read-write as the agent's config directory. Unlike Folder, it is
	// never created: a typo'd path is a planning error, not an empty
	// config.
	Config string

	// ConfigFile is a single host config file, live-mounted read-write
	// as the agent's top-level config file (claude's ~/.claude.json).
	// Only agents that have one support it.
	ConfigFile string

	// Sessions is a host directory to live-mount as the agent's session
	// history, persisting sessions across runs. Only agents with a
	// separate sessions directory support it; planning creates it if
	// missing.
	Sessions string

	// FirewallLog is an existing host directory where each run gets its
	// own <time>-<agent>-<suffix> subdirectory for firewall drop logs.
	// Only --network ollama has a firewall, so it stays empty in other
	// modes.
	FirewallLog string

	// SecretsFiles are host key=value credential files passed to the
	// container via `container run --env-file` (--secrets-file, a
	// repeatable flag). They are never baked into the image.
	SecretsFiles []string

	// Memory is the `container run --memory` limit (e.g. "4g"); the
	// flag default is "4g". "" runs without a limit.
	Memory string

	// TTY is injected, not a flag: whether stdin was a terminal when
	// the request was built, so scripted runs don't attach one.
	TTY bool

	// AgentArgs are everything after '--', forwarded verbatim to the
	// agent.
	AgentArgs []string

	// Set records which fields were given explicitly on the command
	// line, so the planner can apply profile precedence without a
	// pflag.FlagSet. Produced by the flags→request shim, never by
	// callers hand-building requests in production code.
	Set RunRequestSet
}

// RunRequestSet mirrors RunRequest with one bool per flag, recording
// which values were given explicitly on the command line, so the planner
// can apply profile precedence without a pflag.FlagSet: a field that is
// set wins over the profile, a field that is not set takes the profile's
// value (or keeps its flag default if the profile omits it too).
// TTY, Folder, and AgentArgs are not flags, so they have no entry here.
type RunRequestSet struct {
	// ProfilePath was given as --profile.
	ProfilePath bool
	// Agent was given as --agent.
	Agent bool
	// Model was given as --model.
	Model bool
	// Network was given as --network.
	Network bool
	// Config was given as --config.
	Config bool
	// ConfigFile was given as --config-file.
	ConfigFile bool
	// Sessions was given as --sessions.
	Sessions bool
	// FirewallLog was given as --firewall-log.
	FirewallLog bool
	// SecretsFiles had at least one --secrets-file: Visit reports a
	// repeatable flag once, and the whole CLI array replaces the
	// profile's array, not appends to it.
	SecretsFiles bool
	// Memory was given as --memory.
	Memory bool
}

// buildRequest converts the runFlags pointer bundle into a RunRequest:
// it dereferences the pointers as-is (the profile has not been applied
// yet, so these are the command-line values), captures which flags were
// set explicitly via fs.Visit, and injects TTY from stdinIsTTY.
//
// --secrets-file is an array flag: Visit reports it as set once, and the
// whole CLI array replaces profile values later, so Set.SecretsFiles is
// the only distinction that matters.
func buildRequest(rf *runFlags, folder string, agentArgs []string) (RunRequest, error) { //nolint:unparam // the error is always nil today; the RFC-1 interface reserves it for the profile precedence that 0003 moves here
	var set RunRequestSet
	rf.fs.Visit(func(f *pflag.Flag) {
		switch f.Name {
		case flagProfile:
			set.ProfilePath = true
		case flagAgent:
			set.Agent = true
		case flagModel:
			set.Model = true
		case flagNetwork:
			set.Network = true
		case flagConfig:
			set.Config = true
		case flagConfigFile:
			set.ConfigFile = true
		case flagSessions:
			set.Sessions = true
		case flagFirewallLog:
			set.FirewallLog = true
		case flagSecretsFile:
			set.SecretsFiles = true
		case flagMemory:
			set.Memory = true
		}
	})
	return RunRequest{
		ProfilePath:  *rf.profile,
		Folder:       folder,
		Agent:        *rf.agent,
		Model:        *rf.model,
		Network:      *rf.network,
		Config:       *rf.config,
		ConfigFile:   *rf.configFile,
		Sessions:     *rf.sessions,
		FirewallLog:  *rf.firewallLog,
		SecretsFiles: *rf.secretsFiles,
		Memory:       *rf.memory,
		TTY:          stdinIsTTY(),
		AgentArgs:    agentArgs,
		Set:          set,
	}, nil
}
