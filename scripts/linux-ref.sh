#!/usr/bin/env bash
# Run the M03 user test programs on a real Linux 6.12 (Debian trixie
# linux-image-6.12.107+deb13-cloud-arm64-unsigned, sha256 pinned below) on
# the same QEMU virt profile, as the differential reference. Output:
# artifacts/linux-ref/<stamp>.log. The kernel package is downloaded once
# into build/ (not committed).
. "$(dirname "$0")/common.sh"
deb_url="https://deb.debian.org/debian/pool/main/l/linux/linux-image-6.12.107+deb13-cloud-arm64-unsigned_6.12.107-1_arm64.deb"
deb_sha="26e8cba299e701c5e7d0d35ffabf83cf8e315e594a834a3b8832e03a0f9787cf"
console=ttyAMA0 mmio=drivers/virtio/virtio_mmio
if [ $ARCH = amd64 ]; then
  deb_url="${deb_url//arm64/amd64}" console=ttyS0 mmio=""
  deb_sha="e7124608fd6bbfa1ab73149dc67ecc82d098597d75cf1e540291d8ca71140fe0"
fi
ref="$BUILD/linux-ref"; mkdir -p "$ref"
if [ ! -f "$ref/Image" ]; then
  curl -sSfL -o "$ref/k.deb" "$deb_url"
  echo "$deb_sha  $ref/k.deb" | shasum -a 256 -c - >/dev/null || { echo "linux-ref: kernel package hash mismatch" >&2; exit 1; }
  ( cd "$ref" && ar x k.deb data.tar.xz && tar -xf data.tar.xz ./boot && cp boot/vmlinuz-* Image && rm -rf boot data.tar.xz )
fi
initrd="$ref/initramfs.cpio"
rdinit=/init
if [ "${1:-}" = m04 ]; then
  initrd="$PAYLOAD/initramfs/initramfs.cpio" # the M04 userland, unchanged
elif [ "${1:-}" = m05 ]; then
  initrd="$PAYLOAD/initramfs/m05.cpio" rdinit=/sbin/init # BusyBox init as PID 1
elif [ "${1:-}" = m06 ] || [ "${1:-}" = m07 ] || [ "${1:-}" = modules ]; then
  # The M06 rootfs plus the reference kernel's virtio modules (a second cpio
  # archive; Linux unpacks concatenated archives). Only rcS on Linux loads them.
  mods="$ref/mods"; mkdir -p "$mods"
  # (several of these may run at once: the modules are unpacked by one, the
  # archives below appear under their names when they are complete)
  until mkdir "$ref/lock" 2>/dev/null; do sleep 0.2; [ -z "$(find "$ref/lock" -maxdepth 0 -mmin +2 2>/dev/null)" ] || rmdir "$ref/lock" 2>/dev/null || true; done
  if [ ! -f "$mods/virtio_blk.ko" ]; then
    ( cd "$ref" && ar x k.deb data.tar.xz && for m in $mmio drivers/block/virtio_blk drivers/net/virtio_net drivers/net/net_failover net/core/failover; do
        tar -xOf data.tar.xz "./usr/lib/modules/6.12.107+deb13-cloud-$ARCH/kernel/$m.ko.xz" | xz -dc > "$mods/$(basename $m).ko"; done; rm -f data.tar.xz )
  fi
  [ "$1" = modules ] && { rmdir "$ref/lock"; exit 0; } # just the kernel and its modules
  margs=(); for m in "$mods"/*.ko; do margs+=( "/lib/modules/linux/$(basename "$m")=$m" ); done
  python3 -I "$ROOT/scripts/mkcpio.py" "$ref/mods.cpio.$$" "${margs[@]}"
  cat "$PAYLOAD/initramfs/$1.cpio" "$ref/mods.cpio.$$" > "$ref/$1-ref.cpio.$$"; mv "$ref/$1-ref.cpio.$$" "$ref/$1-ref.cpio"; rm -f "$ref/mods.cpio.$$"
  rmdir "$ref/lock"
  initrd="$ref/$1-ref.cpio" rdinit=/sbin/init
  [ "$1" = m07 ] && rdinit=/init
else
python3 -I "$ROOT/scripts/mkcpio.py" "$ref/initramfs.cpio" \
  /init="$PAYLOAD/userbin/refinit.elf" /hello="$PAYLOAD/userbin/hello.elf" \
  /l1="$PAYLOAD/userbin/l1.elf" /sig="$PAYLOAD/userbin/sig.elf" \
  /proc="$PAYLOAD/userbin/proc.elf" /evil="$PAYLOAD/userbin/evil.elf" \
  /victim="$PAYLOAD/userbin/victim.elf" /gohello="$PAYLOAD/userbin/gohello.elf"
fi
out="$ROOT/artifacts/linux-ref"; mkdir -p "$out"
log="$out/${1:-m03}-$(date -u +%Y%m%dT%H%M%SZ)-$$.log"
qargs=( -M "${MACHINE:-$QEMU_MACHINE}" -cpu "${CPU:-$QEMU_CPU}" -accel "${ACCEL:-tcg}" -m "${MEM:-1G}" -smp "${SMP:-2}" -nographic -monitor none
  -serial stdio -no-reboot -kernel "$ref/Image" -initrd "$initrd" -append "console=$console rdinit=$rdinit quiet panic=-1"
)
dev=pci; [ $ARCH = arm64 ] && { dev=device; qargs+=( -global virtio-mmio.force-legacy=false ); }
[ -n "${DISK:-}" ] && qargs+=( -drive "file=$DISK,if=none,format=raw,id=d0,cache=writeback" -device virtio-blk-$dev,drive=d0 )
[ "${NET:-0}" = 1 ] && qargs+=( -netdev "user,id=n0,net=10.0.2.0/24,restrict=on${NETFWD:-}" -device virtio-net-$dev,netdev=n0,mac=52:54:00:12:34:56 )
boot() {
  if [ -n "${FEED:-}" ]; then
    rm -f "$log.fifo"; mkfifo "$log.fifo"; : > "$log"
    python3 -I "$ROOT/scripts/feed.py" "$log.fifo" "$log" "$FEED" & feeder=$!
    "$QEMU" "${qargs[@]}" < "$log.fifo" > "$log" 2>&1 || true
    kill $feeder 2>/dev/null || true; wait $feeder 2>/dev/null || true; rm -f "$log.fifo"
  else
    "$QEMU" "${qargs[@]}" </dev/null > "$log" 2>&1 || true
  fi
}
boot
# Linux itself now and then panics at its boot in QEMU's emulation of x86-64.
# That says nothing about Cookie: once more, on a disk as it was, and say so.
if grep -aq 'Kernel panic - not syncing' "$log" && ! grep -aq '^== ' "$log"; then
  mv "$log" "$log.panic"; echo "linux-ref: Linux panicked at its boot ($log.panic); again" >&2; boot
fi
grep -q '^== END' "$log" || { echo "linux-ref: run did not complete ($log)" >&2; exit 1; }
echo "$log"
