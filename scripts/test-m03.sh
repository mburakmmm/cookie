#!/usr/bin/env bash
# M03 gate (ROADMAP GATE 3): EL0 and the Linux process model.
#   - m03 suite (EL0 entry/exit/stdio, L1 syscall semantics, signals,
#     process model, unmodified static Go program, hostile processes beside a
#     victim, quotas/reserve/fork bomb, kernel integrity) on 1/2/4 vCPUs
#   - Linux reference differential: the same static ELFs on Linux 6.12
#     (Debian trixie kernel, same QEMU virt profile) vs Cookie (m03diff)
#   - serialised-vCPU profile (single-threaded TCG, 4 vCPUs)
#   - CPU without FEAT_PAN (cortex-a72): informational, isolation evidence
#     comes from the PAN profiles
#   - HVF secondary profile (reported separately; SKIP if unavailable)
# A boot passes only if QEMU exited by itself and the serial log has the
# expected markers. Raw logs: artifacts/logs/m03-<stamp>/. Env: RUNS (m03
# boots per CPU profile, default 5), TIMEOUT per boot (default 300 s).
. "$(dirname "$0")/common.sh"
. "$ROOT/scripts/gatelib.sh"
runs="${RUNS:-5}"
stamp="$(date -u +%Y%m%dT%H%M%SZ)"
out="$ROOT/artifacts/logs/m03-$stamp"
mkdir -p "$out"
img="$BUILD/cookie-m00.img"
[ -f "$img" ] || { echo "no image; run scripts/build.sh" >&2; exit 1; }
cp "$BUILD/cookie-m00.manifest.json" "$out/"
( cd "$BUILD" && shasum -a 256 cookie-m00.img kernel-m00.elf boot.elf ) > "$out/sha256.txt"
( cd "$ROOT/kernel/m00/userbin" && shasum -a 256 *.elf ) > "$out/userbin.sha256"
"$ROOT/scripts/env-record.sh" "$out/env.txt" >/dev/null
tier_note "$out/env.txt"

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
  env TIMEOUT="${TIMEOUT:-300}" ${envs[@]+"${envs[@]}"} LOG="$out/$name.log" "$ROOT/scripts/run.sh" "$@" >/dev/null 2>&1 || rc=$?
  echo "$rc" > "$out/$name.rc"
  python3 -I -c "import time;print('$name wall_s=%.3f' % (time.time()-$t0))" >> "$out/timing.txt"
}

OK=( "COOKIE-M00 RESULT: PASS" "[shim] EXIT code=0 reason=exit_group" "[shim] POWEROFF" '!FATAL' '!KILLED' )
M03=( "COOKIE-M03 EL0 processes: PAN=true" "M00 TEST kernel-intact" "isolation-hostile-processes PASS" "el0-gohello            PASS" )

for cpus in $CPU_PROFILES; do
  for i in $(seq 1 "$runs"); do
    spawn boot "m03-smp$cpus-$i" SMP=$cpus -- m03
    later expect "m03-smp$cpus-$i" "$out/m03-smp$cpus-$i.log" "${OK[@]}" "${M03[@]}" "[shim] CPUs online=$cpus"
  done
done

if [ "$SERIAL" = 1 ]; then
  spawn boot tcg-single-smp4 ACCEL=tcg,thread=single SMP=4 TIMEOUT=1500 -- m03
  later expect tcg-single-smp4 "$out/tcg-single-smp4.log" "${OK[@]}" "${M03[@]}"
fi

# Linux differential (reference kernel downloaded once, hash pinned).
spawn boot m03diff-smp2 SMP=2 -- m03diff
settle
if ref=$("$ROOT/scripts/linux-ref.sh" 2>"$out/linux-ref.err"); then
  cp "$ref" "$out/linux-6.12-reference.log"
  if python3 -I "$ROOT/scripts/diff-linux.py" "$out/m03diff-smp2.log" "$out/linux-6.12-reference.log" > "$out/diff-linux.txt"; then
    pass=$((pass+1)); record "PASS linux-differential ($(tail -1 "$out/diff-linux.txt"))"
  else fail=$((fail+1)); record "FAIL linux-differential: $(tail -1 "$out/diff-linux.txt")"; fi
else
  fail=$((fail+1)); record "FAIL linux-differential: reference run failed ($(head -1 "$out/linux-ref.err"))"
fi

# No FEAT_PAN: runs, but the isolation claim does not rest on it.
spawn boot no-pan-cortex-a72 ACCEL="$QEMU_ACCEL" CPU=cortex-a72 RNG=1 SMP=2 -- m03
settle
if grep -qF "COOKIE-M00 RESULT: PASS" "$out/no-pan-cortex-a72.log" && grep -qF "PAN=false" "$out/no-pan-cortex-a72.log"; then
  record "PASS no-pan-cortex-a72 (informational: PAN=false)"
else record "FAIL no-pan-cortex-a72 (informational, not counted)"; fi

if hvf_available; then
  for cpus in 2 4; do
    boot hvf-smp$cpus RNG=1 ACCEL=hvf CPU=host SMP=$cpus -- m03
    if grep -qF "COOKIE-M00 RESULT: PASS" "$out/hvf-smp$cpus.log" && [ "$(cat "$out/hvf-smp$cpus.rc")" = 0 ]; then
      record "PASS hvf-secondary-smp$cpus (separate profile)"
    else record "FAIL hvf-secondary-smp$cpus (separate profile, not counted in TCG gate)"; fi
  done
else
  skip=$((skip+1)); record "SKIP hvf-secondary (Hypervisor.framework unavailable)"
fi

settle
record "TOTAL pass=$pass fail=$fail skip=$skip logs=$out"
[ $fail = 0 ]
