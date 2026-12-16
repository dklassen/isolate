// Package container describes the container isolate runs and runs it on a
// container system.
package container

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strings"

	"github.com/dklassen/isolate/internal/version"
)

const (
	// HostAlias is the name the container reaches the host by, registered
	// to resolve to HostAliasIP.
	HostAlias = "host.container.internal"
	// HostAliasIP is the --localhost address HostAlias is registered with.
	// Host-only networks have no working DNS, so the firewall can't resolve
	// HostAlias and is given this address instead.
	HostAliasIP = "203.0.113.113"
	// dnsResolverPrefix is where `container system dns create` writes each
	// domain, with its --localhost address; `dns list` prints only the
	// domain.
	dnsResolverPrefix = "/etc/resolver/containerization."
	// ImageRef is the agent image isolate runs. Derived from
	// version.Version (internal/version) so bumping the release means
	// editing one place; dev.yaml's ISOLATE_IMAGE_REF still needs to be
	// kept in sync (its comment tracks this).
	ImageRef = "isolate-agents:" + version.Version
	// DefaultNetwork is Spec.Network for the runtime's default network
	// (internet and host); a run on it passes no --network.
	DefaultNetwork = ""
)

var (
	errNotFound         = errors.New("not found")
	errNotRegistered    = errors.New("not registered")
	errWrongHostAliasIP = errors.New("has the wrong address")
)

// Spec describes one isolate run: what a Runtime checks, then runs.
type Spec struct {
	// Image is the image reference to run.
	Image string
	// Network is the network to attach to, or DefaultNetwork.
	Network string
	// HostAlias is the name the container reaches the host by, registered
	// to resolve to HostAliasIP.
	HostAlias string
	// HostAliasIP is the --localhost address HostAlias is registered with.
	HostAliasIP string
	// Caps are capabilities to add to the container.
	Caps []string
	// Env are environment variables to pass through, as KEY=VALUE.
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

// NewAppleRuntime returns the Runtime that drives Apple's container CLI,
// invoking the binary at bin.
func NewAppleRuntime(bin string) Runtime {
	return appleRuntime{bin: bin, resolverPrefix: dnsResolverPrefix}
}

func (r appleRuntime) Check(ctx context.Context, spec Spec) error {
	if err := r.checkImage(ctx, spec.Image); err != nil {
		return err
	}
	if spec.HostAlias != "" {
		if err := r.checkHostAlias(spec.HostAlias, spec.HostAliasIP); err != nil {
			return err
		}
	}
	if spec.Network != DefaultNetwork {
		return r.checkNetwork(ctx, spec.Network)
	}
	return nil
}

func (r appleRuntime) Run(ctx context.Context, spec Spec) error {
	cmd := exec.CommandContext(ctx, r.bin, r.runArgs(spec)...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("container run: %w", err)
	}
	return nil
}

// runArgs returns the `container run` arguments for spec.
func (r appleRuntime) runArgs(spec Spec) []string {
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
	if spec.Network != DefaultNetwork {
		args = append(args, "--network", spec.Network)
	}
	for _, cp := range spec.Caps {
		args = append(args, "--cap-add", cp)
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
	return append(args, spec.Command...)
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
