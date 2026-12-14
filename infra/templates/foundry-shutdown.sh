#!/bin/bash
# Shuts Foundry down before the host stops (the foundry-shutdown SSM document
# in infra/ci.tf, run by `task host:stop`). It takes no parameters. Any failure
# exits non-zero, and host:stop then leaves the instance running.
set -u

root=
if (( EUID != 0 )); then
  root=${FOUNDRY_TEST_ROOT:-}
fi
script="$root/foundry/stop_foundry.sh"
if [ ! -f "$script" ]; then
  echo "$script is missing; leaving Foundry and the host running" >&2
  exit 1
fi

echo "Running $script"
# The legacy script may exit non-zero when Foundry is already stopped. The
# service stop and the process check below decide the outcome.
if ! bash "$script"; then
  echo "$script failed; checking Foundry anyway" >&2
fi

if ! systemctl stop foundry.service; then
  echo "systemctl stop foundry.service failed; leaving the host running" >&2
  exit 1
fi

# Prints the PIDs of processes that could still be writing Foundry data: any
# working directory under /foundry, an executable named foundry or foundryvtt
# or under a foundryvtt directory, or a command line naming foundryvtt,
# /foundry/ or --dataPath. That covers relative launches such as
# `node main.js` from /foundry/foundryvtt and renamed argv[0], which systemd
# and a path match would both miss. Returns 2 if a live process can't be
# inspected.
foundry_writers() {
  local dir pid stat fields state flags started cwd exe cmdline
  for dir in "$root/proc"/[0-9]*; do
    pid=${dir##*/}
    [ "$pid" = "$$" ] || [ "$pid" = "$BASHPID" ] && continue
    # Zombies have exited and kernel threads (PF_KTHREAD) can't write files.
    if ! stat=$(cat "$dir/stat" 2>/dev/null); then
      [ -d "$dir" ] || continue
      echo "Cannot inspect process $pid" >&2
      return 2
    fi
    read -r -a fields <<<"${stat##*) }"
    state=${fields[0]}
    flags=${fields[6]}
    started=${fields[19]}
    case "$state" in Z | X | x) continue ;; esac
    (( flags & 0x00200000 )) && continue
    if ! cmdline=$(tr '\0' ' ' 2>/dev/null <"$dir/cmdline") ||
      ! cwd=$(readlink "$dir/cwd" 2>/dev/null) ||
      ! exe=$(readlink "$dir/exe" 2>/dev/null) ||
      [ -z "$cmdline" ]; then
      [ -d "$dir" ] || continue
      echo "Cannot inspect process $pid" >&2
      return 2
    fi
    # A PID reused mid-scan would pair one process's stat with another's
    # paths, so the start time must not have changed.
    if ! stat=$(cat "$dir/stat" 2>/dev/null); then
      [ -d "$dir" ] || continue
      echo "Cannot inspect process $pid" >&2
      return 2
    fi
    read -r -a fields <<<"${stat##*) }"
    if [ "${fields[19]}" != "$started" ]; then
      echo "Process $pid changed during inspection" >&2
      return 2
    fi
    cwd=${cwd% (deleted)}
    exe=${exe% (deleted)}
    case "$cwd" in
      /foundry | /foundry/*) echo "$pid $cmdline (in $cwd)"; continue ;;
    esac
    case "${exe,,}" in
      */foundry | */foundryvtt | */foundryvtt/* | /foundry/*) echo "$pid $cmdline ($exe)"; continue ;;
    esac
    case "$cmdline" in
      *[Ff]oundry[Vv][Tt][Tt]* | */foundry/* | *--dataPath*) echo "$pid $cmdline" ;;
    esac
  done
}

gone=false
for _ in $(seq 1 90); do
  if ! writers=$(foundry_writers); then
    echo "Could not check for Foundry processes; leaving the host running" >&2
    exit 1
  fi
  if ! listeners=$(ss -H -ltn 'sport = :30000'); then
    echo "Could not check port 30000; leaving the host running" >&2
    exit 1
  fi
  if [ -z "$writers" ] && [ -z "$listeners" ]; then
    gone=true
    break
  fi
  sleep 1
done
if [ "$gone" != true ]; then
  echo "Foundry is still running; leaving the host running" >&2
  [ -z "$writers" ] || echo "$writers" >&2
  [ -z "$listeners" ] || echo "Listening on port 30000: $listeners" >&2
  exit 1
fi

# Plain sync(2) always reports success; syncfs(2) on the data volume reports
# writeback errors.
if ! sync -f /foundry; then
  echo "sync of /foundry failed; leaving the host running" >&2
  exit 1
fi

echo "Foundry is stopped"
