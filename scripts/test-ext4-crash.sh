#!/usr/bin/env bash
# ext4 journal crash test (M07R): the M07 disk as ext4 (mke2fs defaults),
# with tests/ext4crash/00-crash.sh as its only scenario. A kernel churns the
# file system and the VM is killed mid-write (QEMU stopped: what the guest
# had submitted is on the image, the rest is lost); then a kernel boots on
# the crashed image, replays the journal and verifies the files, and
# e2fsck -fn must find the volume clean. Matrix:
#   cookie crash -> cookie replay;  cookie crash -> linux replay;
#   linux crash  -> cookie replay.
# Raw logs: artifacts/logs/ext4crash-<stamp>/. Env: CRASH_AFTER (seconds of
# churn before the kill, default 20).
. "$(dirname "$0")/common.sh"
stamp="$(date -u +%Y%m%dT%H%M%SZ)"
out="$LOGS/ext4crash-$stamp"; mkdir -p "$out"
trap swept EXIT
E2="${E2FSPROGS:-/opt/homebrew/opt/e2fsprogs/sbin}"
after="${CRASH_AFTER:-20}"
summary="$out/summary.txt"; : > "$summary"
record() { echo "$1" | tee -a "$summary"; }

mkimg() { # the M07 disk with only the crash scenario
  FSTYPE=ext4 "$ROOT/scripts/mkalpinedisk.sh" "$1" >/dev/null
  { for t in $("$E2/debugfs" -R "ls -p /cookie/tests" "$1" 2>/dev/null | awk -F/ '$6 ~ /^[0-9][0-9]-/ {print $6}'); do
      echo "rm /cookie/tests/$t"; done
    echo "write $ROOT/tests/ext4crash/00-crash.sh /cookie/tests/00-crash.sh"; } > "$out/inject.debugfs"
  "$E2/debugfs" -w -f "$out/inject.debugfs" "$1" >/dev/null 2>&1
  LC_ALL=C "$E2/e2fsck" -fn "$1" >/dev/null 2>&1 || { echo "ext4crash: image preparation failed" >&2; exit 1; }
}

# boot KERNEL IMG LOG [crash]: with crash, kill the VM CRASH_AFTER seconds
# after the scenario reports CRASH-READY.
boot() {
  local k=$1 img=$2 log=$3 crash=${4:-}
  if [ "$k" = cookie ]; then
    TIMEOUT=1500 DISK="$img" RNG=1 SMP="${SMP:-2}" LOG="$log" "$ROOT/scripts/run.sh" m07 >/dev/null 2>&1 &
  else
    DISK="$img" "$ROOT/scripts/linux-ref.sh" m07 > "$log.path" 2>/dev/null &
  fi
  local runner=$! live=""
  if [ -n "$crash" ]; then
    for _ in $(seq 1 1400); do
      if [ "$k" = cookie ]; then live="$log.tmp"; else live=$(ls -t "$ROOT"/artifacts/linux-ref/m07-*.log 2>/dev/null | head -1); fi
      [ -n "$live" ] && grep -q '== CRASH-READY' "$live" 2>/dev/null && break
      sleep 1
    done
    sleep "$after"
    pkill -KILL -f "file=$img," || true # this VM only (its disk path)
    wait $runner 2>/dev/null || true
    if [ "$k" = cookie ] && [ -f "$log.tmp" ]; then mv "$log.tmp" "$log"; fi
    if [ "$k" = linux ]; then cp "$live" "$log" || true; fi
  else
    wait $runner 2>/dev/null || true
    if [ "$k" = linux ]; then cp "$(cat "$log.path" 2>/dev/null)" "$log" 2>/dev/null || echo "(linux run did not complete)" > "$log"; fi
  fi
  rm -f "$log.path"
}

check() { # check NAME IMG LOG
  LC_ALL=C "$E2/e2fsck" -fn "$2" > "$out/$1.fsck" 2>&1 && fs=clean || fs=ERRORS
  v=$(tr -d '\r' < "$3" | sed -n '/^== VERIFY/,/^== STATUS/p' | grep -E 'intact|checked|stale' | tr '\n' ';' || true)
  record "$1: e2fsck $fs; $v"
}

for src in cookie linux; do
  img="$out/$src-crash.img"; mkimg "$img"
  boot $src "$img" "$out/$src-crash.log" crash
  churn=$(tr -d '\r' < "$out/$src-crash.log" | grep -c '^churn ' || true)
  LC_ALL=C "$E2/e2fsck" -fn "$img" > "$out/$src-crash.fsck" 2>&1 || true
  rec=$(grep -c 'journal recovery' "$out/$src-crash.fsck" || true)
  record "$src crash: killed after ${churn}00+ churn steps; needs journal recovery: $rec"
  targets=(cookie); [ $src = cookie ] && targets=(cookie linux)
  for dst in "${targets[@]}"; do
    cp "$img" "$out/$src-to-$dst.img"
    boot $dst "$out/$src-to-$dst.img" "$out/$src-to-$dst.log"
    check "$src crash -> $dst replay" "$out/$src-to-$dst.img" "$out/$src-to-$dst.log"
    { grep -h '\[ext4\]\|EXT4-fs\|jbd2' "$out/$src-to-$dst.log" || true; } | tr -d '\r' | head -4 | sed 's/^/  /' | tee -a "$summary"
    [ "${KEEP_IMG:-0}" = 1 ] || rm -f "$out/$src-to-$dst.img"
  done
  [ "${KEEP_IMG:-0}" = 1 ] || rm -f "$img"
done
echo "logs: $out"
