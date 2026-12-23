# shellcheck shell=sh
# The in-container egress firewall, sourced by entrypoint.sh and run as root
# before the agent starts. Which ports are allowed is decided in Go (the
# profile's network mode and services, rendered by internal/container's
# runtime from Spec.Net) and arrives in ISOLATE_EGRESS as
# space-separated proto:host=ip:port entries; this file is only the
# mechanism and knows nothing about modes.
#
# The caller sets, before calling install_egress_firewall:
#   hosts_file  where host names are pinned (/etc/hosts)
#   ipv6        true if the container has IPv6, else false
# internal/container's firewall tests run this file with fake iptables.

# $1 is iptables or ip6tables. The limit stops a retry loop flooding the log.
log_dropped() {
  $log_drops || return 0
  if ! "$1" -A OUTPUT -m limit --limit 10/s --limit-burst 20 -j NFLOG --nflog-group 1 --nflog-prefix "$1-drop"; then
    echo "entrypoint.sh: warning: cannot add the $1 NFLOG rule; dropped packets won't be logged" >&2
  fi
}

# bad_entry stops the run: $1 is the entry, $2 why it was refused.
bad_entry() {
  echo "entrypoint.sh: error: egress entry '$1' $2; refusing to start without the egress firewall" >&2
  exit 1
}

# parse_entry splits proto:host=ip:port into proto, host, ip, port and
# tables (iptables or ip6tables), or stops the run. It changes nothing.
parse_entry() {
  case "$1" in
  tcp:?*=?*:?*) ;;
  *) bad_entry "$1" "is not tcp:host=ip:port" ;;
  esac
  proto="${1%%:*}"
  rest="${1#*:}"
  host="${rest%%=*}"
  addr="${rest#*=}"
  ip="${addr%:*}"
  port="${addr##*:}"
  case "$port" in
  '' | *[!0-9]*) bad_entry "$1" "has a port that is not a number" ;;
  esac
  # At most 5 digits first, so the range check can't overflow.
  if [ "${#port}" -gt 5 ] || [ "$port" -lt 1 ] || [ "$port" -gt 65535 ]; then
    bad_entry "$1" "has a port outside 1-65535"
  fi
  case "$ip" in
  *:*)
    $ipv6 || bad_entry "$1" "is IPv6, but the container has no IPv6"
    tables=ip6tables
    ;;
  *) tables=iptables ;;
  esac
}

# allow_endpoint adds the ACCEPT rule for one checked entry and pins its
# host to its IP in $hosts_file (host-only networks have no DNS).
allow_endpoint() {
  parse_entry "$1"
  echo "$ip $host" >>"$hosts_file"
  "$tables" -A OUTPUT -p "$proto" -d "$ip" --dport "$port" -j ACCEPT
  echo "entrypoint.sh: egress allowed to $host ($ip) $proto/$port"
}

# lock_egress denies all outbound traffic except the space-separated
# entries in $1. Every entry is checked before any rule is installed, so a
# bad one stops the run with nothing half-built; any later failure also
# stops it rather than starting unrestricted.
lock_egress() {
  set -f # split entries on spaces; never glob them
  for entry in $1; do
    parse_entry "$entry"
  done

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

# install_egress_firewall locks egress to ISOLATE_EGRESS, which isolate's
# runtime (internal/container runArgs) sets from Spec.Net.Egress for a run in
# a confined network mode; unset means the run has no firewall. Set but
# empty denies all egress but loopback: a firewall that allows nothing.
install_egress_firewall() {
  if [ "${ISOLATE_EGRESS+set}" = set ]; then
    lock_egress "$ISOLATE_EGRESS"
  fi
}
