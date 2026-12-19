package planner_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dklassen/isolate/internal/agent"
	"github.com/dklassen/isolate/internal/container"
	"github.com/dklassen/isolate/internal/network"
	"github.com/dklassen/isolate/internal/planner"
)

// TestPlan exercises Plan at its boundary: the whole request in, the
// container spec (or the fully formed error) out. Filesystem side effects
// land in t.TempDir.
//
//nolint:gocognit,gocyclo,cyclop // one flat table: each row is one boundary case, not control flow; the complexity is the cases themselves
func TestPlan(t *testing.T) {
	pi, err := agent.Lookup("pi")
	if err != nil {
		t.Fatal(err)
	}
	claude, err := agent.Lookup("claude")
	if err != nil {
		t.Fatal(err)
	}

	dir := realTempDir(t)
	folder := filepath.Join(dir, "folder")
	if err := os.MkdirAll(folder, 0o750); err != nil {
		t.Fatal(err)
	}
	resolvedFolder, err := filepath.EvalSymlinks(folder)
	if err != nil {
		t.Fatal(err)
	}
	dataHome := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dataHome)
	// Run log dirs are resolved; t.TempDir may sit behind a symlink (macOS).
	resolvedData, err := filepath.EvalSymlinks(dataHome)
	if err != nil {
		t.Fatal(err)
	}
	claudeProjects := container.Mount{
		Host:   filepath.Join(dataHome, "isolate", "projects", storeKey(resolvedFolder), "claude", "default", "projects"),
		Target: claude.ProjectsDir,
	}
	configDir := filepath.Join(dir, "config")
	if err := os.Mkdir(configDir, 0o750); err != nil {
		t.Fatal(err)
	}
	claudeJSON := filepath.Join(dir, "claude.json")
	secrets := filepath.Join(dir, "secrets.env")
	fwParent := filepath.Join(dir, "firewall")
	sessionsDir := filepath.Join(dir, "sessions")
	colonDir := filepath.Join(dir, "config:bad")
	plainFile := filepath.Join(dir, "plain")
	for _, f := range []struct {
		path string
		body string
	}{{claudeJSON, "{}"}, {secrets, "GH_TOKEN=x"}, {plainFile, "x"}} {
		if err := os.WriteFile(f.path, []byte(f.body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(colonDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(sessionsDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(fwParent, 0o750); err != nil {
		t.Fatal(err)
	}

	okLookPath := func(string) (string, error) { return "/usr/bin/container", nil }
	missingBin := func(string) (string, error) { return "", exec.ErrNotFound }
	fixedNow := func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }
	// 11434 is Ollama's port (ollama.Port); pinning the literal here keeps
	// the egress contract honest.
	ollamaEgress := "ISOLATE_EGRESS=tcp:" + container.HostAlias + "=" + container.HostAliasIP + ":11434"

	tests := []struct {
		name     string
		req      planner.RunRequest
		lookPath func(string) (string, error)
		now      func() time.Time // non-nil: stamp run-log dirs with this clock
		want     *container.Spec  // non-nil: deep-compare the whole spec
		wantErr  error            // errors.Is target
		wantMsg  string           // non-empty: err must contain this exact substring
		check    func(t *testing.T, req planner.RunRequest, c container.Spec)
	}{{
		name: "minimal pi run",
		req: planner.RunRequest{
			Folder: folder, Agent: "pi", Network: network.Ollama.String(), Memory: "4g",
		},
		check: func(t *testing.T, _ planner.RunRequest, c container.Spec) {
			t.Helper()
			// The firewall log goes to a fresh, randomly named dir in the
			// data dir, so it is checked apart from the rest of the spec.
			fwMount := c.Mounts[len(c.Mounts)-1]
			if fwMount.Target != network.FirewallLogDir || filepath.Dir(fwMount.Host) != filepath.Join(resolvedData, "isolate", "firewall") {
				t.Fatalf("last mount = %+v, want a run dir in the default firewall log dir", fwMount)
			}
			c.Mounts = c.Mounts[:len(c.Mounts)-1]
			want := container.Spec{
				Image:       container.ImageRef,
				HostAlias:   container.HostAlias,
				HostAliasIP: container.HostAliasIP,
				Network:     network.HostOnlyNetwork,
				Caps:        []string{"NET_ADMIN"},
				Env:         []string{ollamaEgress},
				Mounts:      []container.Mount{{Host: resolvedFolder, Target: "/workspace"}},
				Memory:      "4g",
				Command:     []string{"pi", "--model", "ollama/qwen3-coder:30b"},
			}
			if !reflect.DeepEqual(c, want) {
				t.Fatalf("spec =\n%+v\nwant\n%+v", c, want)
			}
		},
	}, {
		name: "claude mounts its config file",
		req: planner.RunRequest{
			Folder: folder, Agent: "claude", Network: network.Open.String(), Memory: "4g", ConfigFile: claudeJSON,
		},
		want: &container.Spec{
			Image:       container.ImageRef,
			HostAlias:   container.HostAlias,
			HostAliasIP: container.HostAliasIP,
			Mounts: []container.Mount{
				{Host: resolvedFolder, Target: "/workspace"},
				{Host: claudeJSON, Target: claude.ConfigFile},
				claudeProjects,
			},
			Memory:  "4g",
			Command: []string{"claude"},
		},
	}, {
		name: "pi mounts its sessions dir",
		req: planner.RunRequest{
			Folder: folder, Agent: "pi", Network: network.Open.String(), Memory: "4g",
			Sessions: filepath.Join(dir, "sessions"),
		},
		want: &container.Spec{
			Image:       container.ImageRef,
			HostAlias:   container.HostAlias,
			HostAliasIP: container.HostAliasIP,
			Mounts: []container.Mount{
				{Host: resolvedFolder, Target: "/workspace"},
				{Host: filepath.Join(dir, "sessions"), Target: pi.SessionsDir},
			},
			Memory:  "4g",
			Command: []string{"pi", "--model", "ollama/qwen3-coder:30b"},
		},
	}, {
		name:    "missing sessions dir is rejected, not created",
		req:     planner.RunRequest{Folder: folder, Agent: "pi", Network: network.Open.String(), Sessions: filepath.Join(dir, "nosessions")},
		wantMsg: "does not exist",
	}, {
		name:    "pi rejects config-file",
		req:     planner.RunRequest{Folder: folder, Agent: "pi", Network: network.Open.String(), ConfigFile: claudeJSON},
		wantMsg: "is not supported by agent",
	}, {
		name:    "claude rejects sessions",
		req:     planner.RunRequest{Folder: folder, Agent: "claude", Network: network.Open.String(), Sessions: filepath.Join(dir, "sessions")},
		wantMsg: "is not supported by agent",
	}, {
		name:    "missing config-file is rejected",
		req:     planner.RunRequest{Folder: folder, Agent: "claude", Network: network.Open.String(), ConfigFile: filepath.Join(dir, "missing.json")},
		wantMsg: "missing.json does not exist; create it first",
	}, {
		name:    "empty folder is rejected, not taken as the working dir",
		req:     planner.RunRequest{Folder: "", Agent: "pi", Network: network.Open.String()},
		wantMsg: "<folder>: empty path",
	}, {
		name:    "empty secrets file is rejected, not taken as the working dir",
		req:     planner.RunRequest{Folder: folder, Agent: "pi", Network: network.Open.String(), SecretsFiles: []string{""}},
		wantMsg: "--secrets-file: empty path",
	}, {
		name:    "missing config dir",
		req:     planner.RunRequest{Folder: folder, Agent: "pi", Network: network.Open.String(), Config: filepath.Join(dir, "nope")},
		wantMsg: "nope does not exist; create it first",
	}, {
		name:    "config path is not a directory",
		req:     planner.RunRequest{Folder: folder, Agent: "pi", Network: network.Open.String(), Config: claudeJSON},
		wantMsg: "is not a directory",
	}, {
		name:    "colon in mount path",
		req:     planner.RunRequest{Folder: folder, Agent: "pi", Network: network.Open.String(), Config: colonDir},
		wantMsg: "must not contain",
	}, {
		name:    "firewall-log parent missing",
		req:     planner.RunRequest{Folder: folder, Agent: "pi", Network: network.Open.String(), FirewallLog: filepath.Join(dir, "nofirewall")},
		wantMsg: "does not exist",
	}, {
		name:    "firewall-log parent is a file",
		req:     planner.RunRequest{Folder: folder, Agent: "pi", Network: network.Open.String(), FirewallLog: plainFile},
		wantMsg: "is not a directory",
	}, {
		name: "firewall-log dir is mounted and unique per run",
		req: planner.RunRequest{
			Folder: folder, Agent: "pi", Network: network.Ollama.String(), Memory: "4g", FirewallLog: fwParent,
		},
		lookPath: okLookPath,
		now:      fixedNow,
		check: func(t *testing.T, req planner.RunRequest, c container.Spec) {
			t.Helper()
			last := c.Mounts[len(c.Mounts)-1]
			if last.Target != network.FirewallLogDir {
				t.Fatalf("last mount target = %q, want %q", last.Target, network.FirewallLogDir)
			}
			if _, err := os.Stat(last.Host); err != nil {
				t.Fatalf("run log dir was not created: %v", err)
			}
			// The same injected clock must not reuse the dir name: the
			// random suffix is what keeps concurrent runs apart.
			again, err := planner.NewForTest(okLookPath, fixedNow, nil, trustedServer(t)).Plan(t.Context(), req)
			if err != nil {
				t.Fatalf("second Plan: %v", err)
			}
			second := again.Spec.Mounts[len(again.Spec.Mounts)-1]
			if second.Host == last.Host {
				t.Fatalf("two runs with the same clock shared %q", last.Host)
			}
		},
	}, {
		name: "secrets files resolve to env files",
		req: planner.RunRequest{
			Folder: folder, Agent: "pi", Network: network.Open.String(), Memory: "4g",
			SecretsFiles: []string{secrets},
		},
		want: &container.Spec{
			Image:       container.ImageRef,
			HostAlias:   container.HostAlias,
			HostAliasIP: container.HostAliasIP,
			EnvFiles:    []string{secrets},
			Mounts:      []container.Mount{{Host: resolvedFolder, Target: "/workspace"}},
			Memory:      "4g",
			Command:     []string{"pi", "--model", "ollama/qwen3-coder:30b"},
		},
	}, {
		name: "model and agent args order the command",
		req: planner.RunRequest{
			Folder: folder, Agent: "pi", Network: network.Open.String(), Memory: "4g",
			Model: "ollama/qwen3-coder:30b", AgentArgs: []string{"--resume", "-x"},
		},
		check: func(t *testing.T, _ planner.RunRequest, c container.Spec) {
			t.Helper()
			want := []string{"pi", "--model", "ollama/qwen3-coder:30b", "--resume", "-x"}
			if !slices.Equal(c.Command, want) {
				t.Fatalf("command = %v, want %v", c.Command, want)
			}
		},
	}, {
		name:     "missing container binary",
		req:      planner.RunRequest{Folder: folder, Agent: "pi", Network: network.Open.String()},
		lookPath: missingBin,
		wantMsg:  "cannot find 'container' in PATH",
	}, {
		name: "profile sets model and network when the command line leaves them unset",
		req:  planner.RunRequest{Folder: folder, Agent: "pi", Network: network.Open.String(), Profile: "ablated"},
		check: func(t *testing.T, _ planner.RunRequest, c container.Spec) {
			t.Helper()
			if want := []string{"pi", "--model", "ollama/qwen3-coder:30b"}; !slices.Equal(c.Command, want) {
				t.Errorf("command = %v, want %v from pi's ablated profile", c.Command, want)
			}
			if c.Network != network.HostOnlyNetwork {
				t.Errorf("network = %q, want the ablated profile's ollama mode (%q)", c.Network, network.HostOnlyNetwork)
			}
		},
	}, {
		name: "cli --network overrides the profile",
		req: planner.RunRequest{
			Folder: folder, Agent: "pi", Network: network.Open.String(), Profile: "ablated",
			Set: planner.RunRequestSet{Network: true},
		},
		check: func(t *testing.T, _ planner.RunRequest, c container.Spec) {
			t.Helper()
			if want := []string{"pi", "--model", "ollama/qwen3-coder:30b"}; !slices.Equal(c.Command, want) {
				t.Errorf("command = %v, want %v from the profile", c.Command, want)
			}
			if c.Network != "" {
				t.Errorf("network = %q, want open (none) from the command line", c.Network)
			}
		},
	}, {
		name: "cli --model picks another model the profile allows",
		req: planner.RunRequest{
			Folder: folder, Agent: "pi", Network: network.Open.String(), Model: "ollama/muse-glimmer-1.5:latest",
		},
		check: func(t *testing.T, _ planner.RunRequest, c container.Spec) {
			t.Helper()
			if want := []string{"pi", "--model", "ollama/muse-glimmer-1.5:latest"}; !slices.Equal(c.Command, want) {
				t.Errorf("command = %v, want %v from the command line", c.Command, want)
			}
		},
	}, {
		name:    "unknown profile is rejected by name",
		req:     planner.RunRequest{Folder: folder, Agent: "pi", Network: network.Open.String(), Profile: "nope"},
		wantMsg: `--profile: "nope" is not a profile of agent "pi"`,
	}, {
		name:    "a profile belongs to one agent",
		req:     planner.RunRequest{Folder: folder, Agent: "claude", Network: network.Open.String(), Profile: "ablated"},
		wantMsg: `--profile: "ablated" is not a profile of agent "claude"`,
	}}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := tt.req
			req.TTY = false
			lookPath := tt.lookPath
			if lookPath == nil {
				// The real lookup would make the test depend on the host having container.
				lookPath = okLookPath
			}
			pl, err := planner.NewForTest(lookPath, tt.now, nil, trustedServer(t)).Plan(t.Context(), req)
			if tt.wantErr != nil || tt.wantMsg != "" {
				if err == nil || (tt.wantErr != nil && !errors.Is(err, tt.wantErr)) {
					t.Fatalf("err = %v, want it to match %v", err, tt.wantErr)
				}
				if tt.wantMsg != "" && !strings.Contains(err.Error(), tt.wantMsg) {
					t.Fatalf("err = %v, want it to contain %q", err, tt.wantMsg)
				}
				return
			}
			if err != nil {
				t.Fatalf("Plan: %v", err)
			}
			if tt.want != nil && !reflect.DeepEqual(pl.Spec, *tt.want) {
				t.Fatalf("spec =\n%+v\nwant\n%+v", pl.Spec, *tt.want)
			}
			if tt.check != nil {
				tt.check(t, req, pl.Spec)
			}
		})
	}
}
