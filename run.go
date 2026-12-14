package main

import (
	"context"
	"errors"
	"fmt"
	iofs "io/fs"
	"os"
	"os/exec"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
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

// Flag names shared by newRunFlags, profile.apply, and buildRequest.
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
		network:      fs.String(flagNetwork, networkOllama.String(), "Network access: ollama (only the host's Ollama port), host (host only, no internet), or open (internet and host)"),
		config:       fs.String(flagConfig, "", "Path to an existing host config directory, live-mounted read-write as the agent's config directory (session history, installed extensions, and other runtime writes persist back to this directory)"),
		configFile:   fs.String(flagConfigFile, "", "Path to a single host config file, live-mounted read-write as the agent's top-level config file (only supported by agents that have one, e.g. claude's ~/.claude.json)"),
		sessions:     fs.String(flagSessions, "", "Path to a host directory to live-mount as the agent's session history directory, persisting sessions across runs (only supported by agents with a separate sessions directory, e.g. pi)"),
		firewallLog:  fs.String(flagFirewallLog, "", "Path to an existing host directory; each run creates its own <time>-<agent>-<suffix> subdirectory there, mounted at "+firewallLogDir+", where packets dropped by the firewall are logged as JSON lines (firewall.json); only --network ollama has a firewall, so in other modes it stays empty"),
		memory:       fs.String(flagMemory, "4g", "Memory limit passed to 'container run --memory' (e.g. 4g); set empty to run without a limit"),
		secretsFiles: fs.StringArray(flagSecretsFile, nil, "Path to a host file of key=value secrets (e.g. GH_TOKEN) passed through to the container via 'container run --env-file'. Deliberately not called --env-file: this is for gitignored credential files like assets/env/secrets.env, not a project's ordinary .env. Repeatable. Never baked into the image or written anywhere by isolate itself."),
	}
	return rf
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

func runCmd(rf *runFlags, folder string, agentArgs []string) {
	ctx := context.Background()

	if *rf.profile != "" {
		p, err := loadProfile(*rf.profile)
		must(err)
		must(p.apply(rf.fs))
	}
	netMode, err := parseNetworkMode(*rf.network)
	must(err)

	agent, err := lookupAgent(*rf.agent)
	must(err)

	absTarget, err := resolveTarget(folder)
	must(err)

	containerBin, err := exec.LookPath("container")
	if err != nil {
		fatalf("cannot find 'container' in PATH")
	}

	c := container{
		image:       imageRef,
		hostAlias:   hostAlias,
		hostAliasIP: hostAliasIP,
		mounts:      []mount{{absTarget, "/workspace"}},
		memory:      *rf.memory,
		tty:         stdinIsTTY(),
		command:     []string{agent.Name},
	}
	netMode.apply(&c)
	runLogDir, err := addRunMounts(&c, rf, agent)
	must(err)
	if *rf.model != "" {
		c.command = append(c.command, "--model", *rf.model)
	}
	c.command = append(c.command, agentArgs...)

	var runtime containerRuntime = newAppleRuntime(containerBin)
	must(runtime.Check(ctx, c))

	fmt.Println("--- Container Sandbox Active ---")
	fmt.Printf("Isolating to: %s\n", absTarget)
	fmt.Printf("Network: %s\n", netMode)
	if runLogDir != "" {
		fmt.Printf("Firewall log: %s\n", runLogDir)
	}

	runErr := runtime.Run(ctx, c)

	if exitErr, ok := errors.AsType[*exec.ExitError](runErr); ok {
		os.Exit(exitErr.ExitCode())
	}
	must(runErr)
}

// addRunMounts adds the config, sessions, firewall log, and secrets files rf
// asks for to c, returning this run's firewall log directory, if any.
func addRunMounts(c *container, rf *runFlags, agent *Agent) (runLogDir string, err error) {
	mounts, err := buildMounts(agent, *rf.config, *rf.configFile, *rf.sessions)
	if err != nil {
		return "", err
	}
	c.mounts = append(c.mounts, mounts...)
	if *rf.firewallLog != "" {
		abs, err := resolveFirewallLog(*rf.firewallLog)
		if err != nil {
			return "", err
		}
		if runLogDir, err = newRunLogDir(abs, agent.Name, time.Now()); err != nil {
			return "", err
		}
		c.mounts = append(c.mounts, mount{runLogDir, firewallLogDir})
	}
	for _, sf := range *rf.secretsFiles {
		abs, err := resolveSecretsFile(sf)
		if err != nil {
			return "", err
		}
		c.envFiles = append(c.envFiles, abs)
	}
	return runLogDir, nil
}

// stdinIsTTY reports whether isolate's standard input is a terminal. `container
// run -t` refuses to run without one, so runCmd only attaches a TTY when there
// really is one, keeping scripted/CI invocations working.
func stdinIsTTY() bool {
	fi, err := os.Stdin.Stat()
	return err == nil && (fi.Mode()&iofs.ModeCharDevice) != 0
}
