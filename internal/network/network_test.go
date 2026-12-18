package network

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/dklassen/isolate/internal/container"
)

var testHost = HostAddr{Alias: "h", IP: "10.0.0.1"}

func TestParse(t *testing.T) {
	for _, mode := range Modes() {
		got, err := Parse(mode.String())
		if err != nil || got != mode {
			t.Errorf("Parse(%q) = %v, %v; want %v", mode, got, err, mode)
		}
	}

	// Names match exactly; anything else is refused with the known names.
	for _, name := range []string{"", "none", "Ollama", " ollama", "ollama "} {
		_, err := Parse(name)
		if !errors.Is(err, errUnknownMode) {
			t.Errorf("Parse(%q) error = %v, want errUnknownMode", name, err)
			continue
		}
		for _, mode := range Modes() {
			if !strings.Contains(err.Error(), mode.String()) {
				t.Errorf("Parse(%q) error %q doesn't list %q", name, err, mode)
			}
		}
	}
}

func TestModesIsACopy(t *testing.T) {
	Modes()[0] = Mode{name: "changed"}
	if Modes()[0] == (Mode{name: "changed"}) {
		t.Fatal("changing Modes()'s result changed the package's modes")
	}
}

// Apply writes what a mode permits to the spec: the network from its
// reach, and with a firewall NET_ADMIN plus the allowlist resolved against
// the host. The made-up modes check that this is derived from the fields,
// not tied to the declared modes.
func TestApply(t *testing.T) {
	egress := func(v string) string { return EgressEnv + "=" + v }
	tests := []struct {
		name         string
		mode         Mode
		spec         container.Spec // before Apply
		want         container.Spec
		wantFirewall bool
	}{{
		name: "zero Mode fails closed to host-only",
		mode: Mode{},
		want: container.Spec{Network: HostOnlyNetwork},
	}, {
		name: "open",
		mode: Open,
		want: container.Spec{Network: DefaultNetwork},
	}, {
		name: "open replaces a network already set",
		mode: Open,
		spec: container.Spec{Network: HostOnlyNetwork},
		want: container.Spec{Network: DefaultNetwork},
	}, {
		name: "host",
		mode: Host,
		want: container.Spec{Network: HostOnlyNetwork},
	}, {
		name: "ollama",
		mode: Ollama,
		want: container.Spec{
			Network: HostOnlyNetwork,
			Caps:    []string{"NET_ADMIN"},
			Env:     []string{egress("tcp:h=10.0.0.1:11434")},
		},
		wantFirewall: true,
	}, {
		name: "every allowed port, in order",
		mode: Mode{reach: HostOnly, firewall: &Firewall{Allow: []HostPort{{TCP, 2}, {TCP, 1}}}},
		want: container.Spec{
			Network: HostOnlyNetwork,
			Caps:    []string{"NET_ADMIN"},
			Env:     []string{egress("tcp:h=10.0.0.1:2 tcp:h=10.0.0.1:1")},
		},
		wantFirewall: true,
	}, {
		name: "a firewall narrows internet reach too",
		mode: Mode{reach: Internet, firewall: &Firewall{Allow: []HostPort{{TCP, 1}}}},
		want: container.Spec{
			Network: DefaultNetwork,
			Caps:    []string{"NET_ADMIN"},
			Env:     []string{egress("tcp:h=10.0.0.1:1")},
		},
		wantFirewall: true,
	}, {
		name: "a firewall that allows nothing still sends an empty allowlist",
		mode: Mode{reach: HostOnly, firewall: &Firewall{}},
		want: container.Spec{
			Network: HostOnlyNetwork,
			Caps:    []string{"NET_ADMIN"},
			Env:     []string{egress("")},
		},
		wantFirewall: true,
	}, {
		name: "adds to caps and env already set",
		mode: Ollama,
		spec: container.Spec{Caps: []string{"SYS_PTRACE"}, Env: []string{"A=1"}},
		want: container.Spec{
			Network: HostOnlyNetwork,
			Caps:    []string{"SYS_PTRACE", "NET_ADMIN"},
			Env:     []string{"A=1", egress("tcp:h=10.0.0.1:11434")},
		},
		wantFirewall: true,
	}, {
		name: "no firewall leaves caps and env alone",
		mode: Host,
		spec: container.Spec{Caps: []string{"SYS_PTRACE"}, Env: []string{"A=1"}},
		want: container.Spec{
			Network: HostOnlyNetwork,
			Caps:    []string{"SYS_PTRACE"},
			Env:     []string{"A=1"},
		},
	}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.spec
			tt.mode.Apply(&got, testHost)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("Apply() = %+v, want %+v", got, tt.want)
			}
			if got := tt.mode.HasFirewall(); got != tt.wantFirewall {
				t.Errorf("HasFirewall() = %v, want %v", got, tt.wantFirewall)
			}
		})
	}
}

// String is the form firewall.sh parses; firewall_test.go checks the
// script accepts it.
func TestEndpointString(t *testing.T) {
	tests := []struct {
		ep   Endpoint
		want string
	}{
		{Endpoint{Proto: TCP, Host: "h", IP: "10.0.0.1", Port: 80}, "tcp:h=10.0.0.1:80"},
		{Endpoint{Proto: TCP, Host: "h", IP: "fd00::1", Port: 80}, "tcp:h=fd00::1:80"},
		{Endpoint{Proto: TCP, Host: "h", IP: "10.0.0.1", Port: 65535}, "tcp:h=10.0.0.1:65535"},
	}
	for _, tt := range tests {
		if got := tt.ep.String(); got != tt.want {
			t.Errorf("%+v.String() = %q, want %q", tt.ep, got, tt.want)
		}
	}
}

func TestDescribe(t *testing.T) {
	tests := []struct {
		mode Mode
		want string
	}{
		{Open, "internet and host"},
		{Host, "host only, no internet"},
		{Ollama, "host only, no internet, firewalled to host tcp/11434"},
		{Mode{reach: Internet, firewall: &Firewall{Allow: []HostPort{{TCP, 1}, {TCP, 2}}}}, "internet and host, firewalled to host tcp/1, tcp/2"},
	}
	for _, tt := range tests {
		if got := tt.mode.Describe(); got != tt.want {
			t.Errorf("%q.Describe() = %q, want %q", tt.mode, got, tt.want)
		}
	}
}
