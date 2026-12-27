#!/usr/bin/env bash
# Boot the M00 image on QEMU virt, with ARCH=amd64 on q35 (TCG). Extra args are passed as kernel bootargs.
# Env: TIMEOUT (seconds, default 120), LOG (raw serial log path), SMP, ACCEL,
#      MACHINE (-M override), CPU (-cpu override), RNG=1 (virtio-rng device), QEMU_ARGS,
#      MEM (guest RAM), INPUT (file fed to the serial console INPUT_DELAY s after the
#      start or, with INPUT_AFTER="<text>", once the console shows <text>),
#      DISK (raw image: virtio-blk), NET=1 (virtio-net on QEMU user networking;
#      NETFWD extra ",guestfwd=..." / ",hostfwd=..." options).
#      EFI=1: boot through UEFI firmware (EDK2, the image as an EFI
#      application; acpi=off so the firmware hands over the FDT). With the
#      image as -kernel the firmware loads it itself and passes the boot
#      arguments as LoadOptions; EFI_VARS=<file> gives a persistent
#      variable store (pflash), EFI_NOKERNEL=1 boots from the disk's ESP
#      by the firmware's boot entries instead. REBOOT=1: a guest
#      reset restarts the machine (the firmware boots again) instead of
#      ending QEMU.
#      BUS=pci: the virtio devices on PCI instead of virtio-mmio.
#      CUT="<text>:<seconds>": power cut: QEMU is killed that long after the
#      console shows <text> (exit status 137).
#      FREEZE="<text>": the machine hangs when the console shows <text>:
#      every CPU loops with interrupts masked (scripts/freeze.py).
. "$(dirname "$0")/common.sh"
img="${IMG:-$BUILD/cookie-m00.img}"
timeout_s="${TIMEOUT:-120}"
log="${LOG:-$BUILD/last-run.log}"
machine="${MACHINE:-$QEMU_MACHINE}"
if [ $ARCH = amd64 ]; then EFI=1 BUS=pci # there is no other way to boot, and no other bus
elif [ "${EFI:-0}" = 1 ]; then machine="$machine,acpi=off"; fi
# (a suite on HVF, make dev: what asks for TCG still gets TCG's CPU)
case "${ACCEL:-$QEMU_ACCEL}" in tcg*) [ "${CPU:-}" = host ] && CPU=$QEMU_CPU ;; esac
args=( -M "$machine" -cpu "${CPU:-$QEMU_CPU}" -accel "${ACCEL:-$QEMU_ACCEL}" -m "${MEM:-$QEMU_MEM}" -smp "${SMP:-$QEMU_SMP}"
       -nographic -monitor none -serial stdio )
[ "${REBOOT:-0}" = 1 ] || args+=( -no-reboot )
[ "${EFI_NOKERNEL:-0}" = 1 ] || args+=( -kernel "$img" )
if [ "${EFI:-0}" = 1 ]; then
  edk2="$(edk2_code)"
  if [ -n "${EFI_VARS:-}" ]; then
    args+=( -drive "if=pflash,format=raw,readonly=on,file=$edk2" -drive "if=pflash,format=raw,file=$EFI_VARS" )
  elif [ $ARCH = amd64 ]; then
    args+=( -drive "if=pflash,format=raw,readonly=on,file=$edk2" )
  else
    args+=( -bios "$edk2" )
  fi
fi
[ "${NET:-0}" = 1 ] || args+=( -nic none ) # else QEMU adds a card of its own (virtio-net on PCI)
[ "${RNG:-0}" = 1 ] && args+=( -device virtio-rng-device )
[ -n "${DISK:-}" ] && args+=( -drive "file=$DISK,if=none,format=raw,id=d0,cache=writeback" -device virtio-blk-device,drive=d0 )
[ "${NET:-0}" = 1 ] && args+=( -netdev "user,id=n0,net=10.0.2.0/24,restrict=on${NETFWD:-}" -device virtio-net-device,netdev=n0,mac=52:54:00:12:34:56 )
[ $ARCH = amd64 ] || args+=( -global virtio-mmio.force-legacy=false ) # modern (v2) transport for every virtio device
# shellcheck disable=SC2206
[ -n "${QEMU_ARGS:-}" ] && args+=( $QEMU_ARGS )
if [ $ARCH = amd64 ]; then # on virtio-mmio the last disk is vda, on PCI the first: turn them round
  blk=(); for i in "${!args[@]}"; do [[ ${args[i]} = virtio-blk-* ]] && blk+=( $i ); done
  for ((i = 0, j = ${#blk[@]} - 1; i < j; i++, j--)); do t=${args[blk[i]]}; args[blk[i]]=${args[blk[j]]}; args[blk[j]]=$t; done
fi
[ "${BUS:-mmio}" = pci ] && for i in "${!args[@]}"; do [[ ${args[i]} = virtio-*-device* ]] && args[i]=${args[i]/-device/-pci}; done
# (an image the firmware starts without arguments is an installed system's)
[ $ARCH = amd64 ] && [ $# = 0 ] && [ "${EFI_NOKERNEL:-0}" = 0 ] && set -- smoke
[ $# -gt 0 ] && args+=( -append "$*" )
if [ -n "${FREEZE:-}" ]; then # (a short path: the limit for sockets is 104 bytes)
  gdbdir=$(mktemp -d /tmp/cookie-gdb.XXXXXX); args+=( -gdb "unix:$gdbdir/s,server=on,wait=off" )
fi
# Portable timeout (macOS has no coreutils timeout by default).
feeder=""
if [ -n "${FEED:-}" ]; then
  # Interactive input in step with the guest (scripts/feed.py).
  rm -f "$log.fifo" "$log.tmp"; mkfifo "$log.fifo"; : > "$log.tmp"
  python3 -I "$(dirname "$0")/feed.py" "$log.fifo" "$log.tmp" "$FEED" & feeder=$!
  "$QEMU" "${args[@]}" < "$log.fifo" >"$log.tmp" 2>&1 &
elif [ -n "${INPUT:-}" ]; then
  "$QEMU" "${args[@]}" < <(
    if [ -n "${INPUT_AFTER:-}" ]; then # (firmware still running would take the input for itself)
      for ((i = 0; i < timeout_s * 5; i++)); do grep -aqsF "$INPUT_AFTER" "$log.tmp" && break; sleep 0.2; done
    else sleep "${INPUT_DELAY:-2}"; fi
    cat "$INPUT"; sleep "$timeout_s") >"$log.tmp" 2>&1 &
else
  "$QEMU" "${args[@]}" </dev/null >"$log.tmp" 2>&1 &
fi
pid=$!
# QEMU exits with status 0 on SIGTERM, so the watchdog leaves a marker and
# a timed-out run always reports status 124 (as coreutils timeout).
rm -f "$log.timeout"
# (A QEMU that hangs itself does not answer SIGTERM.)
( sleep "$timeout_s"; touch "$log.timeout"; kill -TERM $pid 2>/dev/null; sleep 10; kill -KILL $pid 2>/dev/null ) & watchdog=$!
freezer=""
if [ -n "${FREEZE:-}" ]; then
  python3 -I "$(dirname "$0")/freeze.py" "$gdbdir/s" "$log.tmp" "$FREEZE" $pid > "$log.freeze" 2>&1 & freezer=$!
fi
cutter=""
if [ -n "${CUT:-}" ]; then
  ( while kill -0 $pid 2>/dev/null; do
      if grep -qaF -- "${CUT%:*}" "$log.tmp"; then sleep "${CUT##*:}"; kill -KILL $pid 2>/dev/null; break; fi
      sleep 0.05
    done ) & cutter=$!
fi
rc=0; wait $pid || rc=$?
[ -n "$cutter" ] && { kill "$cutter" 2>/dev/null || true; wait "$cutter" 2>/dev/null || true; }
[ -n "$freezer" ] && { kill "$freezer" 2>/dev/null || true; wait "$freezer" 2>/dev/null || true; rm -rf "${gdbdir:?}"; }
kill $watchdog 2>/dev/null || true; wait $watchdog 2>/dev/null || true
[ -n "$feeder" ] && { kill "$feeder" 2>/dev/null || true; wait "$feeder" 2>/dev/null || true; rm -f "$log.fifo"; }
if [ -f "$log.timeout" ]; then rc=124; echo "[run.sh] TIMEOUT after ${timeout_s}s" >> "$log.tmp"; rm -f "$log.timeout"; fi
mv "$log.tmp" "$log"
cat "$log"
exit $rc
