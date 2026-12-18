package network

import (
	"reflect"
	"testing"

	"github.com/dklassen/isolate/internal/container"
)

var testHost = HostAddr{Alias: "h", IP: "10.0.0.1"}

func TestParseRoundTrips(t *testing.T) {
	for _, mode := range Modes() {
		got, err := Parse(mode.String())
		if err != nil {
			t.Fatalf("Parse(%q): %v", mode, err)
		}
		if got != mode {
			t.Fatalf("Parse(%q) = %v, want %v", mode, got, mode)
		}
	}
	if _, err := Parse("none"); err == nil {
		t.Fatal("Parse(none): expected error, got nil")
	}
}

func TestModesIsACopy(t *testing.T) {
	Modes()[0] = Mode{name: "changed"}
	if Modes()[0] == (Mode{name: "changed"}) {
		t.Fatal("changing Modes()'s result changed the package's modes")
	}
}

// An unset Reach must not grant the internet.
func TestReachZeroValueIsHostOnly(t *testing.T) {
	var r Reach
	if got := r.network(); got != HostOnlyNetwork {
		t.Fatalf("zero Reach joins %q, want %q", got, HostOnlyNetwork)
	}
}

// What a firewalled mode sends comes from its Firewall, resolved against
// the host it is given; no mode is singled out by name.
func TestApplyWithFirewallSendsItsAllowlist(t *testing.T) {
	m := Mode{name: "two-ports", reach: HostOnly, firewall: &Firewall{
		Allow: []HostPort{{Proto: TCP, Port: 1}, {Proto: TCP, Port: 2}},
	}}
	var spec container.Spec
	m.Apply(&spec, testHost)

	want := container.Spec{
		Network: HostOnlyNetwork,
		Caps:    []string{"NET_ADMIN"},
		Env:     []string{"ISOLATE_EGRESS=tcp:h=10.0.0.1:1 tcp:h=10.0.0.1:2"},
	}
	if !reflect.DeepEqual(spec, want) {
		t.Fatalf("Apply() = %+v, want %+v", spec, want)
	}
	if !m.HasFirewall() {
		t.Fatal("HasFirewall() = false for a mode with a Firewall")
	}
}

func TestApplyWithoutFirewallAddsNoCapsOrEnv(t *testing.T) {
	for _, m := range []Mode{{name: "host-only", reach: HostOnly}, {name: "internet", reach: Internet}} {
		var spec container.Spec
		m.Apply(&spec, testHost)
		if spec.Caps != nil || spec.Env != nil || m.HasFirewall() {
			t.Errorf("%s: Caps=%v Env=%v HasFirewall=%v, want none", m, spec.Caps, spec.Env, m.HasFirewall())
		}
	}
}

func TestApplyOpenClearsANetworkAlreadySet(t *testing.T) {
	spec := container.Spec{Network: HostOnlyNetwork}
	Open.Apply(&spec, testHost)
	if spec.Network != DefaultNetwork {
		t.Fatalf("Network = %q, want DefaultNetwork", spec.Network)
	}
}

func TestEndpointString(t *testing.T) {
	got := Endpoint{Proto: TCP, Host: "h", IP: "fd00::1", Port: 80}.String()
	if want := "tcp:h=fd00::1:80"; got != want {
		t.Fatalf("String() = %q, want %q", got, want)
	}
}

// The modes isolate ships, checked against what each promises.
func TestDeclaredModes(t *testing.T) {
	tests := []struct {
		mode    Mode
		network string
		egress  []Endpoint
	}{{
		mode:    Open,
		network: DefaultNetwork,
	}, {
		mode:    Host,
		network: HostOnlyNetwork,
	}, {
		mode:    Ollama,
		network: HostOnlyNetwork,
		egress:  []Endpoint{{Proto: TCP, Host: "h", IP: "10.0.0.1", Port: 11434}},
	}}
	for _, tt := range tests {
		t.Run(tt.mode.String(), func(t *testing.T) {
			if got := tt.mode.reach.network(); got != tt.network {
				t.Errorf("network = %q, want %q", got, tt.network)
			}
			if got := tt.mode.Egress(testHost); !reflect.DeepEqual(got, tt.egress) {
				t.Errorf("Egress() = %v, want %v", got, tt.egress)
			}
		})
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
