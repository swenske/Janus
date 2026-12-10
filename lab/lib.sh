# Sourced by every script of lab/bin: the lab's inventory (LAB_ENV, default
# lab/lab.env - see lab.env.example) and the helpers they share.
# docs/contributing/lab.md says what each script measures.

LAB_KIT=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
LAB_ENV=${LAB_ENV:-$LAB_KIT/lab.env}
if ! [ -r "$LAB_ENV" ]; then
  echo "lab: no inventory at $LAB_ENV - copy lab/lab.env.example there, or set LAB_ENV (docs/contributing/lab.md)" >&2
  exit 2
fi
# shellcheck source=SCRIPTDIR/lab.env.example
source "$LAB_ENV"
JANUSCTL=${JANUSCTL:-janusctl}
# janusctl renews its context's certificate with the token.
if [ -n "${LAB_TOKEN_FILE:-}" ] && [ -r "$LAB_TOKEN_FILE" ]; then
  JANUS_TOKEN=$(<"$LAB_TOKEN_FILE")
  export JANUS_TOKEN
fi

# ts: the time, UTC, to the millisecond - every script stamps its actions.
ts() { date -u +%H:%M:%S.%N | cut -c1-12; }
die() { echo "$(basename "$0"): $*" >&2; exit 1; }
usage() { sed -n '2,/^[^#]/{/^#/s/^# \{0,1\}//p}' "$0" >&2; exit 2; }

# jx NODE ARGS... - janusctl on one node of the lab, through its context.
jx() { local n=$1; shift; "$JANUSCTL" -context "$LAB_CONTEXT" -n "$n" "$@"; }

# api METHOD PATH [JSON] - the lab Controller's API with the token; prints
# the body, then the HTTP status on a line of its own. Without
# LAB_CONTROLLER_CA the certificate isn't checked: a lab only.
api() {
  local tls=(-k)
  [ -n "${LAB_CONTROLLER_CA:-}" ] && tls=(--cacert "$LAB_CONTROLLER_CA")
  curl -sS "${tls[@]}" -X "$1" -H "Authorization: Bearer ${JANUS_TOKEN:-}" \
    -H 'Content-Type: application/json' ${3:+--data-binary "$3"} \
    -w '\n%{http_code}\n' "$LAB_CONTROLLER$2"
}

# rx CLIENT 'COMMAND' - runs a bash command on a client (an SSH target, or
# `local`), its quoting kept whatever the remote shell.
rx() {
  local c=$1 b; shift
  b=$(printf '%s' "$*" | base64 -w0)
  if [ "$c" = local ]; then
    bash -c "$*"
  else
    ssh -o BatchMode=yes -o ForwardX11=no "$c" "echo $b | base64 -d | bash"
  fi
}

# rput CLIENT FILE DEST - copies a file of the kit onto a client.
rput() {
  if [ "$1" = local ]; then
    install -D -m 0755 "$2" "$3"
  else
    ssh -o BatchMode=yes -o ForwardX11=no "$1" "mkdir -p '$(dirname "$3")' && cat > '$3' && chmod 0755 '$3'" < "$2"
  fi
}

# ridle CLIENT... - fails when one of them must not be used now
# (LAB_CLIENT_BUSY succeeds there).
ridle() {
  local c
  [ -n "${LAB_CLIENT_BUSY:-}" ] || return 0
  for c in "$@"; do
    if rx "$c" "$LAB_CLIENT_BUSY" >/dev/null 2>&1; then
      echo "lab: $c is busy ($LAB_CLIENT_BUSY) - not used" >&2
      return 1
    fi
  done
}

# hv HYPERVISOR COMMAND... - a command on a libvirt host.
hv() { local h=$1; shift; ssh -o BatchMode=yes -o ForwardX11=no "$h" "$@"; }

# domainof NODE - "HYPERVISOR DOMAIN" of a node's virtual machine: its name,
# or janus-<name> (the Controller's machines).
domainof() {
  local h d
  for h in $LAB_HYPERVISORS; do
    for d in "$1" "janus-$1"; do
      if hv "$h" sudo -n virsh -q dominfo "$d" >/dev/null 2>&1; then
        echo "$h $d"
        return 0
      fi
    done
  done
  return 1
}

# up NODE - janusd answers on its API.
up() { timeout 3 "$JANUSCTL" -context "$LAB_CONTEXT" -n "$1" system hostname >/dev/null 2>&1; }

# targets - the URLs a measure probes by default: the VIP, and the anycast
# address when the lab has one, comma-separated.
targets() { echo "$LAB_VIP_URL${LAB_ANYCAST_URL:+,$LAB_ANYCAST_URL}"; }

# elapsed T0 - seconds since T0 (date +%s.%N), one decimal.
elapsed() { awk -v a="$1" -v b="$(date +%s.%N)" 'BEGIN { printf "%.1f", b - a }'; }
