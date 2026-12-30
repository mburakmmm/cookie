#!/usr/bin/env bash
# m09run.sh OUTDIR [cookie|linux]...: boot the M09 Debian disk on Cookie and
# on the Linux 6.12 reference (side by side, a disk each), check the file
# systems, and compare. ONLY="70 80": just those scenarios. Env as run.sh.
# KARGS: more kernel arguments (shim.prof=1; then scripts/prof.py LOG ELF).
. "$(dirname "$0")/common.sh"
E2="${E2FSPROGS:-/opt/homebrew/opt/e2fsprogs/sbin}"
mkdir -p "$1"; out=$(cd "$1" && pwd); shift; [ $# -gt 0 ] || set -- cookie linux
"$ROOT/scripts/mkdebian.sh"
export NETFWD=",guestfwd=tcp:10.0.2.100:80-cmd:$ROOT/tests/m07/host-peer.sh" NET=1 MEM="${MEM:-2G}" SMP="${SMP:-4}"
one() {
  local k=$1 l kept=""
  if [ "$k" = linux ] && [ "${REF_CACHE:-0}" = 1 ]; then
    kept=$(python3 -I "$ROOT/scripts/refcache.py" m09 "f:$ROOT/tests/m09/disk" "f:$ROOT/tests/m07/host-peer.sh" "f:$ROOT/scripts/m09disk.sh" "f:$ROOT/scripts/linux-ref.sh" "f:$BUILD/linux-ref/Image" "s:$BUILD/m09/debian.img" "$MEM $SMP ${ACCEL:-tcg} ${CPU:-} only ${ONLY:-} limit ${LIMIT:-}")
    if [ -s "$kept" ]; then cp "$kept" "$out/linux.log"; echo "linux: kept from an earlier run (${kept##*/})"; return; fi
  fi
  "$ROOT/scripts/m09disk.sh" "$out/$k.img"
  if [ "$k" = linux ]; then l=$(DISK="$out/$k.img" "$ROOT/scripts/linux-ref.sh" m07 2>"$out/linux.err") && cp "$l" "$out/linux.log" || cat "$out/linux.err"
  else DISK="$out/$k.img" RNG=1 TIMEOUT="${TIMEOUT:-1800}" LOG="$out/cookie.log" "$ROOT/scripts/run.sh" m07 ${KARGS:-} > /dev/null 2>&1 || echo "cookie: exit $?"; fi
  LC_ALL=C "$E2/e2fsck" -fn "$out/$k.img" > "$out/$k.fsck" 2>&1 || echo "$k: e2fsck reports errors"
  if [ -n "$kept" ]; then echo "$kept" > "$out/kept"; fi
  rm -f "${out:?}/$k.img"
}
for k; do one "$k" & done; wait
[ -f "$out/cookie.log" ] && [ -f "$out/linux.log" ] || exit 1
grep -q '^== END' "$out/cookie.log" || echo "cookie: did not finish"
python3 -I "$ROOT/scripts/diff-linux.py" "$out/cookie.log" "$out/linux.log" > "$out/diff.txt" || rc=1
if [ -z "${rc:-}" ] && [ -f "$out/kept" ] && ! tr -d '\r' < "$out/linux.log" | grep '^== STATUS ' | grep -qv 'status=0$'; then
  kept=$(cat "$out/kept"); mkdir -p "${kept%/*}"; cp "$out/linux.log" "$kept.$$"; mv "$kept.$$" "$kept"
fi
tail -1 "$out/diff.txt"; exit ${rc:-0}
