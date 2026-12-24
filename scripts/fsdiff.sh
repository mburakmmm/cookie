#!/usr/bin/env bash
# M08 differential of vfat and efivarfs: tests/m08/fsdiff on Cookie and on
# the reference Linux 6.12, both under the same UEFI firmware. The FAT
# volume is made by newfs_msdos; each kernel then reads the volume the
# other wrote, and fsck_msdos checks both. Usage: fsdiff.sh OUTDIR (needs
# scripts/build.sh). Exit status 0: no difference.
. "$(dirname "$0")/common.sh"
export LC_ALL=C # the logs hold bytes that are not UTF-8
out="${1:?usage: fsdiff.sh OUTDIR}"; mkdir -p "$out"
ref="$BUILD/linux-ref"; rel=6.12.107+deb13-cloud-arm64
[ -f "$ref/Image" ] || "$ROOT/scripts/linux-ref.sh" m03 >/dev/null
mods="$ref/mods-m08"
if [ ! -f "$mods/efivarfs.ko" ]; then
  mkdir -p "$mods"
  ar p "$ref/k.deb" data.tar.xz > "$ref/m08-data.tar.xz"
  for m in drivers/virtio/virtio_mmio drivers/block/virtio_blk fs/fat/fat fs/fat/vfat fs/nls/nls_cp437 fs/nls/nls_ascii fs/efivarfs/efivarfs; do
    tar -xOf "$ref/m08-data.tar.xz" "./usr/lib/modules/$rel/kernel/$m.ko.xz" | xz -dc > "$mods/$(basename $m).ko"
  done
  rm -f "${ref:?}/m08-data.tar.xz"
fi
rootd="$BUILD/m07/root.d"
margs=( "/init=$ROOT/tests/m08/fsdiff" "/bin/busybox=$rootd/bin/busybox" "/bin/sh=$rootd/bin/busybox" "/lib/ld-musl-aarch64.so.1=$rootd/lib/ld-musl-aarch64.so.1" )
for m in "$mods"/*.ko; do margs+=( "/mods/$(basename "$m")=$m" ); done
python3 -I "$ROOT/scripts/mkcpio.py" "$out/linux.cpio" "${margs[@]}"
python3 -I -c 'import sys; open(sys.argv[1], "wb").truncate(256 << 20)' "$out/fat-cookie.img"
/sbin/newfs_msdos -F 32 -c 4 -S 512 -h 16 -u 63 -o 0 -s $((256*2048)) -I 0x12345678 -v COOKIE "$out/fat-cookie.img" >/dev/null 2>&1
cp "$out/fat-cookie.img" "$out/fat-linux.img"
E2="${E2FSPROGS:-/opt/homebrew/opt/e2fsprogs/sbin}"
FSTYPE=ext4 "$ROOT/scripts/mkalpinedisk.sh" "$out/root.img" >/dev/null
printf 'write %s /cookie/fsdiff\nsif /cookie/fsdiff mode 0100755\n' "$ROOT/tests/m08/fsdiff" > "$out/debugfs.cmd"
"$E2/debugfs" -w -f "$out/debugfs.cmd" "$out/root.img" > "$out/debugfs.log" 2>&1
code="${EDK2_CODE:-$(dirname "$(command -v "$QEMU")")/../share/qemu/edk2-aarch64-code.fd}"
vars="${EDK2_VARS:-$(dirname "$(command -v "$QEMU")")/../share/qemu/edk2-aarch64-vars.fd}"
linux() { # phase fat-image
  LOG="$out/linux-$1.log" IMG="$ref/Image" EFI=1 EDK2_CODE="$code" EFI_VARS="$out/vars-linux.fd" SMP=2 TIMEOUT=300 \
    QEMU_ARGS="-initrd $out/linux.cpio -drive file=$2,if=none,format=raw,id=f0 -device virtio-blk-device,drive=f0" \
    "$ROOT/scripts/run.sh" console=ttyAMA0 rdinit=/init quiet phase="$1" >/dev/null 2>&1 || true
}
cookie() {
  LOG="$out/cookie-$1.log" DISK="$out/root.img" EFI=1 EDK2_CODE="$code" EFI_VARS="$out/vars-cookie.fd" SMP=2 TIMEOUT=300 \
    QEMU_ARGS="-drive file=$2,if=none,format=raw,id=f0 -device virtio-blk-device,drive=f0" \
    "$ROOT/scripts/run.sh" boot root=vdb rootfstype=ext4 rw init=/cookie/fsdiff phase="$1" >/dev/null 2>&1 || true
}
cp "$vars" "$out/vars-linux.fd"; cp "$vars" "$out/vars-cookie.fd"
rc=0
compare() {
  for w in linux cookie; do
    tr -d '\r' < "$out/$w-$1.log" | sed -n "/^== BEGIN $1/,/^== END $1/p" | grep -avE '^\[( *[0-9]+\.[0-9]+|linux)\] ' > "$out/$w-$1.txt"
    grep -q "^== END $1" "$out/$w-$1.txt" || { echo "fsdiff: $w $1 did not finish"; rc=1; }
  done
  diff -a -u "$out/linux-$1.txt" "$out/cookie-$1.txt" > "$out/$1.diff" || { echo "fsdiff: $1 differs ($(grep -c '^[-+][^-+]' "$out/$1.diff") lines)"; rc=1; }
}
check() {
  for w in linux cookie; do
    /sbin/fsck_msdos -n "$out/fat-$w.img" > "$out/fsck-$w-$1.txt" 2>&1 || { echo "fsdiff: fsck_msdos of the $w volume after $1"; rc=1; }
  done
}
linux write "$out/fat-linux.img" & cookie write "$out/fat-cookie.img"; wait
compare write; check write
linux read "$out/fat-cookie.img" & cookie read "$out/fat-linux.img"; wait # swapped
compare read; check read
[ $rc = 0 ] && echo "fsdiff: $(wc -l < "$out/linux-write.txt" | tr -d ' ') + $(wc -l < "$out/linux-read.txt" | tr -d ' ') lines identical"
for f in fat-linux.img fat-cookie.img root.img linux.cpio vars-linux.fd vars-cookie.fd; do rm -f "${out:?}/$f"; done
exit $rc
