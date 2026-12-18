#!/usr/bin/env bash
# Boot the M00 image on QEMU virt (TCG). Extra args are passed as kernel bootargs.
# Env: TIMEOUT (seconds, default 120), LOG (raw serial log path), SMP, ACCEL.
. "$(dirname "$0")/common.sh"
img="${IMG:-$BUILD/cookie-m00.img}"
timeout_s="${TIMEOUT:-120}"
log="${LOG:-$BUILD/last-run.log}"
args=( -M "$QEMU_MACHINE" -cpu "$QEMU_CPU" -accel "${ACCEL:-$QEMU_ACCEL}" -m "$QEMU_MEM" -smp "${SMP:-$QEMU_SMP}"
       -nographic -monitor none -serial stdio -no-reboot -kernel "$img" )
[ $# -gt 0 ] && args+=( -append "$*" )
# Portable timeout (macOS has no coreutils timeout by default).
"$QEMU" "${args[@]}" </dev/null >"$log.tmp" 2>&1 &
pid=$!
( sleep "$timeout_s"; kill -TERM $pid 2>/dev/null ) & watchdog=$!
rc=0; wait $pid || rc=$?
kill $watchdog 2>/dev/null || true; wait $watchdog 2>/dev/null || true
mv "$log.tmp" "$log"
cat "$log"
exit $rc
