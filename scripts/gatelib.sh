# Shared by the gate scripts (sourced after common.sh): test tiers and a
# small parallel runner for independent boots.
#
# Tier knobs (defaults are the full milestone gate):
#   CPU_PROFILES  vCPU counts to run           (default "1 2 4")
#   RUNS          repeats per CPU profile      (per-script default)
#   SERIAL        serialised-TCG profile 0/1   (default 1)
#   HVF_PROFILE   HVF secondary profile 0/1    (default 1)
#   STRESS_SECS   M02 stress length            (default 600)
#   PAR           concurrent boots             (default 1: sequential)
# The tiers are set by the Makefile (make quick / gate / full).
CPU_PROFILES="${CPU_PROFILES:-1 2 4}"
SERIAL="${SERIAL:-1}"
HVF_PROFILE="${HVF_PROFILE:-1}"
PAR="${PAR:-1}"
_jobs=()
_later=()

trap swept EXIT # (common.sh)

# slot CMD...: run CMD when one of the SLOTS places of all suites together is
# free (tier.sh makes the directory SLOTDIR; without it, at once). So many
# suites beside each other do not start more machines than there are CPUs for.
slot() {
  [ -n "${SLOTDIR:-}" ] || { "$@"; return; }
  local i rc=0
  while :; do
    for ((i = 1; i <= ${SLOTS:-5}; i++)); do mkdir "$SLOTDIR/$i" 2>/dev/null && break 2; done
    sleep 0.3
  done
  "$@" || rc=$?
  rmdir "$SLOTDIR/$i"
  return $rc
}

# spawn CMD...: run CMD, in the background when PAR > 1 (at most PAR at once;
# the next one starts when any of them is done).
spawn() {
  if [ "$PAR" -le 1 ]; then "$@"; return; fi
  local p left
  while [ ${#_jobs[@]} -ge "$PAR" ]; do # (bash 3.2 has no wait -n)
    left=()
    for p in "${_jobs[@]}"; do if kill -0 "$p" 2>/dev/null; then left+=("$p"); else wait "$p" 2>/dev/null || true; fi; done
    _jobs=(${left[@]+"${left[@]}"})
    [ ${#_jobs[@]} -lt "$PAR" ] || sleep 0.2
  done
  slot "$@" &
  _jobs+=($!)
}

# later CMD...: run CMD now (sequential) or after settle (parallel), in order.
later() {
  if [ "$PAR" -le 1 ]; then "$@"; return; fi
  _later+=("$(printf '%q ' "$@")")
}

# settle: wait for every spawned boot, then run the deferred checks.
settle() {
  local p c
  for p in ${_jobs[@]+"${_jobs[@]}"}; do wait "$p" 2>/dev/null || true; done
  _jobs=()
  for c in ${_later[@]+"${_later[@]}"}; do eval "$c"; done
  _later=()
}

# aside CMD...: run CMD beside what follows on a machine with 8 or more CPUs,
# and at once, one after the other, on a smaller one (CI). Its result goes to
# files; together: wait for all of them.
_aside=()
aside() {
  if [ "$(getconf _NPROCESSORS_ONLN)" -ge 8 ] && [ "$PAR" -gt 1 ]; then slot "$@" & _aside+=($!); else "$@"; fi
}
together() {
  local p
  for p in ${_aside[@]+"${_aside[@]}"}; do wait "$p" 2>/dev/null || true; done
  _aside=()
}

hvf_available() {
  [ $ARCH = arm64 ] && [ "$HVF_PROFILE" = 1 ] && [ "$(uname -s)" = Darwin ] && sysctl -n kern.hv_support 2>/dev/null | grep -q 1
}

# tier_note: record the tier in the run's env file.
tier_note() {
  echo "tier: CPU_PROFILES='$CPU_PROFILES' RUNS='${RUNS:-default}' SERIAL=$SERIAL HVF_PROFILE=$HVF_PROFILE STRESS_SECS=${STRESS_SECS:-600} PAR=$PAR" >> "$1"
}
