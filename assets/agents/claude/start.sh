#!/bin/sh
set -e

# Keeps .claude.json inside ~/.claude rather than beside it, so the folder's
# config store (mounted at ~/.claude) holds all of claude's state. Keep in sync
# with the claude harness's ConfigDir in internal/agent/agent.go.
export CLAUDE_CONFIG_DIR="$HOME/.claude"

# Auth is an OAuth session from an interactive `/login`, saved into the config
# dir. That dir is the folder's own store, so each folder logs in once, on its
# first run; later runs of the same folder reuse the login.
if [ ! -f "$CLAUDE_CONFIG_DIR/.credentials.json" ] && [ -z "$ANTHROPIC_API_KEY" ] && [ -z "$CLAUDE_CODE_OAUTH_TOKEN" ]; then
  echo "claude/start.sh: no claude credentials in this folder's config store yet -- run '/login' once claude starts" >&2
fi

export DISABLE_AUTOUPDATER=1

exec claude "$@"
