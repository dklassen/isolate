// Package planner resolves a RunRequest into the container spec to run.
package planner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	iofs "io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/dklassen/isolate/internal/agent"
	"github.com/dklassen/isolate/internal/container"
	"github.com/dklassen/isolate/internal/network"
	"github.com/dklassen/isolate/internal/ollama"
	"github.com/dklassen/isolate/internal/realpath"
	"github.com/dklassen/isolate/internal/service"
)

var (
	errBadMountPath = errors.New("must not contain ':' or newlines (container's -v mount syntax would misparse it)")
	errNotDir       = errors.New("is not a directory")
	errHoldsState   = errors.New("overlaps isolate's own state, which would be mounted into the run; pick a path that neither contains it nor is inside it")
	// errNoStore: a profile that resolves models needs a store to write its
	// catalog into; without one the agent could fall back to any model.
	errNoStore = errors.New("resolves models but ships no files to build its store from, so its model catalog can't be written")
	// errNoContainerBin is what Plan returns when the container CLI is not
	// installed; must(err) prints this verbatim, matching the fatalf
	// wording the pre-planner pipeline used.
	errNoContainerBin = errors.New("cannot find 'container' in PATH")
	// errNotModelServer is a service under Ollama's name that model
	// resolution can't use.
	errNotModelServer = errors.New("cannot serve models")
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

	// FirewallLog is an existing host directory where each run gets its
	// own <time>-<agent>-<suffix> subdirectory for firewall drop logs.
	// "" means isolate's own data dir (<data>/isolate/firewall) for a run
	// with a firewall (a profile in the services mode), and no log
	// otherwise.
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
	// its run settings, including everything the run may reach, and the
	// files its store is built from; "" means "default".
	Profile string
}

// Agents is the registry runs name agents from: agent.Builtin's for runs, a
// fixture in tests.
type Agents interface {
	// Lookup returns the agent registered under name, or an error listing
	// the registered agents.
	Lookup(name string) (*agent.Harness, error)
	// All is every registered agent, in name order, so New can check every
	// profile before any run.
	All() []*agent.Harness
}

var _ Agents = agent.Harnesses{}

// ModelServer is what model resolution needs from the server a profile's
// models come from: the models installed on it and where agents reach its
// OpenAI-compatible API. Nothing about reachability: that is the
// service.Service it also is, found among the host services (modelServer).
type ModelServer interface {
	// Models lists the models installed on the server.
	Models(ctx context.Context) ([]ollama.Model, error)
	// OpenAIURL is the server's OpenAI-compatible API as reached from host,
	// the container's alias for the host.
	OpenAIURL(host string) string
}

var _ ModelServer = (*ollama.Client)(nil)

// Planner resolves a RunRequest into the container spec to run. It owns:
// agent lookup, all path validation and creation, firewall-log dir naming,
// and connecting a profile's services, its network mode and the container.
// It returns errors; the caller decides whether and how to exit. Build one
// with New.
type Planner struct {
	// lookPath finds the "container" CLI.
	lookPath func(string) (string, error)
	// now stamps the firewall-log run directory.
	now func() time.Time
	// agents finds the agent a run names.
	agents Agents
	// services are the host services runs may be granted.
	services service.Set
	// models is the Ollama service among services, as model resolution uses
	// it; nil when there is none, and then no profile resolves models (New
	// checks).
	models ModelServer
	// assets holds the files central config stores are built from: each
	// profile's files and the shared skills and instructions; nil means none.
	assets iofs.FS
}

// New returns a Planner with the production dependencies: exec.LookPath
// for the container CLI, time.Now for run-log dir stamps, and assets, laid
// out as agents/<agent>/profiles/<name>/{initial,managed} plus shared/.
// agents is the registry runs name agents from; services are the host
// services runs may reach. New fails if the services can't form a
// service.Set (nil, duplicate name or port), if the one named
// ollama.ServiceName can't serve models, or if any profile in agents names a
// service that isn't one of them (a profile that resolves models names
// Ollama): a typo in a profile stops isolate at startup, not on the first run
// of that profile. Tests inside this package override the deps via their own
// constructor.
func New(assets iofs.FS, agents Agents, services ...service.Service) (Planner, error) {
	set, err := service.NewSet(services...)
	if err != nil {
		return Planner{}, fmt.Errorf("host services: %w", err)
	}
	// No Ollama service is fine: then no profile may resolve models, which
	// checkProfiles enforces (such a profile names Ollama).
	models, err := modelServer(set)
	if err != nil && !errors.Is(err, service.ErrUnknownService) {
		return Planner{}, err
	}
	if err := checkProfiles(agents, set); err != nil {
		return Planner{}, err
	}
	return Planner{lookPath: exec.LookPath, now: time.Now, assets: assets, agents: agents, services: set, models: models}, nil
}

// modelServer is the Ollama service in set as model resolution uses it, so
// the server checked for models is the one the firewall lets the run reach.
// Without one it fails with service.ErrUnknownService; a service under
// Ollama's name that can't serve models fails with errNotModelServer.
func modelServer(set service.Set) (ModelServer, error) {
	svcs, err := set.Lookup(ollama.ServiceName)
	if err != nil {
		return nil, fmt.Errorf("model resolution: %w", err)
	}
	ms, ok := svcs[0].(ModelServer)
	if !ok {
		return nil, fmt.Errorf("host services: %w: %q is a %T", errNotModelServer, ollama.ServiceName, svcs[0])
	}
	return ms, nil
}

// checkProfiles fails on the first profile, in agent then profile name
// order, naming a service set doesn't have, so the same error is reported
// every time.
func checkProfiles(agents Agents, set service.Set) error {
	for _, ag := range agents.All() {
		for _, name := range slices.Sorted(maps.Keys(ag.Profiles)) {
			if _, err := set.Lookup(ag.Profiles[name].Services()...); err != nil {
				return fmt.Errorf("--profile %s/%s: %w", ag.Name, name, err)
			}
		}
	}
	return nil
}

// Planned is what Plan hands back: the container spec to run, plus the
// planning artifacts its caller still needs — the resolved container
// binary (so it is not LookPath'd twice), the run's network access and
// resolved <folder> for the banner, and this run's firewall log dir, if any.
type Planned struct {
	// Spec is the container spec to run.
	Spec container.Spec
	// ContainerBin is the resolved "container" CLI path.
	ContainerBin string
	// Access is what the run may reach, granted by the profile's mode to
	// the profile's services; the spec's Net is built from it.
	Access network.Access
	// AbsTarget is the resolved, symlink-resolved <folder>.
	AbsTarget string
	// RunLogDir is this run's firewall log directory, or "" when the run
	// has no firewall and --firewall-log was not given.
	RunLogDir string
	// StateDir is the folder's central config store mounted as the agent's
	// config dir, or "" when the profile ships no files to build one from.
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
	absTarget, err := resolveTarget(req.Folder)
	if err != nil {
		return Planned{}, err
	}
	// New checked every profile's services, so this lookup can't fail
	// today; its error is still returned, never ignored.
	svcs, err := p.services.Lookup(prof.Services()...)
	if err != nil {
		return Planned{}, fmt.Errorf("--profile %q: %w", prof.name, err)
	}
	access := prof.Network().Grant(svcs)

	// The only two lines that say where the run's container is and what it
	// reaches; the runtime turns them into flags.
	c := container.Spec{
		Image:   container.ImageRef,
		Host:    container.Host(),
		Net:     access.Net(),
		Mounts:  []container.Mount{bind(absTarget, "/workspace")},
		Memory:  req.Memory,
		TTY:     req.TTY,
		Command: []string{ag.Name},
	}

	// Everything that only checks runs before anything that writes (the
	// store, the firewall run dir), so a failed plan leaves no state behind:
	// at most isolate's own, empty data dir, which the overlap check creates.
	if c.EnvFiles, err = resolveSecretsFiles(req.SecretsFiles); err != nil {
		return Planned{}, err
	}
	fwLog, err := planFirewallLog(req.FirewallLog, access.Confined())
	if err != nil {
		return Planned{}, err
	}
	hasFiles, err := p.storeFiles(ag, prof)
	if err != nil {
		return Planned{}, err
	}
	models, err := p.resolveModels(ctx, ag, prof, req.Model, c.Host.Alias)
	if err != nil {
		return Planned{}, err
	}
	containerBin, err := p.lookPath("container")
	if err != nil {
		// The resolved error is an implementation detail; the user-facing
		// wording is errNoContainerBin.
		return Planned{}, errNoContainerBin
	}

	stateDir, mounts, err := p.configMounts(ag, prof, hasFiles, absTarget)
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
		c.Mounts = append(c.Mounts, bind(runLogDir, container.FirewallLogDir))
	}

	if models.model != "" {
		c.Command = append(c.Command, "--model", models.model)
	}
	c.Command = append(c.Command, req.AgentArgs...)
	return Planned{Spec: c, ContainerBin: containerBin, Access: access, AbsTarget: absTarget.String(), RunLogDir: runLogDir.String(), StateDir: stateDir, Models: models.names}, nil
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
// Only <folder> is mounted this way; a new flag that mounts a host path must
// go through here too. --firewall-log is exempt on purpose (resolveFirewallLog)
// and --secrets-file is read, never mounted.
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

// resolveSecretsFiles resolves every --secrets-file into the paths to pass
// to `container run --env-file`, in order; nil for none.
func resolveSecretsFiles(paths []string) ([]string, error) {
	var envFiles []string
	for _, sf := range paths {
		abs, err := resolveSecretsFile(sf)
		if err != nil {
			return nil, err
		}
		envFiles = append(envFiles, abs.String())
	}
	return envFiles, nil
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
func planFirewallLog(flag string, firewalled bool) (firewallLog, error) {
	switch {
	case flag != "":
		explicit, err := resolveFirewallLog(flag)
		return firewallLog{explicit: explicit}, err
	case firewalled:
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
