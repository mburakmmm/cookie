#!/usr/bin/env bash
# m09disk.sh OUT: a copy of the installed Debian disk with the scenarios of
# tests/m09/disk. ONLY="70 80": just those.
# LIMIT: seconds each may take (600).
. "$(dirname "$0")/common.sh"
E2="${E2FSPROGS:-/opt/homebrew/opt/e2fsprogs/sbin}"
clone "$BUILD/m09/debian.img" "$1"
cmds=$(mktemp); trap 'rm -f "$cmds"' EXIT
cd "$ROOT/tests/m09/disk/cookie"
{ for d in tests src bin; do echo "mkdir /cookie/$d"; done
  for f in stage2 tests/*.sh src/*; do echo "write $PWD/$f /cookie/$f"; case $f in src/*) ;; *) echo "sif /cookie/$f mode 0100755" ;; esac; done
  echo "write $("$ROOT/scripts/userland.sh" | tail -1)/bin/busybox.static /cookie/bin/busybox"; echo "sif /cookie/bin/busybox mode 0100755"
  if [ -n "${ONLY:-}" ]; then echo "$ONLY" > "$cmds.only"; echo "write $cmds.only /cookie/only"; fi
  if [ -n "${LIMIT:-}" ]; then echo "$LIMIT" > "$cmds.limit"; echo "write $cmds.limit /cookie/limit"; fi; } > "$cmds"
"$E2/debugfs" -w -f "$cmds" "$1" > /dev/null 2> "$cmds.err"; rm -f "$cmds.only" "$cmds.limit"
if grep -v '^debugfs ' "$cmds.err" | grep -q .; then cat "$cmds.err" >&2; rm -f "$cmds.err"; exit 1; fi; rm -f "$cmds.err"
