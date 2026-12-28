#!/usr/bin/env bash
# M08 differential of vfat and efivarfs: tests/m08/fsdiff on Cookie and on
# the reference Linux 6.12, both under the same UEFI firmware. The FAT
# volume is made by newfs_msdos; each kernel then reads the volume the
# other wrote, and fsck_msdos checks both. Usage: fsdiff.sh OUTDIR (needs
# scripts/build.sh). ONLY=net, futex or
# exfat: just that. exFAT needs newfs_exfat and fsck_exfat (macOS); each
# kernel reads the volume the other wrote there too. Exit status 0: no
# difference. (loglevel=1: the messages of Linux would break into the lines.)
. "$(dirname "$0")/common.sh"
export LC_ALL=C # the logs hold bytes that are not UTF-8
out="${1:?usage: fsdiff.sh OUTDIR}"; mkdir -p "$out"
ref="$BUILD/linux-ref"; rel=6.12.107+deb13-cloud-$ARCH
[ -f "$ref/Image" ] || "$ROOT/scripts/linux-ref.sh" m03 >/dev/null
mods="$ref/mods-m08"
if [ ! -f "$mods/exfat.ko" ] || [ ! -f "$mods/virtio_net.ko" ] || [ $ARCH$([ -f "$mods/watchdog.ko" ] || echo -none) = amd64-none ]; then
  mkdir -p "$mods"
  ar p "$ref/k.deb" data.tar.xz > "$ref/m08-data.tar.xz"
  for m in $([ $ARCH = arm64 ] && echo drivers/virtio/virtio_mmio) drivers/block/virtio_blk fs/fat/fat fs/fat/vfat fs/exfat/exfat fs/nls/nls_cp437 fs/nls/nls_ascii fs/efivarfs/efivarfs $([ $ARCH = amd64 ] && echo drivers/watchdog/watchdog) drivers/watchdog/softdog drivers/net/virtio_net drivers/net/net_failover net/core/failover; do
    tar -xOf "$ref/m08-data.tar.xz" "./usr/lib/modules/$rel/kernel/$m.ko.xz" | xz -dc > "$mods/$(basename $m).ko"
  done
  rm -f "${ref:?}/m08-data.tar.xz"
fi
rootd="$BUILD/m07/root.d"
margs=( "/init=$ROOT/tests/m08/fsdiff" "/bin/busybox=$rootd/bin/busybox" "/bin/sh=$rootd/bin/busybox" "/lib/ld-musl-$MACH.so.1=$rootd/lib/ld-musl-$MACH.so.1" )
probe "$out/hardprobe" tests/m08/hardprobe &
probe "$out/wdprobe" tests/m08/wdprobe &
probe "$out/futexprobe" tests/m08/futexprobe &
probe "$out/netprobe" tests/m08/netprobe &
wait
margs+=( "/netprobe=$out/netprobe" "/futexprobe=$out/futexprobe" "/hardprobe=$out/hardprobe" "/wdprobe=$out/wdprobe" )
for m in "$mods"/*.ko; do margs+=( "/mods/$(basename "$m")=$m" ); done
python3 -I "$ROOT/scripts/mkcpio.py" "$out/linux.cpio" "${margs[@]}"
python3 -I -c 'import sys; open(sys.argv[1], "wb").truncate(256 << 20)' "$out/fat-cookie.img"
"$ROOT/scripts/mkfat.sh" "$out/fat-cookie.img" -F 32 -c 4 -S 512 -h 16 -u 63 -o 0 -s $((256*2048)) -I 0x12345678 -v COOKIE
clone "$out/fat-cookie.img" "$out/fat-linux.img"
E2="${E2FSPROGS:-/opt/homebrew/opt/e2fsprogs/sbin}"
FSTYPE=ext4 "$ROOT/scripts/mkalpinedisk.sh" "$out/root.img" >/dev/null
printf 'write %s /cookie/fsdiff\nsif /cookie/fsdiff mode 0100755\nwrite %s /cookie/hardprobe\nsif /cookie/hardprobe mode 0100755\nwrite %s /cookie/wdprobe\nsif /cookie/wdprobe mode 0100755\nwrite %s /cookie/futexprobe\nsif /cookie/futexprobe mode 0100755\nwrite %s /cookie/netprobe\nsif /cookie/netprobe mode 0100755\n' "$ROOT/tests/m08/fsdiff" "$out/hardprobe" "$out/wdprobe" "$out/futexprobe" "$out/netprobe" > "$out/debugfs.cmd"
"$E2/debugfs" -w -f "$out/debugfs.cmd" "$out/root.img" > "$out/debugfs.log" 2>&1
code="$(edk2_code)"
vars="$(edk2_vars)"
linux() { # phase fat-image
  LOG="$out/linux-$1.log" IMG="$ref/Image" EFI=1 EDK2_CODE="$code" EFI_VARS="${cv:-$out/vars-linux.fd}" SMP=2 TIMEOUT=300 \
    QEMU_ARGS="-initrd $out/linux.cpio${more:-} -drive file=$2,if=none,format=raw,id=f0 -device virtio-blk-device,drive=f0" \
    "$ROOT/scripts/run.sh" console=$CONSOLE rdinit=/init quiet loglevel=1 phase="$1" >/dev/null 2>&1 || true
}
cookie() {
  LOG="$out/cookie-$1.log" DISK="${rd:-$out/root.img}" EFI=1 EDK2_CODE="$code" EFI_VARS="${cv:-$out/vars-cookie.fd}" SMP=2 TIMEOUT=300 \
    QEMU_ARGS="-device i6300esb${more:-} -drive file=$2,if=none,format=raw,id=f0 -device virtio-blk-device,drive=f0" \
    "$ROOT/scripts/run.sh" boot root=${rootdev:-vdb} rootfstype=ext4 rw init=/cookie/fsdiff phase="$1" >/dev/null 2>&1 || true
}
ext4pair() { # DISK and variables of its own
  cv="$out/vars-linux2.fd" linux ext "$out/ext4-linux.img" & cv="$out/vars-cookie2.fd" rd="$out/root2.img" cookie ext "$out/ext4-cookie.img"; wait
}
futexpair() {
  clone "$out/root.img" "$out/root3.img"; cp "$vars" "$out/vars-linux3.fd"; cp "$vars" "$out/vars-cookie3.fd"
  clone "$out/fat-linux.img" "$out/fat3.img"; clone "$out/fat3.img" "$out/fat4.img"
  # (a sparse disk of 3 TiB: sizes that need more than 32 bits of sectors)
  python3 -I -c 'import sys; f = open(sys.argv[1], "wb"); f.truncate(3 << 40); f.seek(-5, 2); f.write(b"Large")' "$out/big.img"
  # (the disk that QEMU gets last is vda: the FAT volume on both; Cookie's root moves on)
  local rootdev=vdc more=" -drive file=$out/big.img,if=none,format=raw,readonly=on,id=b0 -device virtio-blk-device,drive=b0"
  cv="$out/vars-linux3.fd" linux futex "$out/fat3.img" & cv="$out/vars-cookie3.fd" rd="$out/root3.img" cookie futex "$out/fat4.img"; wait
}
netpair() { # a NIC and the raw sockets (netprobe)
  clone "$out/root.img" "$out/root4.img"; cp "$vars" "$out/vars-linux4.fd"; cp "$vars" "$out/vars-cookie4.fd"
  clone "$out/fat-linux.img" "$out/fat5.img"; clone "$out/fat5.img" "$out/fat6.img"
  NET=1 cv="$out/vars-linux4.fd" linux net "$out/fat5.img" & NET=1 cv="$out/vars-cookie4.fd" rd="$out/root4.img" cookie net "$out/fat6.img"; wait
}
exfatpair() {
  clone "$out/root.img" "$out/root7.img"; cp "$vars" "$out/vars-linux7.fd"; cp "$vars" "$out/vars-cookie7.fd"
  python3 -I -c 'import sys; open(sys.argv[1], "wb").truncate(256 << 20)' "$out/ex-cookie.img"
  TOOL=newfs_exfat "$ROOT/scripts/mkfat.sh" "$out/ex-cookie.img" -S 512 -c 8 -I 0x12345678 -v COOKIE; clone "$out/ex-cookie.img" "$out/ex-linux.img"
  export rd="$out/root7.img"
  cv="$out/vars-linux7.fd" linux exwrite "$out/ex-linux.img" & cv="$out/vars-cookie7.fd" cookie exwrite "$out/ex-cookie.img"; wait
  for w in linux cookie; do TOOL=fsck_exfat MKFAT_ATTACH=1 "$ROOT/scripts/mkfat.sh" "$out/ex-$w.img" -n > "$out/fsck-$w-exwrite.txt" 2>&1 || echo "$w" >> "$out/exfat.bad"; done
  cv="$out/vars-linux7.fd" linux exread "$out/ex-cookie.img" & cv="$out/vars-cookie7.fd" cookie exread "$out/ex-linux.img"; wait # swapped
  for w in linux cookie; do TOOL=fsck_exfat MKFAT_ATTACH=1 "$ROOT/scripts/mkfat.sh" "$out/ex-$w.img" -n > "$out/fsck-$w-exread.txt" 2>&1 || echo "$w" >> "$out/exfat.bad"; done
}
exfatcheck() {
  compare exwrite; compare exread
  [ ! -f "$out/exfat.bad" ] || { echo "fsdiff: fsck_exfat of the volume of: $(tr '\n' ' ' < "$out/exfat.bad")"; rc=1; }
  rm -f "${out:?}"/{root7,ex-linux,ex-cookie}.img "${out:?}"/vars-{linux,cookie}7.fd
}
rm -f "${out:?}/exfat.bad"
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
    fatck "$out/fat-$w.img" > "$out/fsck-$w-$1.txt" 2>&1 || { echo "fsdiff: fsck_msdos of the $w volume after $1"; rc=1; }
  done
}
if [ "${ONLY:-}" = net ]; then netpair; compare net; exit $rc; fi
if [ "${ONLY:-}" = exfat ]; then exfatpair; exfatcheck; [ $rc = 0 ] && echo "fsdiff: exFAT: $(cat "$out"/linux-ex*.txt | wc -l | tr -d " ") lines identical"; exit $rc; fi
if [ "${ONLY:-}" = futex ]; then futexpair; compare futex; exit $rc; fi
for w in linux cookie; do
  python3 -I -c 'import sys; open(sys.argv[1], "wb").truncate(64 << 20)' "$out/ext4-$w.img"
  E2FSPROGS_FAKE_TIME=1797000000 "$E2/mke2fs" -q -t ext4 -b 4096 -U 6b6f6f63-6965-4d30-3800-000000000004 "$out/ext4-$w.img"
done
# (the ext4 phase has its own root disk copy and variables: the pairs run side by side)
clone "$out/root.img" "$out/root2.img"; cp "$vars" "$out/vars-linux2.fd"; cp "$vars" "$out/vars-cookie2.fd"
( ext4pair ) & extpid=$!
( futexpair ) & futexpid=$!
( netpair ) & netpid=$!
expid=; if [ -x /sbin/newfs_exfat ]; then ( exfatpair ) & expid=$!; else echo "fsdiff: SKIP exFAT: no newfs_exfat"; fi
linux write "$out/fat-linux.img" & lp=$!; cookie write "$out/fat-cookie.img"; wait $lp
compare write; check write
linux read "$out/fat-cookie.img" & lp=$!; cookie read "$out/fat-linux.img"; wait $lp # swapped
compare read; check read
wait $extpid; compare ext
wait $futexpid; compare futex
wait $netpid; compare net
[ -z "$expid" ] || { wait $expid; exfatcheck; }
for w in linux cookie; do "$E2/e2fsck" -fn "$out/ext4-$w.img" > "$out/fsck-$w-ext.txt" 2>&1 || { echo "fsdiff: e2fsck of the $w ext4 volume"; rc=1; }; done
[ $rc = 0 ] && echo "fsdiff: $(wc -l < "$out/linux-write.txt" | tr -d ' ') + $(wc -l < "$out/linux-read.txt" | tr -d ' ') + $(wc -l < "$out/linux-ext.txt" | tr -d ' ') + $(wc -l < "$out/linux-futex.txt" | tr -d ' ') + $(wc -l < "$out/linux-net.txt" | tr -d ' ') lines identical"
for f in big.img fat-linux.img fat-cookie.img ext4-linux.img ext4-cookie.img root.img root2.img linux.cpio vars-linux.fd vars-cookie.fd vars-linux2.fd vars-cookie2.fd root3.img fat3.img fat4.img vars-linux3.fd vars-cookie3.fd root4.img fat5.img fat6.img vars-linux4.fd vars-cookie4.fd netprobe hardprobe wdprobe futexprobe; do rm -f "${out:?}/$f"; done
exit $rc
