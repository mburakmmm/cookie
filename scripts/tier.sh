#!/usr/bin/env bash
# Test tiers (see README "Testing"):
#   dev    every edit       everything quick runs, but on the Mac's own CPU
#                           (HVF) instead of emulated: about a minute.
#                           Never evidence: TCG is the reference
#   quick  before a commit  host tests + each milestone suite once on 2 vCPUs,
#                           Linux differentials, short stress (minutes)
#   gate   before a push    what quick runs; a suite that fails beside the
#          and a release    others is run once more alone, and the result
#                           says so. 1 and 4 vCPUs and long runs: full, deep
#   full   on CI, at night  every profile: RUNS 5, serialised TCG, HVF,
#          and for tags     600 s stress, sequential boots (the evidence run)
#   deep   when asked for   1/2/4 vCPUs x 2 runs, one suite after the other,
#                           the deep set only for what changed (below). M09,
#                           M10 and M11 need inputs that CI does not have:
#                           after large changes there, this is their long run
# deep picks by the files changed since origin/main (committed or not):
#   shim/ arch/ cmd/ scripts/run.sh -> every milestone at deep depth
#   kernel/linux|virtio|net, kernel/m00/m03-7*, user*, tests/ -> M03-M07 at deep
#                                     depth, M00-M02 at quick depth
#   anything else (docs...)           -> quick
# On a machine with 8 or more CPUs quick and gate run M07, M08 and the other suites
# beside each other (LANES=1: one after the other, as deep and full do).
# After a small correction only what it touches: scripts/tier.sh gate m02 m11.
# ARCH=amd64: the same suites on x86-64 (q35, TCG; there is no HVF for it).
. "$(dirname "$0")/common.sh"
tier="${1:-quick}"
quick_env=(CPU_PROFILES=2 RUNS=1 SERIAL=0 HVF_PROFILE=0 STRESS_SECS=30 STRESS_CPUS=2 PAR=${TIER_PAR:-4} BOOTS=2)
gate_env=("${quick_env[@]}")
# gate on this Mac: what programs of Debian, Alpine and Arch do is tried on
# the real CPU, many times faster; emulated (TCG) they run in the x86-64 gate,
# in quick, deep and full, and the kernel's own suites always.
hvf_env=("${gate_env[@]}" ACCEL=hvf CPU=host RNG=1)
hvf=0; [ $ARCH = arm64 ] && [ "$(sysctl -n kern.hv_support 2>/dev/null)" = 1 ] && hvf=1
deep_env=(CPU_PROFILES="1 2 4" RUNS=2 SERIAL=0 HVF_PROFILE=0 STRESS_SECS=60 PAR=${TIER_PAR:-4} BOOTS=3)
full_env=()
dev_env=("${quick_env[@]}" AB_SELF=1 AB_TIMEOUT=60 ACCEL=hvf CPU=host RNG=1)
if [ "$tier" = dev ] && [ $ARCH != arm64 ]; then echo "tier: dev runs on the Mac's own CPU: arm64 only; use quick" >&2; exit 1; fi
if [ "$tier" = dev ] && [ "$(sysctl -n kern.hv_support 2>/dev/null)" != 1 ]; then echo "tier: dev needs Hypervisor.framework (macOS); use quick" >&2; exit 1; fi

depth_for() { # milestone -> quick|gate|deep|full
  case "$tier" in
    dev|quick|gate|full) echo "$tier"; return ;;
  esac
  local changed
  changed=$( { git -C "$ROOT" diff --name-only origin/main 2>/dev/null; git -C "$ROOT" diff --name-only; git -C "$ROOT" ls-files -o --exclude-standard; } | sort -u)
  if echo "$changed" | grep -qE '^(shim/|arch/|cmd/|scripts/run\.sh|scripts/build\.sh|platform/)'; then echo deep; return; fi
  if echo "$changed" | grep -qE '^(kernel/linux/|kernel/m00/m0[34567]|kernel/virtio/|kernel/net/|user/|userland/|tests/|scripts/(linux-ref|feed|mkrootfs|userland|diff-linux|mkcpio|alpine|mkalpine|mkalpinedisk|tar2ext2|mkstage1|debian|mkdebian|m09disk|m09run|m10abi|qmp|screen|debtree)\.|scripts/musl-cc)'; then
    case "$1" in m03|m04|m05|m06|m07|m08|m09|m10|m11|m14) echo deep ;; *) echo quick ;; esac
    return
  fi
  echo quick
}

summary=()
status=0
run() { # milestone
  local m=$1 d env
  d=$(depth_for "$m")
  case "$d" in dev) env=("${dev_env[@]}") ;; quick) env=("${quick_env[@]}") ;; gate) env=("${gate_env[@]}") ;; deep) env=("${deep_env[@]}") ;; full) env=() ;; esac
  [ "$d" = gate ] && [ $hvf = 1 ] && case $m in m07|m09|m10|m11) env=("${hvf_env[@]}") ;; esac
  # (one TCG thread for all vCPUs: a few seconds, and otherwise only CI sees it)
  [ "$m" = m02 ] && [ "$d" != full ] && env+=(SERIAL=1)
  local t0=$SECONDS
  if env ${env[@]+"${env[@]}"} "$ROOT/scripts/test-$m.sh" > "$BUILD/tier-$m.out" 2>&1; then r=PASS; else r=FAIL; status=1; fi
  local total; total=$(grep '^TOTAL' "$BUILD/tier-$m.out" | tail -1 || true)
  summary+=("$(printf '%-4s %-5s %-4s %4ds  %s' "$m" "$d" "$r" $((SECONDS - t0)) "$total")")
  [ $r = PASS ] && return
  # A suite that died without a FAIL line shows its last lines instead (and
  # must not end this script: set -e, pipefail).
  { grep -E '^FAIL' "$BUILD/tier-$m.out" || tail -5 "$BUILD/tier-$m.out"; } | head -5 | sed "s/^/  $m: /"
}

mkdir -p "$BUILD"
# Disks of runs that failed or were stopped are kept for half a day, to look at; the logs stay.
[ ! -d "$ROOT/artifacts/logs" ] || find "$ROOT/artifacts/logs" -type f \( -name '*.img' -o -name 'vars-*.fd' \) -size +1M -mmin +720 -delete
# The reference Linux is started once for each test and disk (refcache.py).
[[ $tier = quick || $tier = gate || $tier = dev ]] && export REF_CACHE="${REF_CACHE:-1}"
t0=$SECONDS
"$ROOT/scripts/build.sh" > "$BUILD/tier-build.out" 2>&1 || { tail -20 "$BUILD/tier-build.out"; exit 1; }
( cd "$ROOT" && make -s host-tests ) > "$BUILD/tier-host.out" 2>&1 || { echo "host tests FAILED (tier-host.out)"; tail -20 "$BUILD/tier-host.out"; exit 1; }
if [ $# -gt 1 ]; then # just these suites, one after the other
  shift
  for m; do run "$m"; done
  echo "tier=$tier arch=$ARCH only: $*  ($((SECONDS - t0)) s total)"; printf '%s\n' "${summary[@]}"; exit $status
fi
lanes=1; [[ $tier = quick || $tier = gate || $tier = dev ]] && [ "$(getconf _NPROCESSORS_ONLN)" -ge 8 ] && lanes=3
if [ "${LANES:-$lanes}" -gt 1 ]; then
  # All suites share these places (gatelib.sh, slot): more machines than CPUs
  # make nothing faster, and tests of time and sound fail.
  SLOTDIR=$(mktemp -d "${TMPDIR:-/tmp}/ckslots.XXXXXX"); export SLOTDIR SLOTS="${SLOTS:-$(( $(getconf _NPROCESSORS_ONLN) / 2 ))}"
  trap 'rm -rf "${SLOTDIR:?}"' EXIT
  # The two longest suites beside the others: the same suites and depths.
  lane="$BUILD/tier-lane"
  aside="m07 m08 m09 m10 m11 m14"; [ $tier = dev ] && aside="m02 $aside" # (its stress test is 30 s)
  [ $ARCH = arm64 ] && aside=${aside/ m14/} # (there it is the sound, which wants a quiet machine: last)
  for m in $aside; do rm -f "$lane-$m"; done
  for m in $aside; do ( run $m; printf '%s\n' "${summary[@]}" > "$lane-$m"; exit $status ) & lanepids="${lanepids:-} $!"; done
  for m in m00 m01 m02 m03 m04 m05 m06; do [[ " $aside " = *" $m "* ]] || run $m; done
  for p in $lanepids; do wait $p || status=1; done
  for m in $aside; do summary+=("$(cat "$lane-$m" 2>/dev/null || echo "$m  did not finish")"); [ -f "$lane-$m" ] || status=1; done
  [[ " $aside " = *" m14 "* ]] || run m14
  # Sound, quotas of CPU time and limits of time fail on a busy machine. Once
  # more, alone; what failed first stays in the summary and in its own file.
  if [ $tier = gate ] && [ $status != 0 ]; then
    again=$(printf '%s\n' "${summary[@]}" | awk '$3 == "FAIL" {print $1}'); status=0
    printf '%s\n' "${summary[@]}" | grep -q 'did not finish' && status=1
    for m in $again; do cp "$BUILD/tier-$m.out" "$BUILD/tier-$m-first.out"; run $m; summary[$((${#summary[@]} - 1))]+="  (second run, alone)"; done
  fi
else
  for m in m00 m01 m02 m03 m04 m05 m06 m07 m08 m09 m10 m11 m14; do run $m; done
fi
echo "tier=$tier arch=$ARCH  ($((SECONDS - t0)) s total)"
printf '%s\n' "${summary[@]}"
exit $status
