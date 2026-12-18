#!/usr/bin/env bash
# Boot the M00 image on QEMU virt (TCG). Extra args are passed as kernel bootargs.
# Env: TIMEOUT (seconds, default 120), LOG (raw serial log path), SMP, ACCEL,
#      MACHINE (-M override), CPU (-cpu override), RNG=1 (virtio-rng device), QEMU_ARGS,
#      MEM (guest RAM), INPUT (file fed to the serial console after INPUT_DELAY s).
. "$(dirname "$0")/common.sh"
img="${IMG:-$BUILD/cookie-m00.img}"
timeout_s="${TIMEOUT:-120}"
log="${LOG:-$BUILD/last-run.log}"
args=( -M "${MACHINE:-$QEMU_MACHINE}" -cpu "${CPU:-$QEMU_CPU}" -accel "${ACCEL:-$QEMU_ACCEL}" -m "${MEM:-$QEMU_MEM}" -smp "${SMP:-$QEMU_SMP}"
       -nographic -monitor none -serial stdio -no-reboot -kernel "$img" )
[ "${RNG:-0}" = 1 ] && args+=( -device virtio-rng-device -global virtio-mmio.force-legacy=false )
# shellcheck disable=SC2206
[ -n "${QEMU_ARGS:-}" ] && args+=( $QEMU_ARGS )
[ $# -gt 0 ] && args+=( -append "$*" )
# Portable timeout (macOS has no coreutils timeout by default).
if [ -n "${INPUT:-}" ]; then
  "$QEMU" "${args[@]}" < <(sleep "${INPUT_DELAY:-2}"; cat "$INPUT"; sleep "$timeout_s") >"$log.tmp" 2>&1 &
else
  "$QEMU" "${args[@]}" </dev/null >"$log.tmp" 2>&1 &
fi
pid=$!
( sleep "$timeout_s"; kill -TERM $pid 2>/dev/null ) & watchdog=$!
rc=0; wait $pid || rc=$?
kill $watchdog 2>/dev/null || true; wait $watchdog 2>/dev/null || true
mv "$log.tmp" "$log"
cat "$log"
exit $rc
