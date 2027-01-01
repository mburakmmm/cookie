#!/usr/bin/env bash
# The disk of the Flatpak trial (M11.5): the Arch disk (scripts/mkarch.sh), the
# distribution's flatpak and weston from locked packages (tests/m11/flatpak),
# and one application with its runtime from Flathub, for a user. All of it test
# input only. Prepared under the reference Linux 6.12. What came from Flathub
# is written into $BUILD/flatpak/flathub.txt with its commit.
# APP: one, or more with commas; APP=none: without an application; its other uses need no more.
# mkflatpak.sh run - DISK: runs /run.sh of DISK as the user of that machine, with /mnt/o as DISK; its output is /log there.
# mkflatpak.sh [other ARCH DISK]: Flathub's part for a disk of ARCH (aarch64, x86_64).
. "$(dirname "$0")/common.sh"
E2="${E2FSPROGS:-/opt/homebrew/opt/e2fsprogs/sbin}"
APP="${APP:-org.gnome.Calculator}"
d="$BUILD/flatpak"; mkdir -p "$d/pk"; img="$d/flatpak.img" disk="${3:-$d/flatpak.img}"; more=() say=""
if [ "${1:-}" = other ]; then more=(-drive "file=$3,if=none,format=raw,id=d2,cache=writeback"); say="other=$2"
elif [ "${1:-}" = run ]; then # (on a copy of the disk: nothing of it is kept)
  cp -c "$img" "$d/run.img" 2>/dev/null || cp "$img" "$d/run.img"; img="$d/run.img"; trap 'rm -f "$d/run.img"' EXIT; more=(-drive "file=$3,if=none,format=raw,id=d2,cache=writeback"); say="other=run"
else
  SET=flatpak python3 -I "$ROOT/scripts/arch.py" fetch "$d/pk" > "$d/list"
  cp -c "$BUILD/arch/arch.img" "$d/new.img" 2>/dev/null || cp "$BUILD/arch/arch.img" "$d/new.img"
  truncate -s "${SIZE:-6G}" "$d/new.img"; "$E2/e2fsck" -fp "$d/new.img" > /dev/null || true; "$E2/resize2fs" "$d/new.img" > "$d/resize.log" 2>&1
  rm -f "$d/pk.img"; "$E2/mke2fs" -q -F -t ext4 -d "$d/pk" "$d/pk.img" 400M
  img="$d/new.img" more=(-drive "file=$d/pk.img,if=none,format=raw,readonly=on,id=d2")
fi
"$E2/debugfs" -w -R "rm /prepare" "$img" > /dev/null 2>&1 || true
printf 'write %s /prepare\nsif /prepare mode 0100755\n' "$ROOT/tests/m11/flatpak/install" | "$E2/debugfs" -w -f - "$img" > /dev/null 2>&1
S=$("$ROOT/scripts/userland.sh" | tail -1); m="$BUILD/linux-ref/mods"; mods=()
for f in "$m"/*.ko; do mods+=("/mods/${f##*/}=$f"); done
python3 -I "$ROOT/scripts/mkcpio.py" "$d/prepare.cpio" /init="$ROOT/tests/m11/arch/initramfs" /bin/busybox="$S/bin/busybox.static" "${mods[@]}"
accel=$QEMU_ACCEL cpu=$QEMU_CPU bus=(-global virtio-mmio.force-legacy=false) dev=device
[ $ARCH = amd64 ] && bus=() dev=pci
[ $ARCH = arm64 ] && [ "$(sysctl -n kern.hv_support 2>/dev/null)" = 1 ] && accel=hvf cpu=host
# (virtio-mmio: the last one given is the first the guest finds; PCI: the first)
if [ $ARCH = amd64 ]; then set -- d0 d2; else set -- d2 d0; fi
"$QEMU" -M "$QEMU_MACHINE" -cpu "$cpu" -accel "$accel" -m 2G -smp 4 -nographic -monitor none -serial stdio -no-reboot \
  -kernel "$BUILD/linux-ref/Image" -initrd "$d/prepare.cpio" -append "console=$CONSOLE rdinit=/init quiet panic=-1 go=/prepare app=$APP $say " ${bus[@]+"${bus[@]}"} \
  "${more[@]}" -drive "file=$img,if=none,format=raw,id=d0,cache=writeback" -device virtio-blk-$dev,drive=$1 -device virtio-blk-$dev,drive=$2 \
  -device virtio-rng-$dev -netdev user,id=n0 -device virtio-net-$dev,netdev=n0 < /dev/null > "$d/prepare.log" 2>&1 || true
# What came over the network, also of a run that failed: one line for each.
echo "$(date -u +%Y-%m-%dT%H:%MZ) $(tr -d '\r' < "$d/prepare.log" | sed -n 's/^== RECEIVED //p' | tail -1) $APP ${say:-own}" >> "$d/received.txt"
grep -q '^== PREPARED' "$d/prepare.log" && ! grep -q 'FLATPAK FAILED' "$d/prepare.log" || { tail -25 "$d/prepare.log" >&2; exit 1; }
[ -n "$say" ] || { "$E2/debugfs" -w -R "rm /prepare" "$img" > /dev/null 2>&1; rm -f "$d/pk.img"; mv "$img" "$d/flatpak.img"; }
rm -f "$d/prepare.cpio" "$d/run.img"
"$E2/e2fsck" -fy "$disk" > "$d/fsck.log" 2>&1 || [ $? = 1 ] # (what a program held open to the end)
[ "$say" != other=run ] || exit 0
tr -d '\r' < "$d/prepare.log" | grep -E '^(org|io|com|app|runtime)[./]' | tee "$d/flathub.txt" || [ "$APP" = none ]
