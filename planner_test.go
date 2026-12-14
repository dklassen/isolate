package main

import (
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/dklassen/isolate/internal/agent"
	"github.com/dklassen/isolate/internal/container"
	"github.com/dklassen/isolate/internal/network"
)

// buildRequestFromArgs runs args through the same wiring newRunCmd uses
// (flags on a command flag set, positional and agent args split at '--')
// and returns the request buildRequest produced, so the test exercises the
// shim exactly as runCmd will once it is rewired.
func buildRequestFromArgs(t *testing.T, args []string) (RunRequest, error) {
	t.Helper()
	cmd := &cobra.Command{Use: "run"}
	rf := newRunFlags(cmd.Flags())
	cmd.SetArgs(args)
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	var req RunRequest
	var reqErr error
	cmd.Run = func(cmd *cobra.Command, args []string) {
		folder, agentArgs := splitAgentArgs(cmd, args)
		req, reqErr = buildRequest(rf, folder[0], agentArgs)
	}
	if err := cmd.Execute(); err != nil {
		return RunRequest{}, fmt.Errorf("execute run Command: %w", err)
	}
	return req, reqErr
}

func TestBuildRequestScalarDefaultsAndSet(t *testing.T) {
	req, err := buildRequestFromArgs(t, []string{"."})
	if err != nil {
		t.Fatalf("buildRequest: %v", err)
	}
	if req.Folder != "." || req.Agent != "pi" || req.Memory != "4g" {
		t.Fatalf("req = %+v, want the flag defaults (agent pi, memory 4g)", req)
	}
	if req.Set.Agent || req.Set.Memory || req.Set.Network || req.Set.SecretsFiles {
		t.Fatalf("Set = %+v, want all false when nothing was given on the command line", req.Set)
	}

	req, err = buildRequestFromArgs(t, []string{"--memory=2g", "."})
	if err != nil {
		t.Fatalf("buildRequest: %v", err)
	}
	if req.Memory != "2g" || !req.Set.Memory {
		t.Fatalf("memory, Set.Memory = %q, %v, want 2g, true", req.Memory, req.Set.Memory)
	}
	if req.Set.Agent {
		t.Fatal("Set.Agent = true; --agent was not given")
	}
}

func TestBuildRequestSecretsFileArray(t *testing.T) {
	req, err := buildRequestFromArgs(t, []string{"--secrets-file", "a.env", "--secrets-file", "b.env", "."})
	if err != nil {
		t.Fatalf("buildRequest: %v", err)
	}
	if want := []string{"a.env", "b.env"}; !slices.Equal(req.SecretsFiles, want) {
		t.Fatalf("SecretsFiles = %v, want %v", req.SecretsFiles, want)
	}
	if !req.Set.SecretsFiles {
		t.Fatal("Set.SecretsFiles = false, want true (a repeatable flag counts as set once)")
	}
}

func TestBuildRequestAgentArgsSplit(t *testing.T) {
	req, err := buildRequestFromArgs(t, []string{".", "--", "--resume", "--model=big"})
	if err != nil {
		t.Fatalf("buildRequest: %v", err)
	}
	if req.Folder != "." {
		t.Fatalf("Folder = %q, want .", req.Folder)
	}
	if want := []string{"--resume", "--model=big"}; !slices.Equal(req.AgentArgs, want) {
		t.Fatalf("AgentArgs = %v, want %v", req.AgentArgs, want)
	}
}

// The request must round-trip every runFlags field, not just the ones
// later issues happen to read first.
func TestBuildRequestRoundTripsEveryField(t *testing.T) {
	args := []string{
		"--profile", "assets/profiles/strict.json",
		"--agent", "claude",
		"--model", "ollama/qwen3-coder:30b",
		"--network", network.Open.String(),
		"--config", "assets/claude/config",
		"--config-file", "claude.json",
		"--sessions", "sessions",
		"--firewall-log", "firewall",
		"--secrets-file", "a.env",
		"--memory", "2g",
		".",
		"--", "--dangerously-skip-permissions",
	}
	req, err := buildRequestFromArgs(t, args)
	if err != nil {
		t.Fatalf("buildRequest: %v", err)
	}
	want := RunRequest{
		ProfilePath:  "assets/profiles/strict.json",
		Folder:       ".",
		Agent:        "claude",
		Model:        "ollama/qwen3-coder:30b",
		Network:      network.Open.String(),
		Config:       "assets/claude/config",
		ConfigFile:   "claude.json",
		Sessions:     "sessions",
		FirewallLog:  "firewall",
		SecretsFiles: []string{"a.env"},
		Memory:       "2g",
		AgentArgs:    []string{"--dangerously-skip-permissions"},
		Set: RunRequestSet{
			ProfilePath: true, Agent: true, Model: true, Network: true,
			Config: true, ConfigFile: true, Sessions: true, FirewallLog: true,
			SecretsFiles: true, Memory: true,
		},
	}
	// TTY is injected from the test runner's own stdin, so it is the one
	// field the assertion cannot pin down; normalize it before comparing.
	req.TTY = want.TTY
	if !reflect.DeepEqual(req, want) {
		t.Fatalf("req =\n%+v\nwant\n%+v", req, want)
	}
}

// TestPlan exercises Plan at its boundary: the whole request in, the
// container spec (or the fully formed error) out. Filesystem side effects
// land in t.TempDir.
//
//nolint:gocognit // one flat table: each row is one boundary case, not control flow; the complexity is the cases themselves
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
		req      RunRequest
		lookPath func(string) (string, error)
		want     *container.Spec // non-nil: deep-compare the whole spec
		wantErr  error           // errors.Is target
		wantMsg  string          // non-empty: err must contain this exact substring
		check    func(t *testing.T, req RunRequest, c container.Spec)
	}{{
		name: "minimal pi run",
		req: RunRequest{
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
		req: RunRequest{
			Folder: folder, Agent: "claude", Network: network.Open.String(), Memory: "4g", ConfigFile: claudeJSON,
		},
		want: &container.Spec{
			Image:       container.ImageRef,
			HostAlias:   container.HostAlias,
			HostAliasIP: container.HostAliasIP,
			Mounts: []container.Mount{
				{Host: resolvedFolder, Target: "/workspace"},
				{Host: claudeJSON, Target: claude.ConfigFile},
			},
			Memory:  "4g",
			Command: []string{"claude"},
		},
	}, {
		name: "pi mounts and creates its sessions dir",
		req: RunRequest{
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
		check: func(t *testing.T, _ RunRequest, c container.Spec) {
			t.Helper()
			if _, err := os.Stat(filepath.Join(dir, "sessions")); err != nil {
				t.Fatalf("sessions dir was not created: %v", err)
			}
		},
	}, {
		name:    "pi rejects config-file",
		req:     RunRequest{Folder: folder, Agent: "pi", Network: network.Open.String(), ConfigFile: claudeJSON},
		wantErr: errUnsupportedFlag,
	}, {
		name:    "claude rejects sessions",
		req:     RunRequest{Folder: folder, Agent: "claude", Network: network.Open.String(), Sessions: filepath.Join(dir, "sessions")},
		wantErr: errUnsupportedFlag,
	}, {
		name:    "missing config-file is rejected",
		req:     RunRequest{Folder: folder, Agent: "claude", Network: network.Open.String(), ConfigFile: filepath.Join(dir, "missing.json")},
		wantErr: iofs.ErrNotExist,
	}, {
		name:    "missing config dir",
		req:     RunRequest{Folder: folder, Agent: "pi", Network: network.Open.String(), Config: filepath.Join(dir, "nope")},
		wantErr: iofs.ErrNotExist,
	}, {
		name:    "config path is not a directory",
		req:     RunRequest{Folder: folder, Agent: "pi", Network: network.Open.String(), Config: claudeJSON},
		wantErr: errNotDir,
	}, {
		name:    "colon in mount path",
		req:     RunRequest{Folder: folder, Agent: "pi", Network: network.Open.String(), Config: filepath.Join(dir, "config:bad")},
		wantErr: errBadMountPath,
	}, {
		name:    "firewall-log parent missing",
		req:     RunRequest{Folder: folder, Agent: "pi", Network: network.Open.String(), FirewallLog: filepath.Join(dir, "nofirewall")},
		wantErr: errDirMissing,
	}, {
		name:    "firewall-log parent is a file",
		req:     RunRequest{Folder: folder, Agent: "pi", Network: network.Open.String(), FirewallLog: plainFile},
		wantErr: errNotDir,
	}, {
		name: "firewall-log dir is mounted and unique per run",
		req: RunRequest{
			Folder: folder, Agent: "pi", Network: network.Ollama.String(), Memory: "4g", FirewallLog: fwParent,
		},
		lookPath: okLookPath,
		check: func(t *testing.T, req RunRequest, c container.Spec) {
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
			again, err := (Planner{LookPath: okLookPath, Now: fixedNow}).Plan(req)
			if err != nil {
				t.Fatalf("second Plan: %v", err)
			}
			second := again.spec.Mounts[len(again.spec.Mounts)-1]
			if second.Host == last.Host {
				t.Fatalf("two runs with the same clock shared %q", last.Host)
			}
		},
	}, {
		name: "secrets files resolve to env files",
		req: RunRequest{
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
		req: RunRequest{
			Folder: folder, Agent: "pi", Network: network.Open.String(), Memory: "4g",
			Model: "ollama/qwen3-coder:30b", AgentArgs: []string{"--resume", "-x"},
		},
		check: func(t *testing.T, _ RunRequest, c container.Spec) {
			t.Helper()
			want := []string{"pi", "--model", "ollama/qwen3-coder:30b", "--resume", "-x"}
			if !slices.Equal(c.Command, want) {
				t.Fatalf("command = %v, want %v", c.Command, want)
			}
		},
	}, {
		name:     "missing container binary",
		req:      RunRequest{Folder: folder, Agent: "pi", Network: network.Open.String()},
		lookPath: missingBin,
		wantErr:  errNoContainerBin,
	}, {
		name: "profile sets agent, model, config, and secrets-file when the command line leaves them unset",
		req: RunRequest{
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
			},
			EnvFiles: []string{filepath.Join(profDir, "a.env"), secrets},
			Memory:   "4g",
			Command:  []string{"claude", "--model", "ollama/qwen3-coder:30b"},
		},
	}, {
		name: "cli --agent overrides the profile",
		req: RunRequest{
			Folder: folder, Agent: "claude", Network: network.Open.String(), Memory: "4g",
			ProfilePath: profileFull, Set: RunRequestSet{Agent: true},
		},
		check: func(t *testing.T, _ RunRequest, c container.Spec) {
			t.Helper()
			if c.Command[0] != "claude" {
				t.Fatalf("command = %v, want the CLI --agent claude to win over the profile", c.Command)
			}
		},
	}, {
		name: "profile omitting memory leaves the 4g flag default",
		req: RunRequest{
			Folder: folder, Agent: "pi", Network: network.Open.String(), Memory: "4g", ProfilePath: profileFull,
		},
		check: func(t *testing.T, _ RunRequest, c container.Spec) {
			t.Helper()
			if c.Memory != "4g" {
				t.Fatalf("memory = %q, want the 4g flag default the profile must not clobber", c.Memory)
			}
		},
	}, {
		name: "cli --secrets-file replaces the profile's array wholesale",
		req: RunRequest{
			Folder: folder, Agent: "pi", Network: network.Open.String(), Memory: "4g",
			ProfilePath:  profileFull,
			SecretsFiles: []string{secrets},
			Set:          RunRequestSet{SecretsFiles: true},
		},
		check: func(t *testing.T, _ RunRequest, c container.Spec) {
			t.Helper()
			if want := []string{secrets}; !slices.Equal(c.EnvFiles, want) {
				t.Fatalf("envFiles = %v, want %v (no append, no merge)", c.EnvFiles, want)
			}
		},
	}, {
		name: "relative profile paths resolve against the profile file's directory",
		req: RunRequest{
			Folder: folder, Agent: "pi", Network: network.Open.String(), Memory: "4g", ProfilePath: profileFull,
		},
		check: func(t *testing.T, _ RunRequest, c container.Spec) {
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
		req:     RunRequest{Folder: folder, Agent: "pi", Network: network.Open.String(), ProfilePath: profileTypo},
		wantErr: nil,
		wantMsg: "netwrok", //nolint:misspell // the misspelled key is the test input
	}, {
		name:    "missing profile file error wording is preserved",
		req:     RunRequest{Folder: folder, Agent: "pi", Network: network.Open.String(), ProfilePath: missingProfile},
		wantErr: iofs.ErrNotExist,
		wantMsg: "--profile: open ",
	}}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := tt.req
			req.TTY = false
			p := Planner{LookPath: tt.lookPath}
			if p.LookPath == nil {
				p.LookPath = okLookPath
			}
			pl, err := p.Plan(req)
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
			if tt.want != nil && !reflect.DeepEqual(pl.spec, *tt.want) {
				t.Fatalf("spec =\n%+v\nwant\n%+v", pl.spec, *tt.want)
			}
			if tt.check != nil {
				tt.check(t, req, pl.spec)
			}
		})
	}
}
