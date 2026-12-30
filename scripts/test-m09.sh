#!/usr/bin/env bash
# M09 gate (ROADMAP GATE 3): unmodified Debian 13 (glibc) packages.
#   - the disk of scripts/mkdebian.sh (packages.lock; installed by Debian's
#     own dpkg under the Linux reference), one fresh copy per boot
#   - scenarios (tests/m09/disk/cookie/tests): dpkg, bash, coreutils and
#     friends, python3, git, curl (local network, HTTPS), sqlite3, gcc with
#     threads.c (robust and PI futexes, /proc/PID/task, timers), and apart
#     from those Debian's Go toolchain and cgo (80-go)
#   - the same disk under Linux 6.12, compared line by line; e2fsck -fn
# The reference accelerator is TCG. 80-go builds the Go standard library and
# takes minutes there: outside the full tier it runs on HVF only, and says so.
# Raw logs: artifacts/logs/m09-<stamp>/.
. "$(dirname "$0")/common.sh"
. "$ROOT/scripts/gatelib.sh"
stamp="$(date -u +%Y%m%dT%H%M%SZ)"; out="$LOGS/m09-$stamp"; mkdir -p "$out"
summary="$out/summary.txt"; : > "$summary"; pass=0 fail=0 skip=0
record() { echo "$1" | tee -a "$summary"; }
if [ ! -f "$BUILD/m09/debian.img" ] && [ ! -d "$BUILD/debian" ]; then
  # The packages (170 MB) are fetched only when asked for.
  record "SKIP m09: no Debian packages; scripts/debian.py fetch build/debian"; echo "TOTAL pass=0 fail=0 skip=1 logs=$out" | tee -a "$summary"; exit 0
fi
"$ROOT/scripts/mkdebian.sh" > "$out/mkdebian.txt" 2>&1 || { record "FAIL Debian disk (mkdebian.txt)"; echo "TOTAL pass=0 fail=1 logs=$out"; exit 1; }
cp "$(lock m09)" "$out/"; cp "$BUILD/cookie-m00.manifest.json" "$out/"
"$ROOT/scripts/env-record.sh" "$out/env.txt" >/dev/null; tier_note "$out/env.txt"
all=$(cd "$ROOT/tests/m09/disk/cookie/tests" && ls [0-9]*.sh | cut -c1-2 | tr '\n' ' ')
base=${all/80 /}

scen() { # NAME "SCENARIOS" [ENV...]
  local n=$1 s=$2 t0=$SECONDS rc=0; shift 2
  env ONLY="$s" "$@" "$ROOT/scripts/m09run.sh" "$out/$n" > "$out/$n.txt" 2>&1 || rc=$?; echo $rc > "$out/$n.rc"
  echo "$n wall $((SECONDS - t0))s" >> "$out/timing.txt"
}
result() { # NAME "SCENARIOS" LABEL
  local d="$out/$1" want why="" k; want=$(wc -w <<<"$2" | tr -d ' ')
  for k in cookie linux; do
    [ "$(cat "$d/$k.log" 2>/dev/null | tr -d '\r' | grep -ac '^== STATUS .* status=0$')" = "$want" ] || why+="$k: not every scenario ended with status 0; "
  done
  grep -aq 'COOKIE-M00 RESULT: PASS' "$d/cookie.log" 2>/dev/null || why+="kernel result not PASS; "
  grep -q "^DIFF-LINUX programs=$want .* differences=0$" "$d/diff.txt" 2>/dev/null || why+="$(tail -1 "$d/diff.txt" 2>/dev/null || true); "
  [ "$(cat "$d.rc" 2>/dev/null)" = 0 ] || why+="$(tail -1 "$d.txt" || true)"
  grep -q e2fsck "$d.txt" && why+="; $(grep e2fsck "$d.txt")"
  if [ -z "$why" ]; then pass=$((pass+1)); record "PASS $3: $(tail -1 "$d/diff.txt")"; else fail=$((fail+1)); record "FAIL $3: $why"; fi
}

jobs=()
add() { jobs+=("$1|$2|$3"); local n=$1 s=$2; shift 3; spawn scen "$n" "$s" "$@"; }
if [ "${ACCEL:-tcg}" = hvf ]; then
  add hvf-4 "$base" "HVF, 4 vCPUs, scenarios $base" SMP=4
  add hvf-go "80" "HVF, native Go toolchain and cgo" SMP=4
else
  for c in $CPU_PROFILES; do
    if [ "$PAR" -gt 1 ]; then # two boots beside each other
      s="10 15 20 25 30"; add "tcg-$c-a" "$s" "TCG, $c vCPUs, scenarios $s" SMP="$c" TIMEOUT=900
      s=${base#"$s "}; add "tcg-$c-b" "$s" "TCG, $c vCPUs, scenarios $s" SMP="$c" TIMEOUT=900
      continue
    fi
    s=$base; [ "$c" = 4 ] && s=$all
    add "tcg-$c" "$s" "TCG, $c vCPUs, scenarios $s" SMP="$c" TIMEOUT=2700
  done
  if hvf_available || { [ $ARCH = arm64 ] && [ "$(uname -s)" = Darwin ] && [ "$(sysctl -n kern.hv_support 2>/dev/null)" = 1 ]; }; then
    add hvf-go "80" "HVF only (not TCG), native Go toolchain and cgo" SMP=4 ACCEL=hvf CPU=host
  else skip=$((skip+1)); record "SKIP native Go toolchain on HVF: no hypervisor"; fi
fi
settle
for j in "${jobs[@]}"; do IFS='|' read -r n s l <<<"$j"; result "$n" "$s" "$l"; done
echo "TOTAL pass=$pass fail=$fail skip=$skip logs=$out" | tee -a "$summary"
[ "$fail" = 0 ]
