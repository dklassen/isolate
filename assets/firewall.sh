# shellcheck shell=sh
# The in-container egress firewall, sourced by entrypoint.sh and run as root
# before the agent starts. Which endpoints are allowed is decided in Go
# (internal/network Mode.Apply) and arrives in ISOLATE_EGRESS as
# space-separated proto:host=ip:port entries; this file is only the
# mechanism and knows nothing about modes.
#
# The caller sets, before calling install_egress_firewall:
#   hosts_file  where host names are pinned (/etc/hosts)
#   ipv6        true if the container has IPv6, else false
# internal/network's firewall tests run this file with fake iptables.

# $1 is iptables or ip6tables. The limit stops a retry loop flooding the log.
log_dropped() {
  $log_drops || return 0
  if ! "$1" -A OUTPUT -m limit --limit 10/s --limit-burst 20 -j NFLOG --nflog-group 1 --nflog-prefix "$1-drop"; then
    echo "entrypoint.sh: warning: cannot add the $1 NFLOG rule; dropped packets won't be logged" >&2
  fi
}

bad_entry() {
  echo "entrypoint.sh: error: egress entry '$1' is not tcp:host=ip:port; refusing to start without the egress firewall" >&2
  exit 1
}

# allow_endpoint proto:host=ip:port adds one ACCEPT rule and pins host to ip
# in $hosts_file (host-only networks have no DNS).
allow_endpoint() {
  case "$1" in
  tcp:?*=?*:?*) ;;
  *) bad_entry "$1" ;;
  esac
  proto="${1%%:*}"
  rest="${1#*:}"
  host="${rest%%=*}"
  addr="${rest#*=}"
  ip="${addr%:*}"
  port="${addr##*:}"
  case "$port" in
  '' | *[!0-9]*) bad_entry "$1" ;;
  esac
  case "$ip" in
  *:*) tables=ip6tables ;;
  *) tables=iptables ;;
  esac

  echo "$ip $host" >>"$hosts_file"
  "$tables" -A OUTPUT -p "$proto" -d "$ip" --dport "$port" -j ACCEPT
  echo "entrypoint.sh: egress allowed to $host ($ip) $proto/$port"
}

# lock_egress denies all outbound traffic except the space-separated
# entries in $1. Any failure aborts the run rather than starting
# unrestricted.
lock_egress() {
  # Dropped packets go to ulogd (assets/ulogd.conf) rather than the kernel
  # log, so they land in its firewall.json and nowhere else. Logging is
  # best-effort: without it the firewall still holds.
  log_drops=true
  if ! ulogd -d -c /etc/ulogd.conf; then
    echo "entrypoint.sh: warning: ulogd failed to start (see the logfile in /etc/ulogd.conf); dropped packets won't be logged" >&2
    log_drops=false
  fi

  iptables -F OUTPUT
  iptables -A OUTPUT -o lo -j ACCEPT
  if $ipv6; then
    ip6tables -F OUTPUT
    ip6tables -A OUTPUT -o lo -j ACCEPT
  fi

  set -f # split entries on spaces; never glob them
  for entry in $1; do
    allow_endpoint "$entry"
  done
  set +f

  log_dropped iptables
  iptables -P OUTPUT DROP
  if $ipv6; then
    log_dropped ip6tables
    ip6tables -P OUTPUT DROP
  fi
}

# install_egress_firewall locks egress to ISOLATE_EGRESS, which Mode.Apply
# sets for any mode with a Firewall; unset means the mode has none. Set
# but empty denies all egress but loopback: a firewall that allows nothing.
install_egress_firewall() {
  if [ "${ISOLATE_EGRESS+set}" = set ]; then
    lock_egress "$ISOLATE_EGRESS"
  fi
}
