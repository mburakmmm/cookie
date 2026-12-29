#!/usr/bin/env bash
# M00 gate: N consecutive clean boots + diagnostic profiles, raw serial logs
# archived under artifacts/logs/m00-<stamp>/ with a summary.
# Env: BOOTS (default 10), TIMEOUT per boot (default 120 s).
. "$(dirname "$0")/common.sh"
boots="${BOOTS:-10}"
stamp="$(date -u +%Y%m%dT%H%M%SZ)"
out="$LOGS/m00-$stamp"
trap swept EXIT
mkdir -p "$out"
img="$BUILD/cookie-m00.img"
[ -f "$img" ] || { echo "no image; run scripts/build.sh" >&2; exit 1; }
cp "$BUILD/cookie-m00.manifest.json" "$out/"
shasum -a 256 "$img" "$BUILD/kernel-m00.elf" "$BUILD/boot.elf" > "$out/sha256.txt"
"$ROOT/scripts/env-record.sh" "$out/env.txt" >/dev/null

pass=0; fail=0
summary="$out/summary.txt"
: > "$summary"
record() { echo "$1" | tee -a "$summary"; }

expect() { # name log rc pattern... ; all patterns must match, "!" prefix = must not match
  local name=$1 log=$2 rc=$3; shift 3
  local ok=1 why=""
  for p in "$@"; do
    if [[ $p == '!'* ]]; then
      if grep -qF -- "${p:1}" "$log"; then ok=0; why="unexpected '${p:1}'"; fi
    else
      if ! grep -qF -- "$p" "$log"; then ok=0; why="missing '$p'"; fi
    fi
  done
  if [ $ok = 1 ]; then pass=$((pass+1)); record "PASS $name (qemu rc=$rc)"
  else fail=$((fail+1)); record "FAIL $name (qemu rc=$rc): $why"; fi
}

boot() { # name args...
  local name=$1; shift
  local log="$out/$name.log" rc=0 t0 t1
  t0=$(python3 -I -c 'import time;print(time.time())')
  LOG="$log" TIMEOUT="${TIMEOUT:-120}" "$ROOT/scripts/run.sh" "$@" >/dev/null 2>&1 || rc=$?
  t1=$(python3 -I -c 'import time;print(time.time())')
  echo "$name wall_s=$(python3 -I -c "print(round($t1-$t0,3))")" >> "$out/timing.txt"
  LAST_RC=$rc
}

for i in $(seq 1 "$boots"); do
  boot "smoke-$i"
  expect "smoke-$i" "$out/smoke-$i.log" "$LAST_RC" \
    "COOKIE-M00 RESULT: PASS" "[shim] EXIT code=0 reason=exit_group" "[shim] POWEROFF" \
    '!FATAL' '!UNSUPPORTED syscall nr=20'
done
# Per-boot test counts (RESULT: PASS already implies zero failing tests).
for i in $(seq 1 "$boots"); do
  n=$(grep -c '^M00 TEST .* PASS' "$out/smoke-$i.log" || true)
  f=$(grep -c '^M00 TEST .* FAIL' "$out/smoke-$i.log" || true)
  echo "smoke-$i tests_pass=$n tests_fail=$f" >> "$out/timing.txt"
done

boot panic panic
expect "panic-diagnostics" "$out/panic.log" "$LAST_RC" \
  "panic: cookie m00 deliberate panic" "goroutine 1" "main.main()" "[shim] EXIT code=2 reason=exit_group" "[shim] POWEROFF"

boot fault fault
expect "fault-diagnostics" "$out/fault.log" "$LAST_RC" \
  "[signal SIGSEGV: segmentation violation code=0x1 addr=0x10" "panic: runtime error: invalid memory address or nil pointer dereference" "[shim] EXIT code=2 reason=exit_group" "[shim] POWEROFF"
# (since M02 the fault is delivered as SIGSEGV and the stock runtime panics,
# as on Linux; the shim's fatal dump for an unhandled fault: test-m02 fault-dfl)

# panic=N: an abnormal end resets the machine (QEMU -no-reboot exits on it).
boot panic-reset panic panic=-1
expect "panic-reset" "$out/panic-reset.log" "$LAST_RC" \
  "panic: cookie m00 deliberate panic" "[shim] EXIT code=2 reason=exit_group" "[shim] RESET" '![shim] POWEROFF'
boot fatal-reset fault-dfl panic=1
expect "fatal-reset" "$out/fatal-reset.log" "$LAST_RC" \
  "[shim] KILLED signal=11" "[shim] rebooting in 1 seconds (panic=)" "[shim] RESET" '![shim] POWEROFF'

boot trace shim.trace=1
expect "syscall-trace" "$out/trace.log" "$LAST_RC" "[trace] tid=1 nr=" "COOKIE-M00 RESULT: PASS" "[shim] EXIT code=0"

record "TOTAL pass=$pass fail=$fail boots=$((boots+5)) logs=$out"
[ $fail = 0 ]
