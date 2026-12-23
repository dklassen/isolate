# isolate

Runs an AI coding agent ([Claude Code](https://www.npmjs.com/package/@anthropic-ai/claude-code) or [`pi`](https://www.npmjs.com/package/@earendil-works/pi-coding-agent)) on a Mac inside a VM.

- **One folder**, mounted at `/workspace`: the only host path the agent can change.
- **Its own config per folder** (settings, memory, sessions, login), kept outside the folder and separate from your real config.
- **Restricted network** by default: only the host's Ollama server, no internet.
- **Pinned toolchain**: Node, Go, git, `gh` and the agents at locked versions.

## Requirements

- macOS on Apple silicon
- [Apple `container`](https://github.com/apple/container) (tested with 1.5.0)
- [`dev`](https://github.com/pseudomuto/dev), with `eval "$(dev shell-init)"` in your shell rc

## Setup

```bash
dev up      # install Go, start container, set up host networking (asks for sudo)
dev build   # build bin/isolate and the agent image
```

Rerun `dev up` after each reboot. `dev down` undoes the networking setup.

## Usage

```bash
dev run <folder>          # pi, using local Ollama models only
dev run:claude <folder>   # Claude Code, with internet
```

Or call the binary directly:

```bash
bin/isolate run <folder> [--agent pi|claude] [--profile <name>] [--model <model>]
                         [--secrets-file <file>]...
                         [--memory <size>] [-- <agent args>...]
```

| Flag             | Effect                                                          |
| ---------------- | --------------------------------------------------------------- |
| `--agent`        | `pi` (default) or `claude`                                      |
| `--profile`      | A [profile](#profiles) of that agent, default `default`         |
| `--model`        | The model to start with, e.g. `qwen3-coder:30b`                 |
| `--secrets-file` | `KEY=value` file passed in as environment variables; repeatable |
| `--memory`       | VM memory limit, default `4g`                                   |

The folder must already exist. For Claude Code, run `/login` in the first session for each folder; the login is kept for that folder. `dev run:claude` passes `~/.config/isolate/secrets.env` if it exists (see [secrets.env.example](assets/env/secrets.env.example)).

Each folder's agent config lives under `~/.local/share/isolate/projects/<folder-key>/<agent>/<profile>/`; the run banner prints its path. Move a store rather than copying it, since copies share one login. Runs in the `services` network mode log the connections the firewall blocks beside the store, in `.<profile>.firewall/<run>/firewall.json`; the banner prints that path too.

## Profiles

A profile is a preset for an agent: its models, what it may reach on the network (its [network mode](#network-modes) and host services), its instructions and its own separate config. No flag changes what a profile may reach; a different reach is a different profile (in `internal/agent/agent.go`). pi has `default` (a local model with internet access) and `local` (a local model, offline, without isolate's instructions):

```bash
dev run:profile local -- <folder>
```

## Network modes

Each profile sets its mode; the run banner shows what the run reaches.

| Mode       | Reaches                                                                                       |
| ---------- | --------------------------------------------------------------------------------------------- |
| `services` | Only the profile's host services (Ollama, port 11434, for a profile with models); no internet |
| `host`     | Any port on the host; no internet                                                             |
| `open`     | Internet and host                                                                             |

| Profile          | Mode       | Host services                         |
| ---------------- | ---------- | ------------------------------------- |
| `pi/default`     | `open`     | Ollama                                |
| `pi/local`       | `services` | Ollama                                |
| `claude/default` | `open`     | none declared (reaches any host port) |

In `services` mode anything that needs the internet fails (`go mod download`, `gh`, web search); run those with a profile in `open` mode, such as `claude/default`.

## Local models

pi uses the Ollama server on the host. Each profile lists the models it may use, and isolate checks them against that server before the run starts. If you set `OLLAMA_HOST`, it must point at this host's port 11434.

Models with their refusals removed ("abliterated") will follow any instruction, including ones hidden in files or web pages they read. With one:

- Assume it can change everything in the folder, read every secret you pass, and reach whatever the network mode allows, including Ollama's own API. Commit or back up the folder first, and run it through `dev run:profile local`, which passes no secrets.
- Model files load on the host, outside isolate: prefer GGUF or safetensors over pickle weights, and never enable `trust_remote_code` for a repo you haven't reviewed.

## Development

```bash
dev test   # run tests
dev lint   # golangci-lint
dev fmt    # format
```

Agent versions are pinned in `assets/agents/<agent>/package.json`; update them with `dev agents:outdated` and `dev agents:bump`, then `dev build`. To release, bump `version` in [main.go](main.go) and `ISOLATE_IMAGE_REF` in [dev.yaml](dev.yaml) together.
