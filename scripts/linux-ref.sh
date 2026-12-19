#!/usr/bin/env bash
# Run the M03 user test programs on a real Linux 6.12 (Debian trixie
# linux-image-6.12.107+deb13-cloud-arm64-unsigned, sha256 pinned below) on
# the same QEMU virt profile, as the differential reference. Output:
# artifacts/linux-ref/<stamp>.log. The kernel package is downloaded once
# into build/ (not committed).
. "$(dirname "$0")/common.sh"
deb_url="https://deb.debian.org/debian/pool/main/l/linux/linux-image-6.12.107+deb13-cloud-arm64-unsigned_6.12.107-1_arm64.deb"
deb_sha="26e8cba299e701c5e7d0d35ffabf83cf8e315e594a834a3b8832e03a0f9787cf"
ref="$BUILD/linux-ref"; mkdir -p "$ref"
if [ ! -f "$ref/Image" ]; then
  curl -sSfL -o "$ref/k.deb" "$deb_url"
  echo "$deb_sha  $ref/k.deb" | shasum -a 256 -c - >/dev/null || { echo "linux-ref: kernel package hash mismatch" >&2; exit 1; }
  ( cd "$ref" && ar x k.deb data.tar.xz && tar -xf data.tar.xz ./boot && cp boot/vmlinuz-* Image && rm -rf boot data.tar.xz )
fi
initrd="$ref/initramfs.cpio"
rdinit=/init
if [ "${1:-}" = m04 ]; then
  initrd="$ROOT/kernel/m00/initramfs/initramfs.cpio" # the M04 userland, unchanged
elif [ "${1:-}" = m05 ]; then
  initrd="$ROOT/kernel/m00/initramfs/m05.cpio" rdinit=/sbin/init # BusyBox init as PID 1
else
python3 -I "$ROOT/scripts/mkcpio.py" "$ref/initramfs.cpio" \
  /init="$ROOT/kernel/m00/userbin/refinit.elf" /hello="$ROOT/kernel/m00/userbin/hello.elf" \
  /l1="$ROOT/kernel/m00/userbin/l1.elf" /sig="$ROOT/kernel/m00/userbin/sig.elf" \
  /proc="$ROOT/kernel/m00/userbin/proc.elf" /evil="$ROOT/kernel/m00/userbin/evil.elf" \
  /victim="$ROOT/kernel/m00/userbin/victim.elf" /gohello="$ROOT/kernel/m00/userbin/gohello.elf"
fi
out="$ROOT/artifacts/linux-ref"; mkdir -p "$out"
log="$out/${1:-m03}-$(date -u +%Y%m%dT%H%M%SZ).log"
qargs=( -M "${MACHINE:-$QEMU_MACHINE}" -cpu "${CPU:-$QEMU_CPU}" -accel tcg -m 1G -smp "${SMP:-2}" -nographic -monitor none
  -serial stdio -no-reboot -kernel "$ref/Image" -initrd "$initrd" -append "console=ttyAMA0 rdinit=$rdinit quiet" )
if [ -n "${FEED:-}" ]; then
  rm -f "$log.fifo"; mkfifo "$log.fifo"; : > "$log"
  python3 -I "$ROOT/scripts/feed.py" "$log.fifo" "$log" "$FEED" & feeder=$!
  "$QEMU" "${qargs[@]}" < "$log.fifo" > "$log" 2>&1 || true
  kill $feeder 2>/dev/null || true; wait $feeder 2>/dev/null || true; rm -f "$log.fifo"
else
  "$QEMU" "${qargs[@]}" </dev/null > "$log" 2>&1 || true
fi
grep -q '^== END' "$log" || { echo "linux-ref: run did not complete ($log)" >&2; exit 1; }
echo "$log"
