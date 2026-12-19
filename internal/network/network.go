// Package network is the network access an isolate run may have, and what
// each mode writes to the container spec.
package network

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/dklassen/isolate/internal/container"
	"github.com/dklassen/isolate/internal/ollama"
)

const (
	// HostOnlyNetwork is created once by `dev up`; keep in sync with
	// ISOLATE_HOST_ONLY_NETWORK in dev.yaml.
	HostOnlyNetwork = "isolate-host-only"
	// DefaultNetwork is the runtime's default network: internet and host.
	DefaultNetwork = container.DefaultNetwork
	// FirewallLogDir is where entrypoint.sh's ulogd writes the packets the
	// firewall drops; rendered into assets/ulogd.conf by `isolate generate`.
	FirewallLogDir = "/var/log/isolate"
	// EgressEnv carries a run's firewall allowlist to entrypoint.sh as
	// space-separated Endpoint.String values. Unset means no firewall.
	EgressEnv = "ISOLATE_EGRESS"
)

var errUnknownMode = errors.New("unknown network mode")

// Reach is which network the container joins: the outer limit on what it
// can reach, enforced by the runtime.
type Reach int

const (
	// HostOnly is the host-only network: the host, no internet. It is the
	// zero value so an unset Reach fails closed.
	HostOnly Reach = iota
	// Internet is the runtime's default network: internet and host.
	Internet
)

func (r Reach) network() string {
	if r == Internet {
		return DefaultNetwork
	}
	return HostOnlyNetwork
}

func (r Reach) describe() string {
	if r == Internet {
		return "internet and host"
	}
	return "host only, no internet"
}

// Proto is a transport protocol the firewall can allow.
type Proto string

// TCP is the only protocol entrypoint.sh accepts.
const TCP Proto = "tcp"

// HostPort is one port on the host the firewall lets the container reach.
type HostPort struct {
	Proto Proto
	Port  int
}

// Firewall is the in-container firewall: it denies all egress except to
// Allow, narrowing what Reach permits. entrypoint.sh installs it as root,
// then drops NET_ADMIN before starting the agent.
type Firewall struct {
	Allow []HostPort
}

// HostAddr is how the container reaches the host: the name it uses and the
// address that name is pinned to.
type HostAddr struct {
	Alias string
	IP    string
}

// Endpoint is one allowlist entry as entrypoint.sh receives it: a HostPort
// resolved against a HostAddr. Host-only networks have no DNS, so the IP is
// passed in and pinned to Host in /etc/hosts.
type Endpoint struct {
	Proto Proto
	Host  string
	IP    string
	Port  int
}

// String is the form entrypoint.sh parses: proto:host=ip:port.
func (e Endpoint) String() string {
	return string(e.Proto) + ":" + e.Host + "=" + e.IP + ":" + strconv.Itoa(e.Port)
}

// Mode is what the container may reach over the network. Only the modes
// this package declares exist, and their fields are the one definition of
// what each permits.
type Mode struct {
	name     string
	reach    Reach
	firewall *Firewall // nil: no in-container firewall
}

var (
	// Open is the runtime's default network: internet and host.
	Open = Mode{name: "open", reach: Internet}
	// Host is the host, no internet.
	Host = Mode{name: "host", reach: HostOnly}
	// Ollama is Host narrowed by the firewall to the port Ollama listens on.
	Ollama = Mode{name: "ollama", reach: HostOnly, firewall: &Firewall{
		Allow: []HostPort{{Proto: TCP, Port: ollama.Port}},
	}}

	modes = []Mode{Open, Host, Ollama}
)

// Modes returns every mode Parse accepts.
func Modes() []Mode { return append([]Mode(nil), modes...) }

// String returns the mode's name as the --network flag accepts it.
func (m Mode) String() string { return m.name }

// Describe says what m permits, for help text.
func (m Mode) Describe() string {
	if m.firewall == nil {
		return m.reach.describe()
	}
	ports := make([]string, len(m.firewall.Allow))
	for i, hp := range m.firewall.Allow {
		ports[i] = string(hp.Proto) + "/" + strconv.Itoa(hp.Port)
	}
	return m.reach.describe() + ", firewalled to host " + strings.Join(ports, ", ")
}

// Parse returns the mode named s. An unknown name is an error listing the
// known modes.
func Parse(s string) (Mode, error) {
	names := make([]string, len(modes))
	for i, m := range modes {
		if m.name == s {
			return m, nil
		}
		names[i] = m.name
	}
	return Mode{}, fmt.Errorf("%w %q (known: %s)", errUnknownMode, s, strings.Join(names, ", "))
}

// HasFirewall reports whether m installs the in-container firewall, and so
// has dropped packets to log.
func (m Mode) HasFirewall() bool { return m.firewall != nil }

// egress is m's allowlist resolved against host; nil without a firewall.
func (m Mode) egress(host HostAddr) []Endpoint {
	if m.firewall == nil {
		return nil
	}
	eps := make([]Endpoint, len(m.firewall.Allow))
	for i, hp := range m.firewall.Allow {
		eps[i] = Endpoint{Proto: hp.Proto, Host: host.Alias, IP: host.IP, Port: hp.Port}
	}
	return eps
}

// Apply puts spec in mode m, with any firewall allowing host's ports.
func (m Mode) Apply(spec *container.Spec, host HostAddr) {
	spec.Network = m.reach.network()
	if m.firewall == nil {
		return
	}
	// Sent even when empty: a Firewall that allows nothing denies everything.
	eps := m.egress(host)
	entries := make([]string, len(eps))
	for i, ep := range eps {
		entries[i] = ep.String()
	}
	spec.Caps = append(spec.Caps, "NET_ADMIN")
	spec.Env = append(spec.Env, EgressEnv+"="+strings.Join(entries, " "))
}
