#!/usr/bin/env bash
# The M11 disk: Arch Linux (amd64) or Arch Linux ARM (arm64) from the locked
# packages (scripts/arch.py), installed by its own pacman under the reference
# Linux 6.12 kernel. Made once per lock and installer: build/arch/arch.img.
. "$(dirname "$0")/common.sh"
E2="${E2FSPROGS:-/opt/homebrew/opt/e2fsprogs/sbin}"
d="$BUILD/arch"; mkdir -p "$d/pk"
key=$(cat "$(lock m11/arch)" "$ROOT/tests/m11/arch/install" "$ROOT/scripts/mkarch.sh" "$ROOT/scripts/arch.py" | shasum -a 256 | cut -c1-16)
[ -f "$d/arch.img" ] && [ "$(cat "$d/key" 2>/dev/null)" = "$key" ] && exit 0
python3 -I "$ROOT/scripts/arch.py" fetch "$d/pk" > "$d/list"
"$ROOT/scripts/linux-ref.sh" modules
rm -rf "${d:?}/tree"; mkdir -p "$d/tree/cookie/pk"
rm -rf "${d:?}/more"; mkdir "$d/more"
while read -r n p; do case $n in +*) ln "$p" "$p.sig" "$d/more/" ;; *) ln "$p" "$p.sig" "$d/tree/cookie/pk/" ;; esac; done < "$d/list"
# What pacman, its key tool and the scripts of packages need to run.
python3 -I "$ROOT/scripts/arch.py" closure "$d/pk" pacman coreutils gawk sed grep $([ $ARCH = arm64 ] && echo archlinuxarm-keyring || echo archlinux-keyring) filesystem > "$d/strap"
python3 -I - "$d/strap" "$d/tree/cookie/first.tar" <<'PY'
import subprocess, sys, tarfile
seen = set()
with tarfile.open(sys.argv[2], "w", format=tarfile.GNU_FORMAT) as out:
    for path in open(sys.argv[1]).read().split():
        p = subprocess.Popen(["/usr/bin/bsdtar", "-cf", "-", "--format=pax", "@" + path], stdout=subprocess.PIPE) # (reads xz and zst)
        with tarfile.open(fileobj=p.stdout, mode="r|") as t:
            for m in t:
                if m.name[0] == "." or m.isdir() and m.name in seen or "/share/man/" in m.name or "/share/locale/" in m.name or "/share/doc/" in m.name:
                    continue
                seen.add(m.name)
                m.pax_headers = {}
                out.addfile(m, t.extractfile(m) if m.isfile() else None)
        p.wait()
PY
rm -f "$d/new.img"
E2FSPROGS_FAKE_TIME=1797000000 "$E2/mke2fs" -q -F -t ext4 -b 4096 -U 6b6f6f63-6965-4d31-3100-000000000001 -E root_owner=0:0 -L arch -d "$d/tree" "$d/new.img" "${SIZE:-3G}"
rm -rf "${d:?}/tree"
S=$("$ROOT/scripts/userland.sh" | tail -1); m="$BUILD/linux-ref/mods"
python3 -I "$ROOT/scripts/mkcpio.py" "$d/install.cpio" /init="$ROOT/tests/m11/arch/install" /bin/busybox="$S/bin/busybox.static" $([ $ARCH = arm64 ] && echo "/mods/virtio_mmio.ko=$m/virtio_mmio.ko") /mods/virtio_blk.ko="$m/virtio_blk.ko"
accel=$QEMU_ACCEL cpu=$QEMU_CPU bus=(-global virtio-mmio.force-legacy=false) dev=device
[ $ARCH = amd64 ] && bus=() dev=pci
[ $ARCH = arm64 ] && [ "$(sysctl -n kern.hv_support 2>/dev/null)" = 1 ] && accel=hvf cpu=host
"$QEMU" -M "$QEMU_MACHINE" -cpu "$cpu" -accel "$accel" -m 2G -smp 4 -nographic -monitor none -serial stdio -no-reboot \
  -kernel "$BUILD/linux-ref/Image" -initrd "$d/install.cpio" -append "console=$CONSOLE rdinit=/init quiet" ${bus[@]+"${bus[@]}"} \
  -drive "file=$d/new.img,if=none,format=raw,id=d0,cache=writeback" -device virtio-blk-$dev,drive=d0 < /dev/null > "$d/install.log" 2>&1 || true
grep -q '^== INSTALLED' "$d/install.log" && ! grep -q 'INSTALL FAILED' "$d/install.log" || { echo "mkarch: failed, see $d/install.log" >&2; tail -20 "$d/install.log" >&2; exit 1; }
"$E2/e2fsck" -fn "$d/new.img" > "$d/fsck.log" 2>&1
mv "$d/new.img" "$d/arch.img"; echo "$key" > "$d/key"
grep '^installed: ' "$d/install.log"
