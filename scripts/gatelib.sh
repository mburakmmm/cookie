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

# spawn CMD...: run CMD, in the background when PAR > 1 (at most PAR at once).
spawn() {
  if [ "$PAR" -le 1 ]; then "$@"; return; fi
  while [ ${#_jobs[@]} -ge "$PAR" ]; do
    wait "${_jobs[0]}" 2>/dev/null || true
    _jobs=(${_jobs[@]+"${_jobs[@]:1}"})
  done
  "$@" &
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
  if [ "$(getconf _NPROCESSORS_ONLN)" -ge 8 ] && [ "$PAR" -gt 1 ]; then "$@" & _aside+=($!); else "$@"; fi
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
