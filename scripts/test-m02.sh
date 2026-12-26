#!/usr/bin/env bash
# M02 gate (SHIM.md §9 M02, ROADMAP GATE 2): Go runtime maturity.
#   - m02 suite (async preemption, signals, faults -> panics, register/FP/TLS
#     state across signal frames, memory return) : 25 clean boots over 1/2/4 vCPUs
#   - concurrent stress on 1/2/4 vCPUs for STRESS_SECS (default 600) each,
#     default GC and async preemption; baseline measurements in the logs
#   - serialised-vCPU profile (single-threaded TCG, 4 vCPUs)
#   - fault / fault-dfl / sigill / sigterm signal paths
#   - HVF secondary profile (reported separately; SKIP if unavailable)
# A boot passes only if QEMU exited by itself (status 0, not the timeout
# watchdog) and the serial log has the expected markers.
# Raw logs: artifacts/logs/m02-<stamp>/. Env: RUNS1/RUNS2/RUNS4 (m02 boots per
# CPU profile, default 9/8/8), STRESS_SECS, HVF_STRESS_SECS (default 120),
# TIMEOUT per functional boot (default 240 s), PARALLEL_STRESS (default 1).
. "$(dirname "$0")/common.sh"
. "$ROOT/scripts/gatelib.sh"
stamp="$(date -u +%Y%m%dT%H%M%SZ)"
out="$LOGS/m02-$stamp"
mkdir -p "$out"
img="$BUILD/cookie-m00.img"
[ -f "$img" ] || { echo "no image; run scripts/build.sh" >&2; exit 1; }
cp "$BUILD/cookie-m00.manifest.json" "$out/"
( cd "$BUILD" && shasum -a 256 cookie-m00.img kernel-m00.elf boot.elf ) > "$out/sha256.txt"
"$ROOT/scripts/env-record.sh" "$out/env.txt" >/dev/null
tier_note "$out/env.txt"
stress_s="${STRESS_SECS:-600}"
echo "stress_secs=$stress_s" >> "$out/env.txt"

pass=0; fail=0; skip=0
summary="$out/summary.txt"; : > "$summary"
record() { echo "$1" | tee -a "$summary"; }

expect() { # name log patterns... ("!" prefix = must not appear)
  local name=$1 log=$2; shift 2
  local ok=1 why=""
  local rcf="${log%.log}.rc"
  if [ ! -f "$rcf" ] || [ "$(cat "$rcf")" != 0 ]; then ok=0; why="qemu exit status $(cat "$rcf" 2>/dev/null) (124 = timeout)"; fi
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
  env TIMEOUT="${TIMEOUT:-240}" ${envs[@]+"${envs[@]}"} LOG="$out/$name.log" "$ROOT/scripts/run.sh" "$@" >/dev/null 2>&1 || rc=$?
  echo "$rc" > "$out/$name.rc"
  python3 -I -c "import time;print('$name wall_s=%.3f' % (time.time()-$t0))" >> "$out/timing.txt"
}

OK=( "COOKIE-M00 RESULT: PASS" "[shim] EXIT code=0 reason=exit_group" "[shim] POWEROFF" '!FATAL' '!KILLED' )

# Stress first (longest), optionally in parallel with each other.
stress_to=$((stress_s + 300))
for cpus in ${STRESS_CPUS:-$CPU_PROFILES}; do
  if [ "${PARALLEL_STRESS:-1}" = 1 ]; then
    boot "stress-smp$cpus" SMP=$cpus TIMEOUT=$stress_to -- stress "$stress_s" &
  else
    boot "stress-smp$cpus" SMP=$cpus TIMEOUT=$stress_to -- stress "$stress_s"
  fi
done
wait
for cpus in ${STRESS_CPUS:-$CPU_PROFILES}; do
  expect "stress-smp$cpus-${stress_s}s" "$out/stress-smp$cpus.log" "${OK[@]}" "[shim] CPUs online=$cpus" \
    "stress-integrity       PASS" "stress-liveness        PASS" "stress-memory-bounded  PASS" "M02 BASELINE"
done

# 25 clean boots of the m02 suite.
specs=""
for c in $CPU_PROFILES; do
  case $c in 1) d=${RUNS1:-9};; 2) d=${RUNS2:-8};; *) d=${RUNS4:-8};; esac
  specs="$specs $c:${RUNS:-$d}"
done
for spec in $specs; do
  cpus=${spec%%:*}; n=${spec#*:}
  for i in $(seq 1 "$n"); do
    spawn boot "m02-smp$cpus-$i" SMP=$cpus -- m02
    later expect "m02-smp$cpus-$i" "$out/m02-smp$cpus-$i.log" "${OK[@]}" "[shim] CPUs online=$cpus"
  done
done

if [ "$SERIAL" = 1 ]; then
  spawn boot tcg-single-smp4 ACCEL=tcg,thread=single SMP=4 TIMEOUT=600 -- m02
  later expect tcg-single-smp4 "$out/tcg-single-smp4.log" "${OK[@]}" "[shim] CPUs online=4"
fi

spawn boot fault SMP=2 -- fault
later expect fault-sigsegv-panic "$out/fault.log" "panic: runtime error: invalid memory address or nil pointer dereference" \
  "[signal SIGSEGV: segmentation violation code=0x1 addr=0x10" "[shim] EXIT code=2 reason=exit_group" "[shim] POWEROFF" '!FATAL'
fault_reg=FAR; [ $ARCH = amd64 ] && fault_reg=CR2
spawn boot fault-dfl SMP=2 -- fault-dfl
later expect fault-sig-dfl-killed "$out/fault-dfl.log" "[shim] KILLED signal=11" "$fault_reg=0x0000000000000018" "[shim] EXIT code=139 reason=signal" "[shim] POWEROFF"
spawn boot sigill SMP=2 -- sigill
later expect sigill-crash "$out/sigill.log" "SIGILL: illegal instruction" "[shim] EXIT code=2 reason=exit_group" "[shim] POWEROFF" '!FATAL'
spawn boot sigterm SMP=2 -- sigterm
later expect sigterm-pid1 "$out/sigterm.log" "COOKIE-M02 sigterm: raising" "[shim] EXIT code=143 reason=exit_group" "[shim] POWEROFF" '!KILLED' '!still running'

# HVF secondary profile: informational, never masks a TCG result.
settle
if hvf_available; then
  for cpus in 2 4; do
    boot hvf-smp$cpus RNG=1 ACCEL=hvf CPU=host SMP=$cpus -- m02
    if grep -qF "COOKIE-M00 RESULT: PASS" "$out/hvf-smp$cpus.log" && [ "$(cat "$out/hvf-smp$cpus.rc")" = 0 ]; then
      record "PASS hvf-secondary-smp$cpus (separate profile)"
    else record "FAIL hvf-secondary-smp$cpus (separate profile, not counted in TCG gate)"; fi
  done
  hs="${HVF_STRESS_SECS:-120}"
  boot hvf-stress-smp4 RNG=1 ACCEL=hvf CPU=host SMP=4 TIMEOUT=$((hs + 300)) -- stress "$hs"
  if grep -qF "COOKIE-M00 RESULT: PASS" "$out/hvf-stress-smp4.log" && [ "$(cat "$out/hvf-stress-smp4.rc")" = 0 ]; then
    record "PASS hvf-secondary-stress-smp4-${hs}s (separate profile)"
  else record "FAIL hvf-secondary-stress-smp4 (separate profile, not counted in TCG gate)"; fi
else
  skip=$((skip+1)); record "SKIP hvf-secondary (Hypervisor.framework unavailable)"
fi

settle
record "TOTAL pass=$pass fail=$fail skip=$skip logs=$out"
[ $fail = 0 ]
