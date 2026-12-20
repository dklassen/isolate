#!/bin/sh
set -eu

agent="${1:?usage: entrypoint.sh <agent> [args...]}"
shift

# Only the setup below runs as root. Everything after it runs as the agent
# user with no capabilities and no_new_privs, so it can't change the
# firewall or /etc/hosts, or regain root through a setuid binary.
as_agent="setpriv --reuid=agent --regid=agent --init-groups --inh-caps=-all --bounding-set=-all --no-new-privs --"

# The egress firewall (assets/firewall.sh). These are set here, not taken
# from the environment, so a --secrets-file can't redirect them.
# shellcheck source=assets/firewall.sh
. /opt/isolate/firewall.sh
hosts_file=/etc/hosts
ipv6=false
if [ -e /proc/net/if_inet6 ]; then
  ipv6=true
fi
install_egress_firewall

# container creates missing parents of mount points (e.g. ~/.claude under
# a projects-only mount) as root. find -xdev still lists the mount points, which
# can't be chowned, so only paths on the home's own filesystem are changed.
home_dev=$(stat -c %d /home/agent)
find /home/agent -xdev -user root | while read -r path; do
  if [ "$(stat -c %d "$path")" = "$home_dev" ]; then
    chown agent:agent "$path"
  fi
done
export HOME=/home/agent USER=agent LOGNAME=agent

# Note:: This is a part of a bootstrapping process for Go projects
# the agent would need to build to operate.
# This doesn't really fit here as its likely a conditional on the
# folder being mounted and what the intent is.
if [ -f /workspace/go.mod ]; then
  echo "entrypoint.sh: detected Go project in /workspace, downloading module dependencies..."
  # shellcheck disable=SC2086 # $as_agent is a command prefix to split
  if ! (cd /workspace && $as_agent go mod download); then
    echo "entrypoint.sh: warning: 'go mod download' failed; continuing without prefetched dependencies" >&2
  fi
fi

# Everything agent-specific (package reconciliation, credential checks, the
# final exec) lives in that agent's own start script, copied from
# assets/agents/<agent>/ at image build time. The directory names match the
# agent registry in internal/agent/agent.go.
start="/opt/isolate/agents/$agent/start.sh"
if [ ! -x "$start" ]; then
  echo "entrypoint.sh: unknown agent '$agent'" >&2
  exit 1
fi
# shellcheck disable=SC2086 # $as_agent is a command prefix to split
exec $as_agent "$start" "$@"
