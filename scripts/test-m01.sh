#!/usr/bin/env bash
# M01 gate (SHIM.md §9 M01): shim foundations on QEMU virt.
#   - m01 suite (contract semantics, scheduling, IRQs, SMP) on 1/2/4 vCPUs
#   - M00 smoke regression on 1/2/4 vCPUs
#   - serialised-vCPU profile (single-threaded TCG, 4 vCPUs)
#   - EL2 entry (virtualization=on), virtio-rng entropy (CPU without FEAT_RNG)
#   - console RX interrupt, controlled OOM stop, panic and fault diagnostics
#   - HVF secondary profile (reported separately; SKIP if unavailable)
# Raw serial logs: artifacts/logs/m01-<stamp>/. Env: RUNS (m01 boots per CPU
# profile, default 5), TIMEOUT per boot (default 180 s).
. "$(dirname "$0")/common.sh"
. "$ROOT/scripts/gatelib.sh"
runs="${RUNS:-5}"
stamp="$(date -u +%Y%m%dT%H%M%SZ)"
out="$LOGS/m01-$stamp"
mkdir -p "$out"
img="$BUILD/cookie-m00.img"
[ -f "$img" ] || { echo "no image; run scripts/build.sh" >&2; exit 1; }
cp "$BUILD/cookie-m00.manifest.json" "$out/"
( cd "$BUILD" && shasum -a 256 cookie-m00.img kernel-m00.elf boot.elf ) > "$out/sha256.txt"
"$ROOT/scripts/env-record.sh" "$out/env.txt" >/dev/null
tier_note "$out/env.txt"

pass=0; fail=0; skip=0
summary="$out/summary.txt"; : > "$summary"
record() { echo "$1" | tee -a "$summary"; }

expect() { # name log patterns... ("!" prefix = must not appear)
  local name=$1 log=$2; shift 2
  local ok=1 why=""
  local rcf="${log%.log}.rc"
  if [ -f "$rcf" ] && [ "$(cat "$rcf")" != 0 ]; then ok=0; why="qemu exit status $(cat "$rcf") (124 = timeout)"; fi
  for p in "$@"; do
    if [[ $p == '!'* ]]; then grep -qF -- "${p:1}" "$log" && { ok=0; why="unexpected '${p:1}'"; }
    else grep -qF -- "$p" "$log" || { ok=0; why="missing '$p'"; }; fi
  done
  if [ $ok = 1 ]; then pass=$((pass+1)); record "PASS $name"
  else fail=$((fail+1)); record "FAIL $name: $why"; fi
}

boot() { # name [env assignments...] -- [kernel args...]
  local name=$1; shift
  local envs=()
  while [ $# -gt 0 ] && [ "$1" != "--" ]; do envs+=("$1"); shift; done
  [ "${1:-}" = "--" ] && shift
  local t0; t0=$(python3 -I -c 'import time;print(time.time())')
  local rc=0
  env ${envs[@]+"${envs[@]}"} LOG="$out/$name.log" TIMEOUT="${TIMEOUT:-180}" "$ROOT/scripts/run.sh" "$@" >/dev/null 2>&1 || rc=$?
  echo "$rc" > "$out/$name.rc" # run.sh status: 124 = timeout watchdog fired
  python3 -I -c "import time;print('$name wall_s=%.3f' % (time.time()-$t0))" >> "$out/timing.txt"
}

# RESULT: PASS is only printed when every M00 TEST line passed.
OK=( "COOKIE-M00 RESULT: PASS" "[shim] EXIT code=0 reason=exit_group" "[shim] POWEROFF" '!FATAL' )
for cpus in $CPU_PROFILES; do
  for i in $(seq 1 "$runs"); do
    spawn boot "m01-smp$cpus-$i" SMP=$cpus -- m01
    later expect "m01-smp$cpus-$i" "$out/m01-smp$cpus-$i.log" "${OK[@]}" "[shim] CPUs online=$cpus"
  done
  for i in 1 2 3; do
    spawn boot "smoke-smp$cpus-$i" SMP=$cpus --
    later expect "smoke-smp$cpus-$i" "$out/smoke-smp$cpus-$i.log" "${OK[@]}"
  done
done

# Serialised vCPUs (single-threaded TCG): SMP correctness must not depend on
# host parallelism (a loaded CI runner behaves like this).
if [ "$SERIAL" = 1 ]; then
  spawn boot tcg-single-smp4 ACCEL=tcg,thread=single SMP=4 -- m01 serial
  later expect tcg-single-smp4 "$out/tcg-single-smp4.log" "${OK[@]}" "[shim] CPUs online=4"
fi

if [ $ARCH = arm64 ]; then
spawn boot el2-smp2 MACHINE=virt,gic-version=3,virtualization=on SMP=2 -- m01
later expect el2-entry "$out/el2-smp2.log" "${OK[@]}" "[shim] boot EL=2" "[shim] CPUs online=2"
fi

spawn boot virtio-rng ACCEL="$QEMU_ACCEL" RNG=1 CPU=$CPU_OLD SMP=2 -- m01
later expect virtio-rng-entropy "$out/virtio-rng.log" "${OK[@]}" "[shim] entropy: virtio-rng"

spawn boot no-entropy ACCEL="$QEMU_ACCEL" RNG=0 CPU=$CPU_OLD --
later expect no-entropy-refused "$out/no-entropy.log" "FATAL: no entropy source" "[shim] POWEROFF" '!COOKIE-M00 RESULT'

printf 'cookie-rx-line\n' > "$out/console-input.txt"
spawn boot console INPUT="$out/console-input.txt" INPUT_AFTER="waiting for one line" -- console
later expect console-rx-irq "$out/console.log" "${OK[@]}" 'got "cookie-rx-line\n"'

spawn boot oom MEM=256M -- oom
later expect oom-controlled "$out/oom.log" "[shim] FATAL: out of physical memory" "[shim] EXIT code=255 reason=fatal" "[shim] POWEROFF"

spawn boot panic -- panic
later expect panic-diagnostics "$out/panic.log" "panic: cookie m00 deliberate panic" "goroutine 1" "[shim] EXIT code=2 reason=exit_group"

spawn boot fault -- fault
later expect fault-diagnostics "$out/fault.log" "[signal SIGSEGV: segmentation violation code=0x1 addr=0x10" "[shim] EXIT code=2 reason=exit_group" "[shim] POWEROFF" # SIGSEGV since M02

# HVF secondary profile: informational, never masks a TCG result.
settle
if hvf_available; then
  for cpus in 2 4; do
    boot hvf-smp$cpus RNG=1 ACCEL=hvf CPU=host SMP=$cpus -- m01
    if grep -qF "COOKIE-M00 RESULT: PASS" "$out/hvf-smp$cpus.log"; then record "PASS hvf-secondary-smp$cpus (separate profile)"
    else record "FAIL hvf-secondary-smp$cpus (separate profile, not counted in TCG gate)"; fi
  done
else
  skip=$((skip+1)); record "SKIP hvf-secondary (Hypervisor.framework unavailable)"
fi

settle
record "TOTAL pass=$pass fail=$fail skip=$skip logs=$out"
[ $fail = 0 ]
