# isolate

Runs an AI coding agent ([Claude Code](https://www.npmjs.com/package/@anthropic-ai/claude-code) or
[`pi`](https://www.npmjs.com/package/@earendil-works/pi-coding-agent)) on a Mac inside a VM.

- **One mounted folder** at `/workspace`, the only host path the agent can change.
- **Persistent config per folder** for the agent (settings, memory, session history), kept
  outside the folder, or mounted from a directory you choose instead of your real one.
- **Optional secrets file** (e.g. `GH_TOKEN`) passed in via environment variables
- **Pinned toolchain**: Node, Go, git, `jq`, ssh, `gh`, and both agents with their extensions at
  locked versions.
- Configurable **network access**: Ollama API only, host-only, or full internet. Logging of dropped packets for later analysis.

## Requirements

- macOS on Apple silicon
- [Apple `container`](https://github.com/apple/container) (tested with 1.5.0)
- [`dev`](https://github.com/pseudomuto/dev), with its shell setup (`eval "$(dev shell-init)"`) in
  your rc file: it puts the Go that `dev up` installs on `PATH`. Run `dev` commands from the repo
  root; dev doesn't look for `dev.yaml` in parent directories.
- Network access at image build time

`dev up` installs Go (version per [dev.yaml](dev.yaml), matching [go.mod](go.mod); golangci-lint
comes in as a `go tool`), starts `container`, registers `host.container.internal` so containers can
reach the host (prompts for sudo), and creates the host-only network that runs use by default.
Rerun it after each reboot, since the host alias doesn't survive one. `dev down` undoes the alias
and the network.

```bash
dev up
```

## Usage

```bash
dev compile                  # build bin/isolate
dev build                    # build bin/isolate and the isolate-agents image
dev run <folder>             # run pi, network isolated to host Ollama service
dev run:claude <folder>      # run Claude Code, with internet
```

```bash
isolate run <folder> [--profile <name>] [--agent pi|claude] [--model <model>]
                     [--network ollama|host|open] [--config <dir>] [--config-file <file>]
                     [--sessions <dir>] [--firewall-log <dir>] [--secrets-file <file>]...
                     [--memory <size>] [-- <agent args>...]
```

| Flag             | Effect                                                                            |
| ---------------- | --------------------------------------------------------------------------------- |
| `--profile`      | One of the agent's [profiles](#profiles), default `default`                       |
| `--agent`        | `pi` (default) or `claude`                                                        |
| `--model`        | Passed to the agent as `--model`, e.g. `ollama/qwen3-coder:30b` for pi            |
| `--network`      | `ollama` (default), `host` or `open`; see [Network modes](#network-modes)         |
| `--config`       | Host dir mounted read-write as the agent's config dir (`~/.pi`, `~/.claude`); replaces the [agent state](#agent-state) store |
| `--config-file`  | Host file mounted as claude's `.claude.json` (claude only; must exist)            |
| `--sessions`     | Existing host dir mounted as pi's session history (pi only)                       |
| `--firewall-log` | Existing host dir for the firewall's drop logs, one subdir per run; default: isolate's data dir |
| `--secrets-file` | `key=value` file passed via `container run --env-file`; repeatable                |
| `--memory`       | VM memory limit, default `4g`; `--memory=` for none                               |

The folder must already exist (isolate creates only the directories it owns); if it contains a
`go.mod`, dependencies are downloaded first.
`dev run` passes no secrets. `run:claude` passes `${XDG_CONFIG_HOME:-~/.config}/isolate/secrets.env` if
present (template: [secrets.env.example](assets/env/secrets.env.example)). A relative
`XDG_DATA_HOME` or `XDG_CONFIG_HOME` is ignored, as the XDG spec requires, by isolate and `dev`
alike: the defaults apply instead.

A run mounts its whole folder, so `isolate run` refuses a `<folder>`, `--config`, `--config-file`
or `--sessions` path that contains or is inside `${XDG_DATA_HOME:-~/.local/share}/isolate`, where
every folder's store lives. isolate creates that directory, if missing, to check against it, and
refuses to run if it can't, e.g. when it is a dangling symlink.

For Claude Code, run `/login` in the first session for each folder; the login persists in that
folder's [store](#agent-state).

### Agent state

Without `--config`, the agent's config directory (`~/.pi`, `~/.claude`) is a store kept per
folder, outside it:

```
${XDG_DATA_HOME:-~/.local/share}/isolate/projects/<folder name>-<hash>/<agent>/<profile>/
```

Each [profile](#profiles) has its own store per folder, built from the files in
`assets/agents/<agent>/profiles/<profile>/`, built into isolate. The first run creates the store; the
run banner prints its path. Nothing is written into the folder itself. The files are in two halves:

- `initial/` is written once and then belongs to the agent: pi's `agent/settings.json`, claude's
  `settings.json`.
- `managed/` is rewritten on every run: pi's `agent/APPEND_SYSTEM.md` and `agent/models.json`, and
  the skills in `assets/shared/skills/`. A profile `WithSharedInstructions()` also gets
  [assets/shared/AGENTS.md](assets/shared/AGENTS.md), isolate's one instructions file for every
  agent (container rules, coding practices, git workflow), as pi's `agent/AGENTS.md` and claude's
  `CLAUDE.md`; claude never reads an `AGENTS.md` from `~/.claude`. It overwrites whatever is at
  that path, including notes an agent wrote there: those belong in `memory/`. Change these in the
  repo, then rebuild; edits in a store don't survive. A file or whole skill later dropped from a
  profile is not removed from existing stores; delete it there by hand.
- `projects/<folder name>-<hash>/path` names the folder. A moved folder starts a new store; to keep
  its memory, rename the old `<folder name>-<hash>` directory to the new one's name.

Claude keeps everything in its store: login (`.credentials.json`), `.claude.json` (moved into
`~/.claude` by `CLAUDE_CONFIG_DIR`), memory and transcripts, so `/resume` and memory only show the
folder's own sessions. Each folder logs in once, on its first run, and keeps its own login;
logging in elsewhere doesn't sign it out. Move a store, never copy one: two copies share one
refresh token, and when one refreshes it the other is logged out. Deleting a store doesn't revoke
its login; do that from your claude.ai account settings.

With `--config`, claude's `~/.claude/projects` is still kept per folder: each run mounts
`projects/<folder name>-<hash>/claude/default/projects/` over it, so the shared config's own
`projects/` is hidden, not changed.

## Profiles

A profile is one way to run an agent. Its settings are set with `NewProfile` options in
[internal/agent/agent.go](internal/agent/agent.go) (`Profiles`); its files, the ones its
[store](#agent-state) is built from, are in `assets/agents/<agent>/profiles/<profile>/`. A run
uses the agent's `default` profile unless `--profile` names another. Each profile has its own store
per folder, so it shares no memory, sessions or settings with runs of another profile.

| Option                     | Effect                                                                   |
| -------------------------- | ------------------------------------------------------------------------ |
| `WithModel(m)`             | Passed as `--model` unless `--model` is given                            |
| `WithNetwork(mode)`        | The network mode unless `--network` is given                             |
| `WithSharedInstructions()` | Writes [assets/shared/AGENTS.md](assets/shared/AGENTS.md) into the store |

pi's `ablated` profile runs a local model offline but for Ollama, without isolate's instructions:

```bash
isolate run --profile ablated <folder>
dev run:profile ablated -- <folder>
```

A profile belongs to one agent; a name the agent lacks fails the run. A model a profile names must
also be listed in its `managed/agent/models.json` (pi). Paths (`--config`, `--secrets-file`, ...)
are flags only: a profile never names host paths.

## Network modes

| Mode     | Reaches                                                                         |
| -------- | ------------------------------------------------------------------------------- |
| `ollama` | Default. Only `host.container.internal:11434`; no internet, no other host ports |
| `host`   | Any port on the host; no internet (`--internal` host-only network)              |
| `open`   | Internet and host (container's default network)                                 |

`ollama` and `host` use the host-only network that `dev up` creates. A mode with a firewall
(`ollama`) declares its egress allowlist in `internal/network`; isolate passes it to the container
as `ISOLATE_EGRESS`, and the entrypoint installs it with iptables as root, denying everything else,
then starts the agent as the
unprivileged `agent` user (see [Agent user](#agent-user)), so it can't lift it. If the firewall
can't be installed, the run stops. Nothing that needs the internet works in this mode: `go mod
download`, `gh`, web-search extensions. Pass `--network open` to allow it; `dev run:claude`
does, since Claude Code needs Anthropic's API.

The firewall sends dropped packets (rate-limited to 10/s) through NFLOG to `ulogd`, not the kernel
log, which writes them one JSON object per line to `/var/log/isolate/firewall.json`. The log is
kept after the run in `<dir>`: `${XDG_DATA_HOME:-~/.local/share}/isolate/firewall`, beside the
[agent state](#agent-state) stores, or the existing dir given as `--firewall-log <dir>`. Each run
creates its own `<dir>/<time>-<agent>-<suffix>/` (UTC start time, e.g.
`20261103T141502Z-pi-7f3a`) and mounts only that, so concurrent runs never share a file and can't
see each other's logs. Runs without a firewall (`host`, `open`) keep no log unless
`--firewall-log` is given. ulogd's own
errors go to `ulogd.log` beside `firewall.json`. If logging can't start, the run continues with a
warning. To query every run at once, e.g. with DuckDB:

```sql
SELECT regexp_extract(filename, '([^/]+)/firewall\.json$', 1) AS run, *
FROM read_json_auto('<dir>/*/firewall.json', filename = true);
```

## Agent user

Agents run as `agent` (uid 1001, home `/home/agent`), not root: the entrypoint does its root-only
setup, then drops to that user with no capabilities and `no_new_privs`. The agent can still write
everything mounted into the container, but not `/etc` or the firewall, and it can't `apt-get
install`; add any tool it needs to [assets/Containerfile](assets/Containerfile).

## Local and ablated models

The agent can use a model server on the host, such as Ollama at
`http://host.container.internal:11434`. Hugging Face models that have been ablated
("abliterated") or fine-tuned to remove refusals need extra care:

- **No refusals:** the model will follow destructive or exfiltrating instructions, including ones
  injected through files, web pages or tool output it reads. isolate is the only safeguard left.
- **What the agent can still reach:** the mounted folder (read-write; commit or back it up first),
  every value in `--secrets-file`, its config directory, the network, and any host service
  listening on `host.container.internal`. Leave out secrets and config the session doesn't need;
  the `ablated` profile does this, with its own store (no isolate
  instructions) and `--network ollama`. Ollama's own API
  is still reachable, so the model can delete or create models there, and `/api/pull` makes the
  host fetch from any registry URL the model names, which can leak data through that URL.
- **Model files run on the host, outside isolate:** prefer GGUF or safetensors over pickle weights
  (`.bin`, `.pt`, `.pth`), which can execute code when loaded, and never enable `trust_remote_code`
  for a repo you haven't reviewed.
- **Provenance:** check the uploader and base model; an ablated model can carry other undisclosed
  changes.

## Versions

- Agent packages are pinned in `assets/agents/<agent>/package.json` and its lockfile; in-container
  self-updates are disabled. Manage them with `dev agents:outdated`,
  `dev agents:bump <agent> [--pkg <pkg>] [--version <version>]`, and `dev agents:bump:all <agent>`,
  then `dev build`.
- The binary only runs the image tagged with its own version. To release, bump `version` in
  [main.go](main.go) and `ISOLATE_IMAGE_REF` in [dev.yaml](dev.yaml) together.

## Development

```bash
dev test   # go test
dev lint   # golangci-lint
dev fmt    # gofumpt + goimports
```

CI ([.github/workflows/ci.yml](.github/workflows/ci.yml)) runs on every push: `go mod tidy -diff`, a
`go generate` drift check, lint, `go test -race`, and govulncheck.

To add an agent, register it in [internal/agent/agent.go](internal/agent/agent.go) and add `assets/agents/<agent>/`
(`package.json`, lockfile, `install.sh`, `start.sh`), wired into
[assets/Containerfile](assets/Containerfile) and [assets/.dockerignore](assets/.dockerignore).
