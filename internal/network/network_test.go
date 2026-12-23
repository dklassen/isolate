package network_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/dklassen/isolate/internal/container"
	"github.com/dklassen/isolate/internal/network"
	"github.com/dklassen/isolate/internal/service"
)

// fake is a host service with a fixed name and port.
type fake struct {
	name service.Name
	port int
}

func (f fake) Name() service.Name { return f.name }
func (f fake) Port() int          { return f.port }

var (
	alpha = fake{"alpha", 1111}
	beta  = fake{"beta", 2222}
	gamma = fake{"gamma", 3333} // never granted
)

func TestGrantReachesGrantedServices(t *testing.T) {
	for _, tt := range []struct {
		mode             network.Mode
		confined         bool
		reachesUngranted bool
	}{
		{network.Services(), true, false},
		{network.Host(), false, true},
		{network.Open(), false, true},
	} {
		t.Run(tt.mode.String(), func(t *testing.T) {
			access := tt.mode.Grant([]service.Service{alpha, beta})
			if !access.Reaches(alpha) || !access.Reaches(beta) {
				t.Error("does not reach a granted service")
			}
			if got := access.Reaches(gamma); got != tt.reachesUngranted {
				t.Errorf("Reaches(ungranted) = %v, want %v", got, tt.reachesUngranted)
			}
			if got := access.Confined(); got != tt.confined {
				t.Errorf("Confined = %v, want %v", got, tt.confined)
			}
		})
	}
}

func TestAccessNet(t *testing.T) {
	two := []service.Service{alpha, beta}
	for name, tt := range map[string]struct {
		access  network.Access
		network container.Network
		egress  []container.Port
	}{
		"services, none granted: deny all": {network.Services().Grant(nil), container.HostOnlyNetwork(), []container.Port{}},
		"services, two granted, in order":  {network.Services().Grant(two), container.HostOnlyNetwork(), []container.Port{1111, 2222}},
		"host: no firewall":                {network.Host().Grant(two), container.HostOnlyNetwork(), nil},
		"open: no firewall":                {network.Open().Grant(two), container.DefaultNetwork(), nil},
	} {
		t.Run(name, func(t *testing.T) {
			net := tt.access.Net()
			if net.Network != tt.network {
				t.Errorf("Network = %+v, want %+v", net.Network, tt.network)
			}
			if (net.Egress == nil) != (tt.egress == nil) || !slices.Equal(net.Egress, tt.egress) {
				t.Errorf("Egress = %#v, want %#v", net.Egress, tt.egress)
			}
		})
	}
}

// The banner says what a run reaches: its services and their ports, and
// whether anything else on the host is reachable too.
func TestAccessDescribe(t *testing.T) {
	two := []service.Service{alpha, beta}
	for name, tt := range map[string]struct {
		access network.Access
		want   []string
		not    []string
	}{
		"services":      {network.Services().Grant(two), []string{"host only", "alpha (tcp/1111)", "beta (tcp/2222)"}, []string{"any host port"}},
		"services none": {network.Services().Grant(nil), []string{"host only", "denies all"}, []string{"any host port"}},
		"host":          {network.Host().Grant(two), []string{"any host port", "no internet", "alpha (tcp/1111)"}, nil},
		"open":          {network.Open().Grant(nil), []string{"any host port", "internet"}, []string{"no internet"}},
	} {
		got := tt.access.Describe()
		for _, w := range tt.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: Describe = %q, want it to contain %q", name, got, w)
			}
		}
		for _, n := range tt.not {
			if strings.Contains(got, n) {
				t.Errorf("%s: Describe = %q, want it not to contain %q", name, got, n)
			}
		}
	}
}

func TestModeNames(t *testing.T) {
	for mode, want := range map[network.Mode]string{network.Services(): "services", network.Host(): "host", network.Open(): "open"} {
		if mode.String() != want {
			t.Errorf("String = %q, want %q", mode.String(), want)
		}
	}
}

// The zero Mode fails closed, like the zero container.Network: host only,
// firewalled to what it grants, so a profile that never set a mode can't
// reach the whole host.
func TestZeroModeIsConfined(t *testing.T) {
	var zero network.Mode
	access := zero.Grant([]service.Service{alpha})
	if !access.Confined() || access.Reaches(gamma) {
		t.Errorf("zero Mode: Confined = %v, Reaches(ungranted) = %v; want confined", access.Confined(), access.Reaches(gamma))
	}
	want := container.Net{Network: container.HostOnlyNetwork(), Egress: []container.Port{1111}}
	if got := access.Net(); got.Network != want.Network || !slices.Equal(got.Egress, want.Egress) {
		t.Errorf("zero Mode Net = %+v, want %+v", got, want)
	}
	if none := zero.Grant(nil).Net(); none.Egress == nil || len(none.Egress) != 0 {
		t.Errorf("zero Mode with no grants: Egress = %#v, want empty (deny all)", none.Egress)
	}
}
