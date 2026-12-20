// Package planner resolves a RunRequest into the container spec to run.
package planner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	iofs "io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/dklassen/isolate/internal/agent"
	"github.com/dklassen/isolate/internal/container"
	"github.com/dklassen/isolate/internal/network"
	"github.com/dklassen/isolate/internal/ollama"
	"github.com/dklassen/isolate/internal/realpath"
)

var (
	errBadMountPath    = errors.New("must not contain ':' or newlines (container's -v mount syntax would misparse it)")
	errNotDir          = errors.New("is not a directory")
	errUnsupportedFlag = errors.New("is not supported by agent")
	errHoldsState      = errors.New("overlaps isolate's own state, which would be mounted into the run; pick a path that neither contains it nor is inside it")
	// errNoContainerBin is what Plan returns when the container CLI is not
	// installed; must(err) prints this verbatim, matching the fatalf
	// wording the pre-planner pipeline used.
	errNoContainerBin = errors.New("cannot find 'container' in PATH")
)

// RunRequest is the resolved intent of one `isolate run` invocation:
// everything the CLI and profile expressed, as data.
type RunRequest struct {
	// Folder is the one host folder the agent may write to, relative
	// or absolute as typed. It must already exist.
	Folder string

	// Agent names the agent to run inside the container (pi, claude);
	// the flag default is "pi". Unknown names are a planning error.
	Agent string

	// Model is --model as given: an Ollama model name (e.g.
	// "qwen3-coder:30b") for a profile that resolves models; "" means the
	// profile's default model, or none for a profile that skips resolution.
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
	// as the agent's top-level config file (claude's .claude.json).
	// Only agents that have one support it.
	ConfigFile string

	// Sessions is a host directory to live-mount as the agent's session
	// history, persisting sessions across runs. Only agents with a
	// separate sessions directory support it; it must already exist.
	Sessions string

	// FirewallLog is an existing host directory where each run gets its
	// own <time>-<agent>-<suffix> subdirectory for firewall drop logs.
	// "" means isolate's own data dir (<data>/isolate/firewall) for a run
	// with a firewall (--network ollama), and no log otherwise.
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

	// Profile names one of the agent's profiles (agent.Harness.Profiles):
	// its run settings and the files its store is built from; "" means
	// "default".
	Profile string

	// Set records which profile-settable fields were given explicitly on
	// the command line, so the planner can apply profile precedence
	// without a pflag.FlagSet. Produced by the flags→request shim, never by
	// callers hand-building requests in production code.
	Set RunRequestSet
}

// RunRequestSet records which of the fields a profile can set were given
// explicitly on the command line: a field that is set wins over the profile,
// one that is not takes the profile's value (or keeps its flag default if
// the profile leaves it empty).
type RunRequestSet struct {
	// Network was given as --network.
	Network bool
}

// Planner resolves a RunRequest into the container spec to run. It owns:
// agent lookup, all path validation and creation, firewall-log dir naming,
// and network-mode spec mutation. It returns errors; the caller decides
// whether and how to exit. Build one with New.
type Planner struct {
	// lookPath finds the "container" CLI.
	lookPath func(string) (string, error)
	// now stamps the firewall-log run directory.
	now func() time.Time
	// agents finds the agent a run names.
	agents agent.Registry
	// catalog lists the models on the host's Ollama server, to check a
	// profile's model allowlist against. Required: a nil catalog panics on
	// the first plan of a profile that resolves models.
	catalog ollama.Catalog
	// assets holds the files central config stores are built from: each
	// profile's files and the shared skills and instructions; nil means none.
	assets iofs.FS
}

// New returns a Planner with the production dependencies: exec.LookPath
// for the container CLI, time.Now for run-log dir stamps, and assets, laid out as
// agents/<agent>/profiles/<name>/{initial,managed} plus shared/. agents is
// the registry runs name agents from; catalog is the host's Ollama server. Tests inside this package override the deps via
// their own constructor.
func New(assets iofs.FS, agents agent.Registry, catalog ollama.Catalog) Planner {
	return Planner{lookPath: exec.LookPath, now: time.Now, assets: assets, agents: agents, catalog: catalog}
}

// Planned is what Plan hands back: the container spec to run, plus the
// planning artifacts its caller still needs — the resolved container
// binary (so it is not LookPath'd twice), the network mode and resolved
// <folder> for the banner, and this run's firewall log dir, if any.
type Planned struct {
	// Spec is the container spec to run.
	Spec container.Spec
	// ContainerBin is the resolved "container" CLI path.
	ContainerBin string
	// Network is the network mode the spec was built for.
	Network network.Mode
	// AbsTarget is the resolved, symlink-resolved <folder>.
	AbsTarget string
	// RunLogDir is this run's firewall log directory, or "" when the run
	// has no firewall and --firewall-log was not given.
	RunLogDir string
	// StateDir is the folder's central config store mounted as the agent's
	// config dir, or "" when the run used an explicit config or none.
	StateDir string
	// Models are the models the run may use: the allowed ones the Ollama
	// server has. nil when the profile skips model resolution.
	Models []string
}

// Plan resolves req into the container spec to run; ctx bounds the checks
// that ask other services (the Ollama server). On error, nothing has
// been started and the error is fully formed (flag-prefixed,
// sentinel-wrapped) for the caller to print and exit on.
func (p Planner) Plan(ctx context.Context, req RunRequest) (Planned, error) {
	ag, err := p.agents.Lookup(req.Agent)
	if err != nil {
		return Planned{}, fmt.Errorf("%w", err)
	}
	prof, err := resolveProfile(ag, req.Profile)
	if err != nil {
		return Planned{}, err
	}
	prof.apply(&req)
	absTarget, err := resolveTarget(req.Folder)
	if err != nil {
		return Planned{}, err
	}

	host := network.HostAddr{Alias: container.HostAlias, IP: container.HostAliasIP}
	c := container.Spec{
		Image:       container.ImageRef,
		HostAlias:   host.Alias,
		HostAliasIP: host.IP,
		Mounts:      []container.Mount{bind(absTarget, "/workspace")},
		Memory:      req.Memory,
		TTY:         req.TTY,
		Command:     []string{ag.Name},
	}
	netMode, err := network.Parse(req.Network)
	if err != nil {
		return Planned{}, fmt.Errorf("%w", err)
	}
	netMode.Apply(&c, host)

	// Everything that only checks runs before anything that writes (the
	// store, the firewall run dir), so a failed plan leaves no state behind:
	// at most isolate's own, empty data dir, which the overlap check creates.
	for _, sf := range req.SecretsFiles {
		abs, err := resolveSecretsFile(sf)
		if err != nil {
			return Planned{}, err
		}
		c.EnvFiles = append(c.EnvFiles, abs.String())
	}
	fwLog, err := planFirewallLog(req.FirewallLog, netMode)
	if err != nil {
		return Planned{}, err
	}
	models, err := p.resolveModels(ctx, ag, prof, req.Model)
	if err != nil {
		return Planned{}, err
	}
	containerBin, err := p.lookPath("container")
	if err != nil {
		// The resolved error is an implementation detail; the user-facing
		// wording is errNoContainerBin.
		return Planned{}, errNoContainerBin
	}

	stateDir, mounts, err := p.configMounts(ag, prof, req, absTarget)
	if err != nil {
		return Planned{}, err
	}
	if err := models.write(stateDir); err != nil {
		return Planned{}, err
	}
	c.Mounts = append(c.Mounts, mounts...)
	runLogDir, err := fwLog.newRunDir(ag.Name, p.now())
	if err != nil {
		return Planned{}, err
	}
	if !runLogDir.IsZero() {
		c.Mounts = append(c.Mounts, bind(runLogDir, network.FirewallLogDir))
	}

	if models.model != "" {
		c.Command = append(c.Command, "--model", models.model)
	}
	c.Command = append(c.Command, req.AgentArgs...)
	return Planned{Spec: c, ContainerBin: containerBin, Network: netMode, AbsTarget: absTarget.String(), RunLogDir: runLogDir.String(), StateDir: stateDir, Models: models.names}, nil
}

// resolveTarget returns where the <folder> to isolate really is. The folder
// must already exist: isolate creates only directories it owns.
func resolveTarget(path string) (realpath.Path, error) {
	target, err := resolveHostDir(path)
	if err != nil {
		return realpath.Path{}, fmt.Errorf("<folder>: %w", err)
	}
	return target, nil
}

// resolveHostDir is resolveHostPath for a path that must be a directory.
func resolveHostDir(path string) (realpath.Path, error) {
	resolved, err := resolveHostPath(path)
	if err != nil {
		return realpath.Path{}, err
	}
	if err := requireDir(resolved); err != nil {
		return realpath.Path{}, err
	}
	return resolved, nil
}

// requireDir fails unless p is a directory.
func requireDir(p realpath.Path) error {
	info, err := os.Stat(p.String())
	if errors.Is(err, iofs.ErrNotExist) {
		return fmt.Errorf("%s %w", p, realpath.ErrMissing)
	}
	if err != nil {
		return fmt.Errorf("%w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%s %w", p, errNotDir)
	}
	return nil
}

// resolveHostPath returns where a user-chosen host path to mount really is,
// refusing one that can't be mounted or that overlaps isolate's own state.
// Every such mount goes through here, so none can skip the checks.
func resolveHostPath(path string) (realpath.Path, error) {
	resolved, err := realpath.Resolve(path)
	if err != nil {
		return realpath.Path{}, fmt.Errorf("%w", err)
	}
	if err := checkMountHostPath(resolved.String()); err != nil {
		return realpath.Path{}, err
	}
	if err := refuseStateOverlap(resolved); err != nil {
		return realpath.Path{}, err
	}
	return resolved, nil
}

// refuseStateOverlap fails when p contains isolate's data dir (every
// folder's store) or is inside it: either way a mount of p would expose
// stores. isolate owns the data dir, so it creates it first: the check then
// compares two existing paths, and a dangling link at the data dir fails to
// be created rather than being checked by where it doesn't lead.
func refuseStateOverlap(p realpath.Path) error {
	dir, err := dataDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("agent state: %w", err)
	}
	data, err := realpath.Resolve(dir)
	if err != nil {
		return fmt.Errorf("agent state: %w", err)
	}
	overlap, err := data.Within(p)
	if err == nil && !overlap {
		overlap, err = p.Within(data)
	}
	if err != nil {
		return fmt.Errorf("agent state: %w", err)
	}
	if overlap {
		return fmt.Errorf("%s %w (%s)", p, errHoldsState, dir)
	}
	return nil
}

// buildMounts resolves --config-file and --sessions into mounts for the
// given agent, validating that each flag's mount point is one the
// agent actually supports.
func buildMounts(ag *agent.Harness, configFile, sessions string) ([]container.Mount, error) {
	var mounts []container.Mount
	for _, m := range []struct {
		path  string
		mount func(*agent.Harness, string) (container.Mount, error)
	}{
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

func configMount(ag *agent.Harness, config string) (container.Mount, error) {
	dir, err := resolveHostDir(config)
	if err != nil {
		return container.Mount{}, fmt.Errorf("--config: %w", err)
	}
	return bind(dir, ag.ConfigDir), nil
}

func configFileMount(ag *agent.Harness, configFile string) (container.Mount, error) {
	if ag.ConfigFile == "" {
		return container.Mount{}, fmt.Errorf("--config-file %w %q", errUnsupportedFlag, ag.Name)
	}
	file, err := resolveHostPath(configFile)
	if err != nil {
		return container.Mount{}, fmt.Errorf("--config-file: %w", err)
	}
	return bind(file, ag.ConfigFile), nil
}

func sessionsMount(ag *agent.Harness, sessions string) (container.Mount, error) {
	if ag.SessionsDir == "" {
		return container.Mount{}, fmt.Errorf("--sessions %w %q", errUnsupportedFlag, ag.Name)
	}
	dir, err := resolveHostDir(sessions)
	if err != nil {
		return container.Mount{}, fmt.Errorf("--sessions: %w", err)
	}
	return bind(dir, ag.SessionsDir), nil
}

// bind mounts host at target. It takes a realpath.Path, so no user-given path is
// mounted that realpath.Resolve has not resolved.
func bind(host realpath.Path, target string) container.Mount {
	return container.Mount{Host: host.String(), Target: target}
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

// resolveSecretsFile returns where an existing --secrets-file really is,
// ready to pass to `container run --env-file`.
func resolveSecretsFile(path string) (realpath.Path, error) {
	resolved, err := realpath.Resolve(path)
	if err != nil {
		return realpath.Path{}, fmt.Errorf("--secrets-file: %w", err)
	}
	return resolved, nil
}

// firewallLog is where a run's firewall log dir goes, settled while Plan only
// checks and created once every check has passed. The zero value means the
// run keeps no log.
type firewallLog struct {
	// explicit is an existing --firewall-log directory.
	explicit realpath.Path
	// fallback is isolate's own log dir, used when the run has a firewall
	// and no --firewall-log; it may not exist yet.
	fallback string
}

// planFirewallLog checks where the run's firewall log will go without
// writing anything: flag, if given (for any network mode, as before the
// default existed), else isolate's data dir for a run with a firewall, else
// nowhere.
func planFirewallLog(flag string, mode network.Mode) (firewallLog, error) {
	switch {
	case flag != "":
		explicit, err := resolveFirewallLog(flag)
		return firewallLog{explicit: explicit}, err
	case mode.HasFirewall():
		fallback, err := defaultFirewallLog()
		return firewallLog{fallback: fallback}, err
	}
	return firewallLog{}, nil
}

// newRunDir creates this run's own log dir, and the default parent if that
// is the one in use. It returns the zero Path when the run keeps no log.
func (f firewallLog) newRunDir(ag string, now time.Time) (realpath.Path, error) {
	parent := f.explicit
	if f.fallback != "" {
		var err error
		if parent, err = createFirewallLog(f.fallback); err != nil {
			return realpath.Path{}, err
		}
	}
	if parent.IsZero() {
		return realpath.Path{}, nil
	}
	return newRunLogDir(parent, ag, now)
}

// resolveFirewallLog returns where an existing --firewall-log directory
// really is. Unlike resolveHostPath, it does not refuse isolate's own state:
// only a fresh per-run subdir of it is mounted, and the default log dir is
// inside the data dir on purpose.
func resolveFirewallLog(path string) (realpath.Path, error) {
	resolved, err := realpath.Resolve(path)
	if err != nil {
		return realpath.Path{}, fmt.Errorf("--firewall-log: %w", err)
	}
	if err := checkMountHostPath(resolved.String()); err != nil {
		return realpath.Path{}, fmt.Errorf("--firewall-log: %w", err)
	}
	if err := requireDir(resolved); err != nil {
		return realpath.Path{}, fmt.Errorf("--firewall-log: %w", err)
	}
	return resolved, nil
}

// defaultFirewallLog is where runs with a firewall keep their logs when
// --firewall-log is not given: beside the folders' stores in isolate's data
// dir, which no run may mount. Only each run's own subdir of it is mounted.
func defaultFirewallLog() (string, error) {
	data, err := dataDir()
	if err != nil {
		return "", fmt.Errorf("firewall log: %w", err)
	}
	dir := filepath.Join(data, "firewall")
	if err := checkMountHostPath(dir); err != nil {
		return "", fmt.Errorf("firewall log: %w", err)
	}
	return dir, nil
}

// createFirewallLog creates the default firewall log dir, private like the
// rest of isolate's data dir, and returns where it really is.
func createFirewallLog(dir string) (realpath.Path, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return realpath.Path{}, fmt.Errorf("firewall log: %w", err)
	}
	resolved, err := realpath.Resolve(dir)
	if err != nil {
		return realpath.Path{}, fmt.Errorf("firewall log: %w", err)
	}
	if err := checkMountHostPath(resolved.String()); err != nil {
		return realpath.Path{}, fmt.Errorf("firewall log: %w", err)
	}
	return resolved, nil
}

// newRunLogDir creates this run's own subdirectory of the firewall log
// directory, so concurrent runs never share a file and each container sees
// only its own log. Names sort by start time in UTC, like ulogd's
// timestamps; the suffix separates runs started in the same second.
func newRunLogDir(parent realpath.Path, ag string, now time.Time) (realpath.Path, error) {
	suffix := make([]byte, 2)
	if _, err := rand.Read(suffix); err != nil {
		return realpath.Path{}, fmt.Errorf("firewall log: %w", err)
	}
	name := now.UTC().Format("20060102T150405Z") + "-" + ag + "-" + hex.EncodeToString(suffix)
	dir := filepath.Join(parent.String(), name)
	if err := os.Mkdir(dir, 0o750); err != nil {
		return realpath.Path{}, fmt.Errorf("firewall log: %w", err)
	}
	resolved, err := realpath.Resolve(dir)
	if err != nil {
		return realpath.Path{}, fmt.Errorf("firewall log: %w", err)
	}
	return resolved, nil
}
