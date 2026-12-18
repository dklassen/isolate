package network

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/dklassen/isolate/internal/container"
)

// firewallRun is what assets/firewall.sh did when run as entrypoint.sh runs
// it: the iptables/ip6tables commands it issued, in order, and the lines it
// pinned in the hosts file.
type firewallRun struct {
	calls []string
	hosts []string
	err   error // non-nil: the script exited non-zero, stopping the run
}

// runFirewall runs assets/firewall.sh's install_egress_firewall with
// ISOLATE_EGRESS set to egress (unset when nil), against fake iptables,
// ip6tables and ulogd that only record how they were called.
func runFirewall(t *testing.T, egress *string, ipv6 bool) firewallRun {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o750); err != nil {
		t.Fatal(err)
	}
	record := "#!/bin/sh\necho \"$(basename \"$0\") $*\" >>\"$CALLS\"\n"
	for name, script := range map[string]string{"iptables": record, "ip6tables": record, "ulogd": "#!/bin/sh\n"} {
		//nolint:gosec // a fake binary must be executable
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Read here, not only by sh, so go test's cache knows the test depends
	// on the script and reruns it when the script changes.
	script, err := os.ReadFile(filepath.Join("..", "..", "assets", "firewall.sh"))
	if err != nil {
		t.Fatal(err)
	}
	firewallSh := filepath.Join(dir, "firewall.sh")
	if err := os.WriteFile(firewallSh, script, 0o600); err != nil {
		t.Fatal(err)
	}
	calls, hosts := filepath.Join(dir, "calls"), filepath.Join(dir, "hosts")

	harness := `set -eu
. "$FIREWALL_SH"
hosts_file="$HOSTS"
ipv6="$IPV6"
install_egress_firewall`
	cmd := exec.CommandContext(t.Context(), "sh", "-c", harness)
	cmd.Env = []string{
		"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"FIREWALL_SH=" + firewallSh,
		"CALLS=" + calls,
		"HOSTS=" + hosts,
		"IPV6=" + map[bool]string{true: "true", false: "false"}[ipv6],
	}
	if egress != nil {
		cmd.Env = append(cmd.Env, EgressEnv+"="+*egress)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	run := firewallRun{err: cmd.Run()}
	if run.err != nil && !errors.As(run.err, new(*exec.ExitError)) {
		t.Fatalf("running firewall.sh: %v", run.err)
	}
	if run.err != nil {
		t.Logf("firewall.sh stderr: %s", stderr.String())
	}
	run.calls = readLines(t, calls)
	run.hosts = readLines(t, hosts)
	return run
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// lockdown is the full command sequence for a deny-all firewall that
// accepts loopback and then accepts, in order (as iptables/ip6tables
// commands).
func lockdown(ipv6 bool, accepts ...string) []string {
	calls := []string{"iptables -F OUTPUT", "iptables -A OUTPUT -o lo -j ACCEPT"}
	if ipv6 {
		calls = append(calls, "ip6tables -F OUTPUT", "ip6tables -A OUTPUT -o lo -j ACCEPT")
	}
	calls = append(calls, accepts...)
	calls = append(calls, nflog("iptables"), "iptables -P OUTPUT DROP")
	if ipv6 {
		calls = append(calls, nflog("ip6tables"), "ip6tables -P OUTPUT DROP")
	}
	return calls
}

func nflog(tables string) string {
	return tables + " -A OUTPUT -m limit --limit 10/s --limit-burst 20 -j NFLOG --nflog-group 1 --nflog-prefix " + tables + "-drop"
}

func accept(tables, ip, port string) string {
	return tables + " -A OUTPUT -p tcp -d " + ip + " --dport " + port + " -j ACCEPT"
}

// firewall.sh, given ISOLATE_EGRESS, denies all egress but loopback and the
// listed endpoints, or refuses to start.
func TestFirewallScript(t *testing.T) {
	tests := []struct {
		name      string
		egress    *string
		ipv6      bool
		wantCalls []string
		wantHosts []string
		wantErr   bool
	}{{
		name:   "unset: no firewall",
		egress: nil,
		ipv6:   true,
	}, {
		name:      "set but empty: deny all but loopback",
		egress:    new(""),
		ipv6:      true,
		wantCalls: lockdown(true),
	}, {
		name:      "one IPv4 endpoint",
		egress:    new("tcp:h=10.0.0.1:11434"),
		ipv6:      true,
		wantCalls: lockdown(true, accept("iptables", "10.0.0.1", "11434")),
		wantHosts: []string{"10.0.0.1 h"},
	}, {
		name:   "IPv4 and IPv6 endpoints, in order",
		egress: new("tcp:a=10.0.0.1:1 tcp:b=fd00::1:2"),
		ipv6:   true,
		wantCalls: lockdown(true,
			accept("iptables", "10.0.0.1", "1"),
			accept("ip6tables", "fd00::1", "2")),
		wantHosts: []string{"10.0.0.1 a", "fd00::1 b"},
	}, {
		name:      "no IPv6 in the container: IPv4 rules only",
		egress:    new("tcp:h=10.0.0.1:80"),
		ipv6:      false,
		wantCalls: lockdown(false, accept("iptables", "10.0.0.1", "80")),
		wantHosts: []string{"10.0.0.1 h"},
	}, {
		name:    "the old host=ip:port form",
		egress:  new("h=10.0.0.1:80"),
		wantErr: true,
	}, {
		name:    "a protocol other than tcp",
		egress:  new("udp:h=10.0.0.1:53"),
		wantErr: true,
	}, {
		name:    "a non-numeric port",
		egress:  new("tcp:h=10.0.0.1:http"),
		wantErr: true,
	}, {
		name:    "no host",
		egress:  new("tcp:=10.0.0.1:80"),
		wantErr: true,
	}, {
		name:    "no IP",
		egress:  new("tcp:h=:80"),
		wantErr: true,
	}, {
		name:    "a glob is not expanded",
		egress:  new("*"),
		wantErr: true,
	}, {
		name:      "the highest port",
		egress:    new("tcp:h=10.0.0.1:65535"),
		ipv6:      true,
		wantCalls: lockdown(true, accept("iptables", "10.0.0.1", "65535")),
		wantHosts: []string{"10.0.0.1 h"},
	}, {
		name:    "port 0",
		egress:  new("tcp:h=10.0.0.1:0"),
		wantErr: true,
	}, {
		name:    "a port past 65535",
		egress:  new("tcp:h=10.0.0.1:65536"),
		wantErr: true,
	}, {
		name:    "an IPv6 endpoint in a container without IPv6",
		egress:  new("tcp:h=fd00::1:80"),
		ipv6:    false,
		wantErr: true,
	}, {
		name:    "a valid entry before a bad one",
		egress:  new("tcp:h=10.0.0.1:80 udp:h=10.0.0.1:53"),
		ipv6:    true,
		wantErr: true,
	}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := runFirewall(t, tt.egress, tt.ipv6)
			if (got.err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", got.err, tt.wantErr)
			}
			if tt.wantErr {
				// Refused before any rule or pin, so a bad entry never
				// leaves a half-built firewall.
				if got.calls != nil || got.hosts != nil {
					t.Errorf("refused, but installed calls %q and hosts %q", got.calls, got.hosts)
				}
				return
			}
			if !reflect.DeepEqual(got.calls, tt.wantCalls) {
				t.Errorf("calls =\n%s\nwant\n%s", strings.Join(got.calls, "\n"), strings.Join(tt.wantCalls, "\n"))
			}
			if !reflect.DeepEqual(got.hosts, tt.wantHosts) {
				t.Errorf("hosts = %q, want %q", got.hosts, tt.wantHosts)
			}
		})
	}
}

// Both halves of the contract at once: what Apply sends for each mode is
// what firewall.sh installs.
func TestFirewallInstallsWhatApplySends(t *testing.T) {
	host := HostAddr{Alias: container.HostAlias, IP: container.HostAliasIP}
	// A firewall that allows nothing still denies everything.
	denyAll := Mode{name: "deny-all", reach: HostOnly, firewall: &Firewall{}}
	for _, mode := range append(Modes(), denyAll) {
		t.Run(mode.String(), func(t *testing.T) {
			var spec container.Spec
			mode.Apply(&spec, host)
			got := runFirewall(t, egressOf(spec), true)
			if got.err != nil {
				t.Fatalf("firewall.sh refused what Apply sent: %v", got.err)
			}

			var want []string
			if mode.HasFirewall() {
				var accepts []string
				for _, ep := range mode.Egress(host) {
					accepts = append(accepts, accept("iptables", ep.IP, strconv.Itoa(ep.Port)))
				}
				want = lockdown(true, accepts...)
			}
			if !reflect.DeepEqual(got.calls, want) {
				t.Errorf("calls =\n%s\nwant\n%s", strings.Join(got.calls, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

// egressOf is ISOLATE_EGRESS as spec passes it, or nil when unset.
func egressOf(spec container.Spec) *string {
	for _, kv := range spec.Env {
		if v, ok := strings.CutPrefix(kv, EgressEnv+"="); ok {
			return &v
		}
	}
	return nil
}
