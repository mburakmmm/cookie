#!/usr/bin/env bash
# M05 gate (ROADMAP GATE 5): dynamic musl userland with BusyBox init as PID 1.
#   - initramfs m05.cpio: the dynamic Alpine busybox 1.37.0, musl ld.so
#     1.2.5, shared libraries, dynamic C test programs and a cgo Go binary;
#     /sbin/init (BusyBox) is PID 1, rcS mounts proc/sys/tmp and runs
#     /tests/NN-*.sh, then powers off - on 1/2/4 vCPUs, RUNS boots each
#   - Linux 6.12 differential: the same initramfs booted with rdinit=/sbin/init
#   - serialised-vCPU profile; HVF secondary (separate, SKIP if unavailable)
# A boot passes only if QEMU exited by itself, every scenario ended with
# status 0, no test line failed and init powered the machine off.
# Raw logs: artifacts/logs/m05-<stamp>/. Env: RUNS (default 5), TIMEOUT.
. "$(dirname "$0")/common.sh"
. "$ROOT/scripts/gatelib.sh"
runs="${RUNS:-5}"
stamp="$(date -u +%Y%m%dT%H%M%SZ)"
out="$ROOT/artifacts/logs/m05-$stamp"
mkdir -p "$out"
img="$BUILD/cookie-m00.img"
[ -f "$img" ] || { echo "no image; run scripts/build.sh" >&2; exit 1; }
cp "$BUILD/cookie-m00.manifest.json" "$out/"
( cd "$BUILD" && shasum -a 256 cookie-m00.img kernel-m00.elf boot.elf ) > "$out/sha256.txt"
shasum -a 256 "$ROOT/kernel/m00/initramfs/m05.cpio" "$BUILD"/userland/*.apk | sed "s#$ROOT/##" > "$out/userland.sha256"
"$ROOT/scripts/env-record.sh" "$out/env.txt" >/dev/null
tier_note "$out/env.txt"
nscen=$(ls "$ROOT"/tests/m05/[0-9][0-9]-*.sh | wc -l | tr -d ' ')

pass=0; fail=0; skip=0
summary="$out/summary.txt"; : > "$summary"
record() { echo "$1" | tee -a "$summary"; }

check_m05() { # name log: QEMU status, scenario statuses, no failing lines
  local name=$1 log=$2 why=""
  local rc; rc=$(cat "${log%.log}.rc" 2>/dev/null)
  [ "$rc" = 0 ] || why="qemu exit status $rc (124 = timeout)"
  local ok; ok=$(tr -d '\r' < "$log" | grep -c '^== STATUS .* status=0$')
  [ -z "$why" ] && [ "$ok" != "$nscen" ] && why="$ok/$nscen scenarios with status 0"
  [ -z "$why" ] && tr -d '\r' < "$log" | grep -qE '^T .* FAIL|DONE fails=[1-9]' && why="a test line failed"
  [ -z "$why" ] && ! grep -qF "init-poweroff          PASS" "$log" && why="no clean poweroff"
  [ -z "$why" ] && ! grep -qF "COOKIE-M00 RESULT: PASS" "$log" && why="kernel result not PASS"
  if [ -z "$why" ]; then pass=$((pass+1)); record "PASS $name"; else fail=$((fail+1)); record "FAIL $name: $why"; fi
}

boot() { # name [env assignments...]
  local name=$1; shift
  local t0; t0=$(python3 -I -c 'import time;print(time.time())')
  local rc=0
  env TIMEOUT="${TIMEOUT:-600}" "$@" LOG="$out/$name.log" "$ROOT/scripts/run.sh" m05 >/dev/null 2>&1 || rc=$?
  echo "$rc" > "$out/$name.rc"
  python3 -I -c "import time;print('$name wall_s=%.3f' % (time.time()-$t0))" >> "$out/timing.txt"
}

for cpus in $CPU_PROFILES; do
  for i in $(seq 1 "$runs"); do
    spawn boot "m05-smp$cpus-$i" SMP=$cpus
    later check_m05 "m05-smp$cpus-$i" "$out/m05-smp$cpus-$i.log"
  done
done

if [ "$SERIAL" = 1 ]; then
  spawn boot tcg-single-smp4 ACCEL=tcg,thread=single SMP=4 TIMEOUT=3300
  later check_m05 tcg-single-smp4 "$out/tcg-single-smp4.log"
fi

settle
diffsrc="$out/m05-smp2-1.log"; [ -f "$diffsrc" ] || diffsrc=$(ls "$out"/m05-smp*-1.log | head -1)
if ref=$("$ROOT/scripts/linux-ref.sh" m05 2>"$out/linux-ref.err"); then
  cp "$ref" "$out/linux-6.12-reference.log"
  if python3 -I "$ROOT/scripts/diff-linux.py" "$diffsrc" "$out/linux-6.12-reference.log" > "$out/diff-linux.txt"; then
    pass=$((pass+1)); record "PASS linux-differential ($(tail -1 "$out/diff-linux.txt"))"
  else fail=$((fail+1)); record "FAIL linux-differential: $(tail -1 "$out/diff-linux.txt")"; fi
else
  fail=$((fail+1)); record "FAIL linux-differential: reference run failed ($(head -1 "$out/linux-ref.err"))"
fi

if hvf_available; then
  for cpus in 2 4; do
    boot hvf-smp$cpus RNG=1 ACCEL=hvf CPU=host SMP=$cpus
    nf=$fail; check_m05 "hvf-secondary-smp$cpus (separate profile)" "$out/hvf-smp$cpus.log"
    if [ $fail != "$nf" ]; then fail=$nf; else pass=$((pass-1)); fi # informational
  done
else
  skip=$((skip+1)); record "SKIP hvf-secondary (Hypervisor.framework unavailable)"
fi

settle
record "TOTAL pass=$pass fail=$fail skip=$skip logs=$out"
[ $fail = 0 ]
