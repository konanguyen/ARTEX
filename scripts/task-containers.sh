#!/usr/bin/env bash
# List or stop the task containers (worker and egress proxy) that the runner of THIS installation started.
#
# Usage:
#   scripts/task-containers.sh list    # ID, name and state of each one, running or not
#   scripts/task-containers.sh stop    # stop the running ones; fails unless none runs afterwards
#
# Run it at the installation root as a user who may use Docker (backup.sh --stop-services and restore.sh call it).
#
# How an installation's containers are recognised. The runner labels every container it creates with
# artex.managed_by=artex-runner, artex.task=<task id> and artex.component=worker|egress-proxy (sandbox/types.go).
# Those labels are the same for every installation on a Docker daemon, so they are only the first filter: a
# container belongs to this installation when one of its bind mounts comes from this installation's data
# directory. The runner bind-mounts data/tasks/<id> into the worker and data/egress-audit/<id> into the egress
# proxy, with the host path it reads from its own container's mounts (or from ARTEX_HOST_WORKSPACE_ROOT and
# ARTEX_HOST_AUDIT_ROOT when they are absolute, as the runner container has them, else as .env has them). Both
# sides are compared as canonical paths (realpath -m). Two installations never share a data directory, so the host
# path identifies the installation. Any Docker error stops the script (exit 1) instead of counting as "none". Containers of other installations, and any container without such a mount, are
# never listed or stopped.
set -euo pipefail
cd "$(dirname "$0")/.."

case "${1:-}" in
  list|stop) ACTION=$1 ;;
  *) echo "usage: scripts/task-containers.sh list|stop" >&2; exit 2 ;;
esac

shopt -s inherit_errexit   # a failing command inside $(...) fails the script too

# The runner container of this installation (it may be stopped; -a finds it).
RUNNER=$(docker compose ps -a -q artex-runner)

# ARTEX_HOST_WORKSPACE_ROOT and ARTEX_HOST_AUDIT_ROOT as the runner sees them: from its container when it exists,
# else from .env. Only these two values are read; the rest stays out of this process.
host_var() {
  local v=""
  if [ -n "$RUNNER" ]; then
    v=$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$RUNNER" | sed -n "s/^$1=//p")
  elif [ -f .env ]; then
    v=$(set -a; . ./.env; eval "printf '%s' \"\${$1:-}\"")
  fi
  printf '%s' "$v"
}

# The host directories of this installation that the runner mounts into task containers, canonical (realpath -m:
# symlinks resolved, // and /./ removed), so a path written another way still matches.
ROOTS=()
add_root() {
  local r
  [ -n "$1" ] || return 0
  r=$(realpath -m -- "$1")
  case "$r" in /|"") echo "refusing the root '$1': it would match every container" >&2; exit 1 ;; esac
  ROOTS+=("$r")
}
for v in ARTEX_HOST_WORKSPACE_ROOT ARTEX_HOST_AUDIT_ROOT; do
  val=$(host_var "$v")
  case "$val" in /app/data/*) ;; /*) add_root "$val" ;; esac
done
add_root "$PWD/data/tasks"; add_root "$PWD/data/egress-audit"
# What the runner itself resolved: the sources of its own mounts.
if [ -n "$RUNNER" ]; then
  SRCS=$(docker inspect -f \
    '{{range .Mounts}}{{if or (eq .Destination "/app/data/tasks") (eq .Destination "/app/data/egress-audit")}}{{println .Source}}{{end}}{{end}}' \
    "$RUNNER")
  while IFS= read -r src; do add_root "$src"; done <<<"$SRCS"
fi

mine() {   # mine ID: true when a bind mount of the container comes from one of ROOTS
  local out src r
  if ! out=$(docker inspect -f '{{range .Mounts}}{{if eq .Type "bind"}}{{println .Source}}{{end}}{{end}}' "$1" 2>&1); then
    case "$out" in *"No such"*) return 1 ;; esac   # removed meanwhile
    echo "docker inspect $1 failed: $out" >&2
    exit 1
  fi
  while IFS= read -r src; do
    [ -n "$src" ] || continue
    src=$(realpath -m -- "$src")
    for r in "${ROOTS[@]}"; do
      case "$src" in "$r"|"$r"/*) return 0 ;; esac
    done
  done <<<"$out"
  return 1
}

ours() {   # ours [running]: IDs of this installation's task containers (all, or only the running ones)
  local id ids filter=()
  [ "${1:-}" = running ] && filter=(--filter status=running)
  ids=$(docker ps -a -q --no-trunc --filter label=artex.managed_by=artex-runner "${filter[@]}") || exit 1
  for id in $ids; do
    if mine "$id"; then printf '%s\n' "$id"; fi
  done
}

if [ "$ACTION" = list ]; then
  all=$(ours)
  for id in $all; do
    docker inspect -f '{{.Id}} {{.Name}} {{.State.Status}} task={{index .Config.Labels "artex.task"}} component={{index .Config.Labels "artex.component"}}' "$id" \
      | sed 's#^\(.\{12\}\)[0-9a-f]* /#\1 #'
  done
  exit 0
fi

running=$(ours running)
if [ -n "$running" ]; then
  # shellcheck disable=SC2086 # one ID per word
  docker stop $running >/dev/null
fi
left=$(ours running)
if [ -n "$left" ]; then
  echo "task containers of this installation still running: $left" >&2
  exit 1
fi
n=0; for _ in $running; do n=$((n + 1)); done
echo "task containers of this installation: none running ($n stopped now)"
