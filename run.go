package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	iofs "io/fs"
	"os"
	"os/exec"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/dklassen/isolate/internal/container"
	"github.com/dklassen/isolate/internal/network"
	"github.com/dklassen/isolate/internal/planner"
)

// runFlags bundles the `isolate run` CLI.
type runFlags struct {
	fs           *pflag.FlagSet
	profile      *string
	agent        *string
	model        *string
	network      *string
	config       *string
	configFile   *string
	sessions     *string
	firewallLog  *string
	secretsFiles *[]string
	memory       *string
}

var (
	errMissingFolder = errors.New("missing <folder>")
	errExtraArg      = errors.New("unexpected argument after <folder>")
)

// Flag names shared by newRunFlags and buildRequest.
const (
	flagProfile     = "profile"
	flagAgent       = "agent"
	flagModel       = "model"
	flagNetwork     = "network"
	flagConfig      = "config"
	flagConfigFile  = "config-file"
	flagSessions    = "sessions"
	flagFirewallLog = "firewall-log"
	flagSecretsFile = "secrets-file"
	flagMemory      = "memory"
)

func newRunFlags(fs *pflag.FlagSet) *runFlags {
	rf := &runFlags{
		fs:           fs,
		profile:      fs.String(flagProfile, "", "Path to a JSON profile that fills in the other flags (agent, model, network, config, ...); flags given on the command line override it"),
		agent:        fs.String(flagAgent, "pi", "Which agent to run inside the container (pi, claude)"),
		model:        fs.String(flagModel, "", "Model passed to the agent as --model (e.g. ollama/qwen3-coder:30b for pi); empty uses the agent's configured default"),
		network:      fs.String(flagNetwork, network.Ollama.String(), "Network access: ollama (only the host's Ollama port), host (host only, no internet), or open (internet and host)"),
		config:       fs.String(flagConfig, "", "Path to an existing host config directory, live-mounted read-write as the agent's config directory (session history, installed extensions, and other runtime writes persist back to this directory)"),
		configFile:   fs.String(flagConfigFile, "", "Path to a single host config file, live-mounted read-write as the agent's top-level config file (only supported by agents that have one, e.g. claude's ~/.claude.json)"),
		sessions:     fs.String(flagSessions, "", "Path to a host directory to live-mount as the agent's session history directory, persisting sessions across runs (only supported by agents with a separate sessions directory, e.g. pi)"),
		firewallLog:  fs.String(flagFirewallLog, "", "Path to an existing host directory; each run creates its own <time>-<agent>-<suffix> subdirectory there, mounted at "+network.FirewallLogDir+", where packets dropped by the firewall are logged as JSON lines (firewall.json); only --network ollama has a firewall, so in other modes it stays empty"),
		memory:       fs.String(flagMemory, "4g", "Memory limit passed to 'container run --memory' (e.g. 4g); set empty to run without a limit"),
		secretsFiles: fs.StringArray(flagSecretsFile, nil, "Path to a host file of key=value secrets (e.g. GH_TOKEN) passed through to the container via 'container run --env-file'. Deliberately not called --env-file: this is for gitignored credential files like assets/env/secrets.env, not a project's ordinary .env. Repeatable. Never baked into the image or written anywhere by isolate itself."),
	}
	return rf
}

// buildRequest converts the runFlags pointer bundle into a planner.RunRequest:
// it dereferences the pointers as-is (the profile has not been applied
// yet, so these are the command-line values), captures which flags were
// set explicitly via fs.Visit, and injects TTY from stdinIsTTY.
//
// --secrets-file is an array flag: Visit reports it as set once, and the
// whole CLI array replaces profile values later, so Set.SecretsFiles is
// the only distinction that matters.
func buildRequest(rf *runFlags, folder string, agentArgs []string) (planner.RunRequest, error) { //nolint:unparam // the error is always nil today; the RFC-1 interface reserves it for request validation a later RFC may add
	var set planner.RunRequestSet
	rf.fs.Visit(func(f *pflag.Flag) {
		switch f.Name {
		case flagProfile:
			set.ProfilePath = true
		case flagAgent:
			set.Agent = true
		case flagModel:
			set.Model = true
		case flagNetwork:
			set.Network = true
		case flagConfig:
			set.Config = true
		case flagConfigFile:
			set.ConfigFile = true
		case flagSessions:
			set.Sessions = true
		case flagFirewallLog:
			set.FirewallLog = true
		case flagSecretsFile:
			set.SecretsFiles = true
		case flagMemory:
			set.Memory = true
		}
	})
	return planner.RunRequest{
		ProfilePath:  *rf.profile,
		Folder:       folder,
		Agent:        *rf.agent,
		Model:        *rf.model,
		Network:      *rf.network,
		Config:       *rf.config,
		ConfigFile:   *rf.configFile,
		Sessions:     *rf.sessions,
		FirewallLog:  *rf.firewallLog,
		SecretsFiles: *rf.secretsFiles,
		Memory:       *rf.memory,
		TTY:          stdinIsTTY(),
		AgentArgs:    agentArgs,
		Set:          set,
	}, nil
}

func newRunCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "run <folder> [flags] [-- <agent args>...]",
		Short: "Run an agent in a container whose only writable host path is <folder>",
		Args: func(cmd *cobra.Command, args []string) error {
			folder, _ := splitAgentArgs(cmd, args)
			switch {
			case len(folder) < 1:
				return errMissingFolder
			case len(folder) > 1:
				return fmt.Errorf("%w: %q (use '--' to pass arguments through to the agent)", errExtraArg, folder[1])
			}
			return nil
		},
	}
	rf := newRunFlags(cmd.Flags())
	cmd.Run = func(cmd *cobra.Command, args []string) {
		folder, agentArgs := splitAgentArgs(cmd, args)
		runCmd(rf, folder[0], agentArgs)
	}
	return cmd
}

// splitAgentArgs splits a command's positional args at a bare "--"; what
// follows it is forwarded verbatim to the agent.
func splitAgentArgs(cmd *cobra.Command, args []string) (positional, agentArgs []string) {
	if dash := cmd.ArgsLenAtDash(); dash >= 0 {
		return args[:dash], args[dash:]
	}
	return args, nil
}

// runPipeline resolves req, checks the runtime, then runs the spec, writing
// the sandbox banner to out. It returns the container's exit code when the
// agent ran (err nil), or a fully formed error to exit 1 on; exitCode is
// only meaningful when err is nil. ctx bounds Check and Run; if it is
// canceled, the cancellation itself is the error, not the killed container's
// exit status.
func runPipeline(ctx context.Context, p planner.Planner, req planner.RunRequest, newRuntime func(string) container.Runtime, out io.Writer) (exitCode int, err error) {
	pl, err := p.Plan(req)
	if err != nil {
		return 1, err //nolint:wrapcheck // deliberate pass-through of a user-facing error
	}

	runtime := newRuntime(pl.ContainerBin)
	if err := runtime.Check(ctx, pl.Spec); err != nil {
		return 1, err //nolint:wrapcheck // deliberate pass-through of a user-facing error
	}

	fmt.Fprintln(out, "--- Container Sandbox Active ---")
	fmt.Fprintf(out, "Isolating to: %s\n", pl.AbsTarget)
	fmt.Fprintf(out, "Network: %s\n", pl.Network)
	if pl.StateDir != "" {
		fmt.Fprintf(out, "Agent state: %s\n", pl.StateDir)
	}
	if pl.RunLogDir != "" {
		fmt.Fprintf(out, "Firewall log: %s\n", pl.RunLogDir)
	}

	runErr := runtime.Run(ctx, pl.Spec)

	if ctxErr := ctx.Err(); ctxErr != nil {
		// Returned as-is so errors.Is(err, context.Canceled) works.
		return 1, ctxErr //nolint:wrapcheck // cancellation must stay matchable with errors.Is
	}
	if exitErr, ok := errors.AsType[*exec.ExitError](runErr); ok {
		return exitErr.ExitCode(), nil
	}
	if runErr != nil {
		// Run's errors are host-state messages for the user.
		return 1, runErr //nolint:wrapcheck // deliberate pass-through of a user-facing error
	}
	return 0, nil
}

func runCmd(rf *runFlags, folder string, agentArgs []string) {
	req, err := buildRequest(rf, folder, agentArgs)
	must(err)

	// context.Background: signals stay at their default disposition until
	// the signal-handling RFC decides shutdown policy (the daemon already
	// tears the container down when this process or the container CLI dies).
	exitCode, err := runPipeline(context.Background(), planner.New(bundledTemplates()), req, container.NewAppleRuntime, os.Stdout)
	must(err)
	if exitCode != 0 {
		os.Exit(exitCode)
	}
}

// stdinIsTTY reports whether isolate's standard input is a terminal. `container
// run -t` refuses to run without one, so runCmd only attaches a TTY when there
// really is one, keeping scripted/CI invocations working.
func stdinIsTTY() bool {
	fi, err := os.Stdin.Stat()
	return err == nil && (fi.Mode()&iofs.ModeCharDevice) != 0
}
