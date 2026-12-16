package planner_test

import (
	"errors"
	"fmt"
	iofs "io/fs"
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

	dir := t.TempDir()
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
	plainFile := filepath.Join(dir, "plain")
	for _, f := range []struct {
		path string
		body string
	}{{claudeJSON, "{}"}, {secrets, "GH_TOKEN=x"}, {plainFile, "x"}} {
		if err := os.WriteFile(f.path, []byte(f.body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(fwParent, 0o750); err != nil {
		t.Fatal(err)
	}

	// Profile fixtures: a full profile with relative paths resolved
	// against its own directory, plus malformed ones for the boundary
	// error cases.
	profDir := t.TempDir()
	writeProfileFile := func(name, body string) string {
		t.Helper()
		path := filepath.Join(profDir, name)
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	profileFull := writeProfileFile("full.json", fmt.Sprintf(`{
		"agent": "claude",
		"model": "ollama/qwen3-coder:30b",
		"network": "ollama",
		"config": "config",
		"secrets-file": ["a.env", %q]
	}`, secrets))
	profileTypo := writeProfileFile("typo.json", `{"netwrok": "ollama"}`) //nolint:misspell // the misspelled key is the test input
	if err := os.Mkdir(filepath.Join(profDir, "config"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profDir, "a.env"), []byte("A=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	missingProfile := filepath.Join(profDir, "missing.json")

	okLookPath := func(string) (string, error) { return "/usr/bin/container", nil }
	missingBin := func(string) (string, error) { return "", exec.ErrNotFound }
	fixedNow := func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }
	// 11434 is Ollama's port, which internal/network keeps unexported;
	// pinning the literal here keeps the egress contract honest.
	ollamaEgress := "ISOLATE_EGRESS=" + container.HostAlias + "=" + container.HostAliasIP + ":11434"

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
		want: &container.Spec{
			Image:       container.ImageRef,
			HostAlias:   container.HostAlias,
			HostAliasIP: container.HostAliasIP,
			Network:     network.HostOnlyNetwork,
			Caps:        []string{"NET_ADMIN"},
			Env:         []string{ollamaEgress},
			Mounts:      []container.Mount{{Host: resolvedFolder, Target: "/workspace"}},
			Memory:      "4g",
			Command:     []string{"pi"},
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
		name: "pi mounts and creates its sessions dir",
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
			Command: []string{"pi"},
		},
		check: func(t *testing.T, _ planner.RunRequest, _ container.Spec) {
			t.Helper()
			if _, err := os.Stat(filepath.Join(dir, "sessions")); err != nil {
				t.Fatalf("sessions dir was not created: %v", err)
			}
		},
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
		wantErr: iofs.ErrNotExist,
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
		wantErr: iofs.ErrNotExist,
	}, {
		name:    "config path is not a directory",
		req:     planner.RunRequest{Folder: folder, Agent: "pi", Network: network.Open.String(), Config: claudeJSON},
		wantMsg: "is not a directory",
	}, {
		name:    "colon in mount path",
		req:     planner.RunRequest{Folder: folder, Agent: "pi", Network: network.Open.String(), Config: filepath.Join(dir, "config:bad")},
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
			again, err := planner.NewForTest(okLookPath, fixedNow, nil).Plan(req)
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
			Command:     []string{"pi"},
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
		name: "profile sets agent, model, config, and secrets-file when the command line leaves them unset",
		req: planner.RunRequest{
			Folder: folder, Agent: "pi", Network: network.Ollama.String(), Memory: "4g", ProfilePath: profileFull,
		},
		want: &container.Spec{
			Image:       container.ImageRef,
			HostAlias:   container.HostAlias,
			HostAliasIP: container.HostAliasIP,
			Network:     network.HostOnlyNetwork,
			Caps:        []string{"NET_ADMIN"},
			Env:         []string{ollamaEgress},
			Mounts: []container.Mount{
				{Host: resolvedFolder, Target: "/workspace"},
				{Host: filepath.Join(profDir, "config"), Target: claude.ConfigDir},
				claudeProjects,
			},
			EnvFiles: []string{filepath.Join(profDir, "a.env"), secrets},
			Memory:   "4g",
			Command:  []string{"claude", "--model", "ollama/qwen3-coder:30b"},
		},
	}, {
		name: "cli --agent overrides the profile",
		req: planner.RunRequest{
			Folder: folder, Agent: "claude", Network: network.Open.String(), Memory: "4g",
			ProfilePath: profileFull, Set: planner.RunRequestSet{Agent: true},
		},
		check: func(t *testing.T, _ planner.RunRequest, c container.Spec) {
			t.Helper()
			if c.Command[0] != "claude" {
				t.Fatalf("command = %v, want the CLI --agent claude to win over the profile", c.Command)
			}
		},
	}, {
		name: "profile omitting memory leaves the 4g flag default",
		req: planner.RunRequest{
			Folder: folder, Agent: "pi", Network: network.Open.String(), Memory: "4g", ProfilePath: profileFull,
		},
		check: func(t *testing.T, _ planner.RunRequest, c container.Spec) {
			t.Helper()
			if c.Memory != "4g" {
				t.Fatalf("memory = %q, want the 4g flag default the profile must not clobber", c.Memory)
			}
		},
	}, {
		name: "cli --secrets-file replaces the profile's array wholesale",
		req: planner.RunRequest{
			Folder: folder, Agent: "pi", Network: network.Open.String(), Memory: "4g",
			ProfilePath:  profileFull,
			SecretsFiles: []string{secrets},
			Set:          planner.RunRequestSet{SecretsFiles: true},
		},
		check: func(t *testing.T, _ planner.RunRequest, c container.Spec) {
			t.Helper()
			if want := []string{secrets}; !slices.Equal(c.EnvFiles, want) {
				t.Fatalf("envFiles = %v, want %v (no append, no merge)", c.EnvFiles, want)
			}
		},
	}, {
		name: "relative profile paths resolve against the profile file's directory",
		req: planner.RunRequest{
			Folder: folder, Agent: "pi", Network: network.Open.String(), Memory: "4g", ProfilePath: profileFull,
		},
		check: func(t *testing.T, _ planner.RunRequest, c container.Spec) {
			t.Helper()
			if want := filepath.Join(profDir, "a.env"); c.EnvFiles[0] != want {
				t.Fatalf("envFiles[0] = %q, want %q (relative to the profile)", c.EnvFiles[0], want)
			}
			var configHost string
			for _, m := range c.Mounts {
				if m.Target == claude.ConfigDir {
					configHost = m.Host
				}
			}
			if want := filepath.Join(profDir, "config"); configHost != want {
				t.Fatalf("config mount host = %q, want %q (relative to the profile)", configHost, want)
			}
		},
	}, {
		name:    "unknown profile key is rejected by name",
		req:     planner.RunRequest{Folder: folder, Agent: "pi", Network: network.Open.String(), ProfilePath: profileTypo},
		wantMsg: "netwrok", //nolint:misspell // the misspelled key is the test input
	}, {
		name:    "missing profile file error wording is preserved",
		req:     planner.RunRequest{Folder: folder, Agent: "pi", Network: network.Open.String(), ProfilePath: missingProfile},
		wantErr: iofs.ErrNotExist,
		wantMsg: "--profile: open ",
	}}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := tt.req
			req.TTY = false
			pl, err := planner.NewForTest(tt.lookPath, tt.now, nil).Plan(req)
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
