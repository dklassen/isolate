package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	iofs "io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/pflag"

	"github.com/dklassen/isolate/internal/agent"
	"github.com/dklassen/isolate/internal/container"
	"github.com/dklassen/isolate/internal/network"
)

var (
	errBadMountPath    = errors.New("must not contain ':' or newlines (container's -v mount syntax would misparse it)")
	errNotDir          = errors.New("is not a directory")
	errUnsupportedFlag = errors.New("is not supported by agent")
	errDirMissing      = errors.New("does not exist; create it first")
	// errNoContainerBin is what Plan returns when the container CLI is not
	// installed; must(err) prints this verbatim, matching the fatalf
	// wording the pre-planner pipeline used.
	errNoContainerBin = errors.New("cannot find 'container' in PATH")
)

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
func buildRequest(rf *runFlags, folder string, agentArgs []string) (RunRequest, error) { //nolint:unparam // the error is always nil today; the RFC-1 interface reserves it for request validation a later RFC may add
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

// Planner resolves a RunRequest into the container spec to run. It owns:
// agent lookup, all path validation and creation, firewall-log dir naming,
// and network-mode spec mutation. It returns errors; the caller decides
// whether and how to exit.
type Planner struct {
	// LookPath finds the "container" CLI; nil means exec.LookPath.
	LookPath func(string) (string, error)
	// Now stamps the firewall-log run directory; nil means time.Now.
	Now func() time.Time
}

func (p Planner) lookPath(name string) (string, error) {
	if p.LookPath != nil {
		return p.LookPath(name)
	}
	return exec.LookPath(name) //nolint:wrapcheck // Plan discards this error and returns errNoContainerBin with the user-facing wording
}

func (p Planner) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// planned is what Plan hands back: the container spec to run, plus the
// planning artifacts its caller still needs — the resolved container
// binary (so it is not LookPath'd twice), the network mode and resolved
// <folder> for the banner, and this run's firewall log dir, if any.
type planned struct {
	spec         container.Spec
	containerBin string
	network      network.Mode
	absTarget    string
	runLogDir    string
}

// Plan resolves req into the container spec to run. On error, nothing has
// been started and the error is fully formed (flag-prefixed,
// sentinel-wrapped) for the caller to print and exit on.
func (p Planner) Plan(req RunRequest) (planned, error) {
	if req.ProfilePath != "" {
		pf, err := loadProfile(req.ProfilePath)
		if err != nil {
			return planned{}, err
		}
		applyProfile(&req, *pf)
	}
	agent, err := agent.Lookup(req.Agent)
	if err != nil {
		return planned{}, err
	}
	absTarget, err := resolveTarget(req.Folder)
	if err != nil {
		return planned{}, err
	}

	c := container.Spec{
		Image:       container.ImageRef,
		HostAlias:   container.HostAlias,
		HostAliasIP: container.HostAliasIP,
		Mounts:      []container.Mount{{Host: absTarget, Target: "/workspace"}},
		Memory:      req.Memory,
		TTY:         req.TTY,
		Command:     []string{agent.Name},
	}
	netMode, err := network.Parse(req.Network)
	if err != nil {
		return planned{}, err
	}
	netMode.Apply(&c)

	mounts, err := buildMounts(agent, req.Config, req.ConfigFile, req.Sessions)
	if err != nil {
		return planned{}, err
	}
	c.Mounts = append(c.Mounts, mounts...)

	var runLogDir string
	if req.FirewallLog != "" {
		runLogDir, err = p.addFirewallLog(agent.Name, req.FirewallLog)
		if err != nil {
			return planned{}, err
		}
		c.Mounts = append(c.Mounts, container.Mount{Host: runLogDir, Target: network.FirewallLogDir})
	}
	for _, sf := range req.SecretsFiles {
		abs, err := resolveSecretsFile(sf)
		if err != nil {
			return planned{}, err
		}
		c.EnvFiles = append(c.EnvFiles, abs)
	}

	if req.Model != "" {
		c.Command = append(c.Command, "--model", req.Model)
	}
	c.Command = append(c.Command, req.AgentArgs...)

	containerBin, err := p.lookPath("container")
	if err != nil {
		return planned{}, errNoContainerBin
	}
	return planned{spec: c, containerBin: containerBin, network: netMode, absTarget: absTarget, runLogDir: runLogDir}, nil
}

// profile is a saved `isolate run` setup, loaded with --profile. Each
// field fills in the request field of the same name when the command line
// left it unset; fields given on the command line win. Relative paths are
// relative to the profile file, so a checked-in profile works from any
// directory.
type profile struct {
	Agent        string   `json:"agent"`
	Model        string   `json:"model"`
	Network      string   `json:"network"`
	Config       string   `json:"config"`
	ConfigFile   string   `json:"config-file"`
	Sessions     string   `json:"sessions"`
	FirewallLog  string   `json:"firewall-log"`
	SecretsFiles []string `json:"secrets-file"`
	Memory       string   `json:"memory"`
}

func loadProfile(path string) (*profile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("--profile: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	// A misspelled key would otherwise silently drop a setting, such as the
	// network lockdown.
	dec.DisallowUnknownFields()
	var p profile
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("--profile %s: %w", path, err)
	}

	dir := filepath.Dir(path)
	rel := func(s string) string {
		if s == "" || filepath.IsAbs(s) {
			return s
		}
		return filepath.Join(dir, s)
	}
	p.Config = rel(p.Config)
	p.ConfigFile = rel(p.ConfigFile)
	p.Sessions = rel(p.Sessions)
	p.FirewallLog = rel(p.FirewallLog)
	for i, sf := range p.SecretsFiles {
		p.SecretsFiles[i] = rel(sf)
	}
	return &p, nil
}

// applyProfile merges a loaded profile into req: every field the command
// line did not set (req.Set.<Field> false) takes the profile's value; a
// field the command line did set keeps the CLI value. Empty profile fields
// are skipped, so a profile can never clobber a flag default (--memory 4g,
// --network ollama). A --secrets-file given on the CLI replaces the
// profile's array wholesale — no append, no merge.
func applyProfile(req *RunRequest, p profile) {
	set := func(dst *string, val string, given bool) {
		if !given && val != "" {
			*dst = val
		}
	}
	set(&req.Agent, p.Agent, req.Set.Agent)
	set(&req.Model, p.Model, req.Set.Model)
	set(&req.Network, p.Network, req.Set.Network)
	set(&req.Config, p.Config, req.Set.Config)
	set(&req.ConfigFile, p.ConfigFile, req.Set.ConfigFile)
	set(&req.Sessions, p.Sessions, req.Set.Sessions)
	set(&req.FirewallLog, p.FirewallLog, req.Set.FirewallLog)
	set(&req.Memory, p.Memory, req.Set.Memory)
	if !req.Set.SecretsFiles && len(p.SecretsFiles) > 0 {
		req.SecretsFiles = p.SecretsFiles
	}
}

// addFirewallLog validates the firewall-log parent, creating this run's
// random-suffixed subdirectory in it (stamped with p.now()); the caller
// mounts the returned dir.
func (p Planner) addFirewallLog(agent, parent string) (string, error) {
	abs, err := resolveFirewallLog(parent)
	if err != nil {
		return "", err
	}
	return newRunLogDir(abs, agent, p.now())
}

// resolveTarget returns the absolute, symlink-resolved form of the <folder>
// to isolate, creating it if needed.
func resolveTarget(path string) (string, error) {
	abs, err := resolveMountPath("<folder>", path)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(abs, 0o750); err != nil {
		return "", fmt.Errorf("<folder>: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolveMountPath("<folder>", resolved)
	}
	return abs, nil
}

// buildMounts resolves --config, --config-file, and --sessions into mounts
// for the given agent, validating that each flag's mount point is one the
// agent actually supports.
func buildMounts(ag *agent.Agent, config, configFile, sessions string) ([]container.Mount, error) {
	var mounts []container.Mount
	for _, m := range []struct {
		path  string
		mount func(*agent.Agent, string) (container.Mount, error)
	}{
		{config, configMount},
		{configFile, configFileMount},
		{sessions, sessionsMount},
	} {
		if m.path == "" {
			continue
		}
		mnt, err := m.mount(ag, m.path)
		if err != nil {
			return nil, err
		}
		mounts = append(mounts, mnt)
	}
	return mounts, nil
}

func configMount(agent *agent.Agent, config string) (container.Mount, error) {
	abs, err := resolveMountPath("--"+flagConfig, config)
	if err != nil {
		return container.Mount{}, err
	}
	// Unlike --sessions, this is not created on demand: a config
	// directory is something the user already populated, so a typo'd
	// path should fail loudly rather than start the agent against an
	// empty config and silently lose its history and extensions.
	info, err := os.Stat(abs)
	if err != nil {
		return container.Mount{}, fmt.Errorf("--config: %w", err)
	}
	if !info.IsDir() {
		return container.Mount{}, fmt.Errorf("--config: %s %w", abs, errNotDir)
	}
	return container.Mount{Host: abs, Target: agent.ConfigDir}, nil
}

func configFileMount(agent *agent.Agent, configFile string) (container.Mount, error) {
	if agent.ConfigFile == "" {
		return container.Mount{}, fmt.Errorf("--config-file %w %q", errUnsupportedFlag, agent.Name)
	}
	abs, err := resolveMountPath("--"+flagConfigFile, configFile)
	if err != nil {
		return container.Mount{}, err
	}
	if _, err := os.Stat(abs); err != nil {
		return container.Mount{}, fmt.Errorf("--config-file: %w", err)
	}
	return container.Mount{Host: abs, Target: agent.ConfigFile}, nil
}

func sessionsMount(agent *agent.Agent, sessions string) (container.Mount, error) {
	if agent.SessionsDir == "" {
		return container.Mount{}, fmt.Errorf("--sessions %w %q", errUnsupportedFlag, agent.Name)
	}
	abs, err := resolveMountPath("--"+flagSessions, sessions)
	if err != nil {
		return container.Mount{}, err
	}
	if err := os.MkdirAll(abs, 0o750); err != nil {
		return container.Mount{}, fmt.Errorf("--sessions: %w", err)
	}
	return container.Mount{Host: abs, Target: agent.SessionsDir}, nil
}

// resolveMountPath returns the absolute form of a host path to mount,
// prefixing errors with what the path was given as.
func resolveMountPath(what, path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", what, err)
	}
	if err := checkMountHostPath(abs); err != nil {
		return "", fmt.Errorf("%s: %w", what, err)
	}
	return abs, nil
}

// checkMountHostPath rejects host paths that would corrupt a container
// "-v host:container" mount spec: container's -v syntax has no way to
// represent a ":" or a newline inside the host side, so the spec misparses
// (a ":" path reads as a host prefix with the rest as an option).
func checkMountHostPath(path string) error {
	if strings.ContainsAny(path, ":\n") {
		return fmt.Errorf("path %q %w", path, errBadMountPath)
	}
	return nil
}

// resolveSecretsFile validates that a --secrets-file host path exists and
// returns its absolute form, ready to pass to `container run --env-file`.
func resolveSecretsFile(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("--secrets-file: %w", err)
	}
	if _, err := os.Stat(abs); err != nil {
		return "", fmt.Errorf("--secrets-file: %w", err)
	}
	return abs, nil
}

// resolveFirewallLog validates that a --firewall-log host path is an existing
// directory that can be mounted, and returns its absolute form.
func resolveFirewallLog(path string) (string, error) {
	abs, err := resolveMountPath("--"+flagFirewallLog, path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if errors.Is(err, iofs.ErrNotExist) {
		return "", fmt.Errorf("--firewall-log: directory %s %w", abs, errDirMissing)
	}
	if err != nil {
		return "", fmt.Errorf("--firewall-log: %w", err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("--firewall-log: %s %w", abs, errNotDir)
	}
	return abs, nil
}

// newRunLogDir creates this run's own subdirectory of the --firewall-log
// directory, so concurrent runs never share a file and each container sees
// only its own log. Names sort by start time in UTC, like ulogd's
// timestamps; the suffix separates runs started in the same second.
func newRunLogDir(parent, agent string, now time.Time) (string, error) {
	suffix := make([]byte, 2)
	if _, err := rand.Read(suffix); err != nil {
		return "", fmt.Errorf("--firewall-log: %w", err)
	}
	name := now.UTC().Format("20060102T150405Z") + "-" + agent + "-" + hex.EncodeToString(suffix)
	dir := filepath.Join(parent, name)
	if err := os.Mkdir(dir, 0o750); err != nil {
		return "", fmt.Errorf("--firewall-log: %w", err)
	}
	return dir, nil
}
