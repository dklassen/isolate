package network

import (
	"reflect"
	"strconv"
	"testing"

	"github.com/dklassen/isolate/internal/container"
)

func TestParseRoundTrips(t *testing.T) {
	for m := range modeNames {
		mode := Mode(m)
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

func TestModeApply(t *testing.T) {
	base := container.Spec{HostAlias: container.HostAlias, HostAliasIP: container.HostAliasIP}
	egress := "ISOLATE_EGRESS=" + container.HostAlias + "=" + container.HostAliasIP + ":" + strconv.Itoa(ollamaPort)

	tests := []struct {
		mode Mode
		want container.Spec
	}{{
		mode: Open,
		want: base,
	}, {
		mode: Host,
		want: container.Spec{HostAlias: container.HostAlias, HostAliasIP: container.HostAliasIP, Network: HostOnlyNetwork},
	}, {
		mode: Ollama,
		want: container.Spec{
			HostAlias:   container.HostAlias,
			HostAliasIP: container.HostAliasIP,
			Network:     HostOnlyNetwork,
			Caps:        []string{"NET_ADMIN"},
			Env:         []string{egress},
		},
	}}

	for _, tt := range tests {
		t.Run(tt.mode.String(), func(t *testing.T) {
			got := base
			tt.mode.Apply(&got)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Apply() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestApplyOpenClearsANetworkAlreadySet(t *testing.T) {
	spec := container.Spec{Network: HostOnlyNetwork}
	Open.Apply(&spec)
	if spec.Network != DefaultNetwork {
		t.Fatalf("Network = %q, want DefaultNetwork", spec.Network)
	}
}

// Only ollama installs a firewall, so only it has drops to log.
func TestHasFirewall(t *testing.T) {
	for m := range modeNames {
		mode := Mode(m)
		if got, want := mode.HasFirewall(), mode == Ollama; got != want {
			t.Errorf("%s.HasFirewall() = %v, want %v", mode, got, want)
		}
	}
}
