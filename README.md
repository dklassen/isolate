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
isolate run <folder> [--profile <file>] [--agent pi|claude] [--model <model>]
                     [--network ollama|host|open] [--config <dir>] [--config-file <file>]
                     [--sessions <dir>] [--firewall-log <dir>] [--secrets-file <file>]...
                     [--memory <size>] [-- <agent args>...]
```

| Flag             | Effect                                                                            |
| ---------------- | --------------------------------------------------------------------------------- |
| `--profile`      | JSON file that sets any of the flags below; flags on the command line override it |
| `--agent`        | `pi` (default) or `claude`                                                        |
| `--model`        | Passed to the agent as `--model`, e.g. `ollama/qwen3-coder:30b` for pi            |
| `--network`      | `ollama` (default), `host` or `open`; see [Network modes](#network-modes)         |
| `--config`       | Host dir mounted read-write as the agent's config dir (`~/.pi`, `~/.claude`); replaces the [agent state](#agent-state) store |
| `--config-file`  | Host file mounted as claude's `.claude.json` (claude only; must exist)            |
| `--sessions`     | Host dir mounted as pi's session history (pi only)                                |
| `--firewall-log` | Existing host dir; each run logs the `ollama` firewall's drops to its own subdir  |
| `--secrets-file` | `key=value` file passed via `container run --env-file`; repeatable                |
| `--memory`       | VM memory limit, default `4g`; `--memory=` for none                               |

The folder is created if missing; if it contains a `go.mod`, dependencies are downloaded first.
`dev run` keeps firewall logs under `${XDG_DATA_HOME:-~/.local/share}/isolate/firewall` and
passes no secrets. `run:claude` passes
`assets/env/secrets.env` if present (template:
[secrets.env.example](assets/env/secrets.env.example)).

For Claude Code, run `/login` in the first session for each folder; the login persists in that
folder's [store](#agent-state).

### Agent state

Without `--config`, the agent's config directory (`~/.pi`, `~/.claude`) is a store kept per
folder, outside it:

```
${XDG_DATA_HOME:-~/.local/share}/isolate/projects/<folder name>-<hash>/<agent>/<template>/
```

A template is the starting config a store is built from: a directory in
`assets/agents/<agent>/templates/<template>/`, built into isolate. Each agent uses its `default`
template unless a [profile](#profiles) names another. The first run creates the store; the run banner
prints its path. Nothing is written into the folder itself. A template has two halves:

- `initial/` is written once and then belongs to the agent: pi's `agent/settings.json`, claude's
  `settings.json`.
- `managed/` is rewritten on every run: pi's `agent/APPEND_SYSTEM.md` and `agent/models.json`, and
  the skills in `assets/shared/skills/`. A template holding a `shared-instructions` file also gets
  [assets/shared/AGENTS.md](assets/shared/AGENTS.md), isolate's one instructions file for every
  agent (container rules, coding practices, git workflow), as pi's `agent/AGENTS.md` and claude's
  `CLAUDE.md`; claude never reads an `AGENTS.md` from `~/.claude`. A file already at that path that
  isolate didn't write, such as pi's old per-folder memory, is moved to `<name>.old` first. Change
  these in the repo, then rebuild; edits in a store don't survive. A file or whole skill later
  dropped from a template is not removed from existing stores; delete it there by hand.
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

A profile saves one setup of agent, model, network and config. Keys are the flag names, and
relative paths are relative to the profile file. `template` (no flag) names the
[template](#agent-state) its store is built from. Each template gets its own store per folder,
so the profile shares no memory, sessions or settings with runs that use another template:

```json
{
  "agent": "pi",
  "model": "ollama/qwen3-coder:30b",
  "network": "ollama",
  "template": "ablated"
}
```

```bash
dev run:profile ablated -- <folder>   # assets/profiles/ablated.json
```

An unknown template name fails the run. A model named in `model` must also be listed in the
template's `managed/agent/models.json` (pi). A `config` in the
profile replaces the store, as `--config` does.

## Network modes

| Mode     | Reaches                                                                         |
| -------- | ------------------------------------------------------------------------------- |
| `ollama` | Default. Only `host.container.internal:11434`; no internet, no other host ports |
| `host`   | Any port on the host; no internet (`--internal` host-only network)              |
| `open`   | Internet and host (container's default network)                                 |

`ollama` and `host` use the host-only network that `dev up` creates. In `ollama`
mode, the entrypoint installs an iptables egress allowlist as root, then starts the agent as the
unprivileged `agent` user (see [Agent user](#agent-user)), so it can't lift it. If the firewall
can't be installed, the run stops. Nothing that needs the internet works in this mode: `go mod
download`, `gh`, web-search extensions. Pass `--network open` to allow it; `dev run:claude`
does, since Claude Code needs Anthropic's API.

The firewall sends dropped packets (rate-limited to 10/s) through NFLOG to `ulogd`, not the kernel
log, which writes them one JSON object per line to `/var/log/isolate/firewall.json`. Pass
`--firewall-log <dir>` to keep the log after the run: each run creates its own
`<dir>/<time>-<agent>-<suffix>/` (UTC start time, e.g. `20261103T141502Z-claude-7f3a`) and mounts
only that, so concurrent runs never share a file and can't see each other's logs. ulogd's own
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
  the `ablated` profile does this, with its own template (no isolate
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

Run `go mod tidy` in a clean checkout (e.g. a `git worktree`): agents used to write scratch Go
packages under the retired, gitignored `assets/agents/claude/config/home`, and tidy would add
their imports to `go.mod`.

CI ([.github/workflows/ci.yml](.github/workflows/ci.yml)) runs on every push: `go mod tidy -diff`, a
`go generate` drift check, lint, `go test -race`, and govulncheck.

To add an agent, register it in [internal/agent/agent.go](internal/agent/agent.go) and add `assets/agents/<agent>/`
(`package.json`, lockfile, `install.sh`, `start.sh`), wired into
[assets/Containerfile](assets/Containerfile) and [assets/.dockerignore](assets/.dockerignore).
