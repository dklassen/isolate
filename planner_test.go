package main

import (
	"fmt"
	"io"
	"reflect"
	"slices"
	"testing"

	"github.com/spf13/cobra"

	"github.com/dklassen/isolate/internal/network"
	"github.com/dklassen/isolate/internal/planner"
)

// buildRequestFromArgs runs args through the same wiring newRunCmd uses
// (flags on a command flag set, positional and agent args split at '--')
// and returns the request buildRequest produced, so the test exercises the
// shim exactly as runCmd does.
func buildRequestFromArgs(t *testing.T, args []string) (planner.RunRequest, error) {
	t.Helper()
	cmd := &cobra.Command{Use: "run"}
	rf := newRunFlags(cmd.Flags())
	cmd.SetArgs(args)
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	var req planner.RunRequest
	var reqErr error
	cmd.Run = func(cmd *cobra.Command, args []string) {
		folder, agentArgs := splitAgentArgs(cmd, args)
		req, reqErr = buildRequest(rf, folder[0], agentArgs)
	}
	if err := cmd.Execute(); err != nil {
		return planner.RunRequest{}, fmt.Errorf("execute run Command: %w", err)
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
	want := planner.RunRequest{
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
		Set: planner.RunRequestSet{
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
