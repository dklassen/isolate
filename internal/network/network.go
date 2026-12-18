// Package network is the network access an isolate run may have, and what
// each mode writes to the container spec.
package network

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/dklassen/isolate/internal/container"
)

const (
	// HostOnlyNetwork is created once by `dev up`; keep in sync with
	// ISOLATE_HOST_ONLY_NETWORK in dev.yaml.
	HostOnlyNetwork = "isolate-host-only"
	// DefaultNetwork is the runtime's default network: internet and host.
	DefaultNetwork = container.DefaultNetwork
	ollamaPort     = 11434
	// FirewallLogDir is where entrypoint.sh's ulogd writes the packets the
	// Ollama firewall drops; rendered into assets/ulogd.conf by
	// `isolate generate`.
	FirewallLogDir = "/var/log/isolate"
)

var errUnknownMode = errors.New("unknown network mode")

// Mode is what the container may reach over the network.
type Mode int

const (
	// Open is container's default network: internet and host.
	Open Mode = iota
	// Host attaches to a host-only network: the host, no internet.
	Host
	// Ollama is Host narrowed by an in-container firewall to the one host
	// port Ollama listens on.
	Ollama
)

var modeNames = [...]string{
	Open:   "open",
	Host:   "host",
	Ollama: "ollama",
}

// String returns the mode's name as the --network flag accepts it.
func (m Mode) String() string { return modeNames[m] }

// Parse returns the mode named s. An unknown name is an error listing the
// known modes.
func Parse(s string) (Mode, error) {
	for m, name := range modeNames {
		if name == s {
			return Mode(m), nil
		}
	}
	return 0, fmt.Errorf("%w %q (known: %s)", errUnknownMode, s, strings.Join(modeNames[:], ", "))
}

// HasFirewall reports whether m installs the in-container firewall, and so
// has dropped packets to log.
func (m Mode) HasFirewall() bool { return m == Ollama }

// Apply puts spec in mode m.
func (m Mode) Apply(spec *container.Spec) {
	switch m {
	case Open:
		spec.Network = DefaultNetwork
	case Host:
		spec.Network = HostOnlyNetwork
	case Ollama:
		spec.Network = HostOnlyNetwork
		// entrypoint.sh needs NET_ADMIN to install the firewall, then drops
		// it before starting the agent so the agent can't remove the rules.
		spec.Caps = append(spec.Caps, "NET_ADMIN")
		spec.Env = append(spec.Env, "ISOLATE_EGRESS="+spec.HostAlias+"="+spec.HostAliasIP+":"+strconv.Itoa(ollamaPort))
	}
}
