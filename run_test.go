package main

import (
	"bytes"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/dklassen/isolate/internal/network"
)

// testRunFlags builds the run flags on a standalone flag set.
func testRunFlags() *runFlags {
	return newRunFlags(pflag.NewFlagSet("run", pflag.ContinueOnError))
}

// executeRun executes `isolate run args`, stopping where it would start the
// container, and returns the folder args, agent args, and parsed flags.
func executeRun(args []string) (positional, agentArgs []string, fs *pflag.FlagSet, err error) {
	cmd := newRunCmd()
	cmd.SetArgs(args)
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.Run = func(cmd *cobra.Command, args []string) {
		positional, agentArgs = splitAgentArgs(cmd, args)
	}
	err = cmd.Execute()
	return positional, agentArgs, cmd.Flags(), err
}

func TestNetworkDefaultsToOllama(t *testing.T) {
	rf := testRunFlags()
	if err := rf.fs.Parse(nil); err != nil {
		t.Fatal(err)
	}
	if *rf.network != network.Ollama.String() {
		t.Fatalf("default network = %q, want %q", *rf.network, network.Ollama)
	}
}

func TestRunCmdParsesArgs(t *testing.T) {
	tests := []struct {
		name           string
		args           []string
		wantPositional []string
		wantAgentArgs  []string
	}{{
		name:           "flags after the folder",
		args:           []string{".", "--agent", "claude", "--memory=2g"},
		wantPositional: []string{"."},
	}, {
		name:           "flags before the folder",
		args:           []string{"--agent", "claude", "--memory", "2g", "."},
		wantPositional: []string{"."},
	}, {
		name:           "args after '--' go to the agent",
		args:           []string{".", "--agent", "claude", "--memory=2g", "--", "--resume", "--dangerously-skip-permissions"},
		wantPositional: []string{"."},
		wantAgentArgs:  []string{"--resume", "--dangerously-skip-permissions"},
	}, {
		name:           "bare '--' with nothing after",
		args:           []string{".", "--agent", "claude", "--memory=2g", "--"},
		wantPositional: []string{"."},
	}, {
		name:           "positional named like a flag",
		args:           []string{flagModel, "--agent", "claude", "--memory=2g"},
		wantPositional: []string{flagModel},
	}, {
		name:           "lone '-' is a positional",
		args:           []string{"-", "--agent", "claude", "--memory=2g"},
		wantPositional: []string{"-"},
	}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			positional, agentArgs, fs, err := executeRun(tt.args)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !slices.Equal(positional, tt.wantPositional) {
				t.Fatalf("positional = %v, want %v", positional, tt.wantPositional)
			}
			if !slices.Equal(agentArgs, tt.wantAgentArgs) {
				t.Fatalf("agentArgs = %v, want %v", agentArgs, tt.wantAgentArgs)
			}
			agent, _ := fs.GetString(flagAgent)
			memory, _ := fs.GetString(flagMemory)
			if agent != "claude" || memory != "2g" {
				t.Fatalf("agent, memory = %q, %q, want claude, 2g", agent, memory)
			}
		})
	}
}

func TestRunCmdRepeatedSecretsFile(t *testing.T) {
	_, _, fs, err := executeRun([]string{".", "--secrets-file", "a.env", "--agent", "claude", "--secrets-file", "b.env"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got, _ := fs.GetStringArray(flagSecretsFile)
	if want := []string{"a.env", "b.env"}; !slices.Equal(got, want) {
		t.Fatalf("secretsFiles = %v, want %v", got, want)
	}
}

func TestRunCmdHelpDoesNotRun(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {".", "--help"}} {
		positional, _, _, err := executeRun(args)
		if err != nil {
			t.Fatalf("%v: unexpected error: %v", args, err)
		}
		if positional != nil {
			t.Fatalf("%v: ran with positional %v, want help only", args, positional)
		}
	}
}

// An unrecognized or value-less flag, or a folder count other than one, must
// fail loudly: run anyway, it would mount the wrong folder or none.
func TestRunCmdRejectsInvalidArgs(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{"no folder", nil},
		{"only agent args", []string{"--", "--resume"}},
		{"two folders", []string{".", "other"}},
		{"unknown long flag", []string{".", "--pi-config", "assets/pi"}},
		{"unknown long flag (= form)", []string{".", "--pi-config=assets/pi"}},
		{"unknown flag before the folder", []string{"--resume", "."}},
		{"unknown short flag", []string{".", "-x"}},
		{"single-dash long flag", []string{".", "-agent", "claude"}},
		{"value flag with no value", []string{".", "--memory"}},
		// Removed: every run's config dir is the folder's store, so no host
		// config can stand in for it and skip the model catalog.
		{"removed --config", []string{".", "--config", "dir"}},
		{"removed --config-file", []string{".", "--config-file", "claude.json"}},
		{"removed --sessions", []string{".", "--sessions", "dir"}},
		{"bool flag given a value", []string{".", "--help=maybe"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, _, _, err := executeRun(tt.args); err == nil {
				t.Fatalf("run %v: expected error, got nil", tt.args)
			}
		})
	}
}

// `isolate run --help` names every network mode with what it permits, and
// the default, from the modes themselves, so a new mode documents itself.
func TestRunHelpDescribesEveryNetworkMode(t *testing.T) {
	cmd := newRunCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--help"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	help := out.String()
	for _, m := range network.Modes() {
		for _, want := range []string{m.String(), m.Describe()} {
			if !strings.Contains(help, want) {
				t.Errorf("run --help lacks %q", want)
			}
		}
	}
	if want := `(default "` + network.Ollama.String() + `")`; !strings.Contains(help, want) {
		t.Errorf("run --help lacks %s", want)
	}
}
