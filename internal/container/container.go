// Package container describes the container isolate runs and runs it on a
// container system. It owns the image's contract: how the container reaches
// the host, which runtime network it joins, and how the image's firewall
// receives what it allows.
package container

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strconv"
	"strings"

	"github.com/dklassen/isolate/internal/version"
)

const (
	// dnsResolverPrefix is where `container system dns create` writes each
	// domain, with its --localhost address; `dns list` prints only the
	// domain.
	dnsResolverPrefix = "/etc/resolver/containerization."
	// ImageRef is the agent image isolate runs. Derived from
	// version.Version (internal/version) so bumping the release means
	// editing one place; dev.yaml's ISOLATE_IMAGE_REF still needs to be
	// kept in sync (its comment tracks this).
	ImageRef = "isolate-agents:" + version.Version
	// FirewallLogDir is where entrypoint.sh's ulogd writes the packets the
	// firewall drops; rendered into assets/ulogd.conf by `isolate generate`.
	FirewallLogDir = "/var/log/isolate"
	// hostOnlyNetworkName is the runtime network HostOnlyNetwork joins,
	// created once by `dev up`; keep in sync with ISOLATE_HOST_ONLY_NETWORK
	// in dev.yaml.
	hostOnlyNetworkName = "isolate-host-only"
	// egressEnv carries a run's firewall allowlist to entrypoint.sh as
	// space-separated proto:alias=ip:port entries. Unset means no firewall;
	// set but empty denies all. Only the runtime sets it, from Net.Egress.
	egressEnv = "ISOLATE_EGRESS"
	// netAdmin is the capability entrypoint.sh needs to install the
	// firewall; it drops it before starting the agent.
	netAdmin = "NET_ADMIN"
)

var (
	errNotFound         = errors.New("not found")
	errNotRegistered    = errors.New("not registered")
	errWrongHostAliasIP = errors.New("has the wrong address")
	// errBypass is a spec that would get around the firewall the runtime
	// renders from Net.
	errBypass = errors.New("would bypass the firewall")
)

// HostAddr is how the container reaches the host: the name it uses and the
// address that name is pinned to.
type HostAddr struct {
	// Alias is the name the container reaches the host by, registered to
	// resolve to IP.
	Alias string
	// IP is the --localhost address Alias is registered with. Host-only
	// networks have no working DNS, so the firewall can't resolve Alias and
	// is given this address instead.
	IP string
}

// Host is isolate's host address: the one copy of it. A function, not a
// var, so no package can reassign it.
func Host() HostAddr {
	return HostAddr{Alias: "host.container.internal", IP: "203.0.113.113"}
}

// Port is a TCP port on the host the firewall lets the container reach.
type Port int

// Network is a runtime network a run can join. Only this package's
// constructors exist: the unexported field means no other package can make
// a network, and the zero value is HostOnlyNetwork(), so an unset Network
// fails closed (no internet) rather than open.
type Network struct{ internet bool }

// HostOnlyNetwork is the host, no internet: `dev up`'s host-only network.
// The zero Network.
func HostOnlyNetwork() Network { return Network{} }

// DefaultNetwork is the runtime's default network: internet and host.
func DefaultNetwork() Network { return Network{internet: true} }

// Net is how a run is networked: the runtime network it joins and, if
// firewalled, the host ports it may reach.
type Net struct {
	// Network is the runtime network the container joins.
	Network Network
	// Egress are the host ports the in-container firewall allows, at the
	// spec's Host; nil installs no firewall, empty denies all.
	Egress []Port
}

// Spec describes one isolate run: what a Runtime checks, then runs.
type Spec struct {
	// Image is the image reference to run.
	Image string
	// Host is how the container reaches the host; the zero value registers
	// no alias.
	Host HostAddr
	// Net is the run's network and firewall.
	Net Net
	// Env are environment variables to pass through, as KEY=VALUE. The
	// firewall's own variable is refused here: only Net sets it.
	Env []string // KEY=VALUE
	// EnvFiles are host key=value files passed through via --env-file.
	EnvFiles []string
	// Mounts are the host paths bound into the container.
	Mounts []Mount
	// Memory is the memory limit; "" for no limit.
	Memory string // "" for no limit
	// TTY attaches a terminal to stdin.
	TTY bool
	// Command is the arguments to the image's entrypoint.
	Command []string // arguments to the image's entrypoint
}

// Mount binds the host path Host into the container at Target.
type Mount struct {
	// Host is the host path to bind into the container.
	Host string
	// Target is the container path Host is bound to.
	Target string
}

// Runtime runs containers on some container system.
type Runtime interface {
	// Check returns an actionable error if the spec can't run here.
	Check(ctx context.Context, spec Spec) error
	// Run runs the spec on isolate's stdio until it exits.
	Run(ctx context.Context, spec Spec) error
}

// appleRuntime is the Runtime for Apple's container CLI.
type appleRuntime struct {
	bin            string
	resolverPrefix string
}

var _ Runtime = appleRuntime{}

// NewAppleRuntime returns the Runtime that drives Apple's container CLI,
// invoking the binary at bin.
func NewAppleRuntime(bin string) Runtime {
	return appleRuntime{bin: bin, resolverPrefix: dnsResolverPrefix}
}

func (r appleRuntime) Check(ctx context.Context, spec Spec) error {
	if err := checkSpec(spec); err != nil {
		return err
	}
	if err := checkEnvFiles(spec.EnvFiles); err != nil {
		return err
	}
	if err := r.checkImage(ctx, spec.Image); err != nil {
		return err
	}
	if spec.Host.Alias != "" {
		if err := r.checkHostAlias(spec.Host.Alias, spec.Host.IP); err != nil {
			return err
		}
	}
	if name, ok := spec.Net.Network.name(); ok {
		return r.checkNetwork(ctx, name)
	}
	return nil
}

func (r appleRuntime) Run(ctx context.Context, spec Spec) error {
	args, err := runArgs(spec)
	if err != nil {
		return err
	}
	// Read again here, not only in Check: the files may have changed since.
	if err := checkEnvFiles(spec.EnvFiles); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, r.bin, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("container run: %w", err)
	}
	return nil
}

// name is the runtime network n joins by --network, and false for the
// runtime's default network, which takes no flag.
func (n Network) name() (string, bool) {
	if n.internet {
		return "", false
	}
	return hostOnlyNetworkName, true
}

// checkEnvFiles refuses an env file that names the firewall's variable.
// Whether `container run` would let an --env-file override the -e flag
// isolate passes is unverified (host-services RFC open question 1), so it is
// refused either way: only Net sets the firewall. Only keys are read; no
// value from the file appears in an error.
func checkEnvFiles(paths []string) error {
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("env file: %w", err)
		}
		for line := range strings.Lines(string(data)) {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			if envFileKey(line) == egressEnv {
				return fmt.Errorf("env file %s sets %s, which %w; only the network mode sets it", path, egressEnv, errBypass)
			}
		}
	}
	return nil
}

// envFileKey is the key a non-comment env file line sets, read leniently so
// no form a runtime might accept hides it: an "export" before it, separated
// by any whitespace, and quotes or whitespace around it are dropped.
func envFileKey(line string) string {
	key, _, _ := strings.Cut(line, "=")
	fields := strings.Fields(key)
	if len(fields) > 1 && fields[0] == "export" {
		fields = fields[1:]
	}
	return strings.Trim(strings.Join(fields, " "), `"'`)
}

// checkSpec refuses a spec that would get around the firewall Net renders:
// one setting the firewall's variable itself, or a firewall on a network
// that reaches the internet anyway, or one with no host to pin its entries
// to.
func checkSpec(spec Spec) error {
	for _, kv := range spec.Env {
		if key, _, _ := strings.Cut(kv, "="); key == egressEnv {
			return fmt.Errorf("spec sets %s in its environment, which %w; only the network mode sets it", egressEnv, errBypass)
		}
	}
	if spec.Net.Egress == nil {
		return nil
	}
	if spec.Net.Network != HostOnlyNetwork() {
		return fmt.Errorf("a firewall on a network with internet access %w", errBypass)
	}
	if spec.Host.Alias == "" || spec.Host.IP == "" {
		return fmt.Errorf("a firewall without a host address to allow %w", errBypass)
	}
	return nil
}

// egress is Net.Egress as entrypoint.sh receives it: each port as
// tcp:<alias>=<ip>:<port> on host, so no entry can name any other host.
func egress(host HostAddr, ports []Port) string {
	entries := make([]string, len(ports))
	for i, p := range ports {
		entries[i] = "tcp:" + host.Alias + "=" + host.IP + ":" + strconv.Itoa(int(p))
	}
	return strings.Join(entries, " ")
}

// runArgs returns the `container run` arguments for spec, or why spec
// can't run (checkSpec). The only place Net becomes flags.
func runArgs(spec Spec) ([]string, error) {
	if err := checkSpec(spec); err != nil {
		return nil, err
	}
	args := []string{"run", "--rm"}
	// -t demands a terminal attached to stdin; scripts and CI don't have one.
	if spec.TTY {
		args = append(args, "-it")
	} else {
		args = append(args, "-i")
	}
	for _, m := range spec.Mounts {
		args = append(args, "-v", m.Host+":"+m.Target)
	}
	if name, ok := spec.Net.Network.name(); ok {
		args = append(args, "--network", name)
	}
	if spec.Net.Egress != nil {
		// Sent even when empty: a firewall that allows nothing denies
		// everything.
		args = append(args,
			"--cap-add", netAdmin,
			"--env", egressEnv+"="+egress(spec.Host, spec.Net.Egress),
		)
	}
	for _, e := range spec.Env {
		args = append(args, "--env", e)
	}
	for _, f := range spec.EnvFiles {
		args = append(args, "--env-file", f)
	}
	if spec.Memory != "" {
		args = append(args, "--memory", spec.Memory)
	}
	args = append(args, spec.Image)
	return append(args, spec.Command...), nil
}

func (r appleRuntime) checkImage(ctx context.Context, ref string) error {
	out, err := exec.CommandContext(ctx, r.bin, "image", "list", "-q").Output()
	if err != nil {
		return fmt.Errorf("container image list: %w", err)
	}
	if imageListContains(string(out), ref) {
		return nil
	}
	return fmt.Errorf("image %q %w", ref, errNotFound)
}

func (r appleRuntime) checkHostAlias(alias, ip string) error {
	resolver, err := os.ReadFile(r.resolverPrefix + alias)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("DNS domain %q is %w with 'container'", alias, errNotRegistered)
	}
	if err != nil {
		return fmt.Errorf("reading DNS domain %q: %w", alias, err)
	}
	// The firewall allows only ip, so an alias registered with any other
	// address would leave the host unreachable.
	if got := resolverLocalhost(string(resolver)); got != ip {
		return fmt.Errorf("DNS domain %q %w: registered with --localhost %q, want %q", alias, errWrongHostAliasIP, got, ip)
	}
	return nil
}

func (r appleRuntime) checkNetwork(ctx context.Context, network string) error {
	out, err := exec.CommandContext(ctx, r.bin, "network", "list", "-q").Output()
	if err != nil {
		return fmt.Errorf("container network list: %w", err)
	}
	if networkListContains(string(out), network) {
		return nil
	}
	return fmt.Errorf("container network %q %w", network, errNotFound)
}

// resolverLocalhost returns the address from the "options localhost:<ip>"
// line `container system dns create --localhost` writes, or "" if absent.
func resolverLocalhost(resolver string) string {
	for line := range strings.SplitSeq(resolver, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != "options" {
			continue
		}
		for _, opt := range fields[1:] {
			if ip, ok := strings.CutPrefix(opt, "localhost:"); ok {
				return ip
			}
		}
	}
	return ""
}

// networkListContains reports whether `container network list -q` output
// (one name per line) includes network.
func networkListContains(list, network string) bool {
	for line := range strings.SplitSeq(list, "\n") {
		if strings.TrimSpace(line) == network {
			return true
		}
	}
	return false
}

// imageListContains reports whether image-list output (one ref per line)
// includes ref.
//
// It matches the full "name:tag" reference exactly, falling back to an exact
// bare-name match only for output that omits tags entirely, where there is
// nothing finer to match on. A looser prefix/name-only comparison would let a
// stale isolate-agents:0.0.1 (or any unrelated isolate-agents-* image)
// satisfy a run that needs a different tag, trading the actionable error in
// checkImage for an opaque `container run` failure.
func imageListContains(list, ref string) bool {
	name, _, _ := strings.Cut(ref, ":")
	for line := range strings.SplitSeq(list, "\n") {
		line = strings.TrimSpace(line)
		if line == ref || line == name {
			return true
		}
	}
	return false
}
