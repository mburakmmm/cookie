#!/usr/bin/env bash
# The M09 disk: Debian 13 from the locked packages (scripts/debian.py),
# installed by Debian's own dpkg under the reference Linux 6.12 kernel. It is
# made once per lock file and installer, build/m09/debian.img; the tests and
# their files are written into copies (scripts/m09disk.sh).
. "$(dirname "$0")/common.sh"
E2="${E2FSPROGS:-/opt/homebrew/opt/e2fsprogs/sbin}"
d="$BUILD/m09"; mkdir -p "$d"
key=$(cat "$(lock m09)" "$ROOT/tests/m09/install/init" "$ROOT/scripts/mkdebian.sh" "$ROOT/scripts/debian.py" | shasum -a 256 | cut -c1-16)
[ -f "$d/debian.img" ] && [ "$(cat "$d/key" 2>/dev/null)" = "$key" ] && exit 0
python3 -I "$ROOT/scripts/debian.py" fetch "$BUILD/debian" > "$d/list"
"$ROOT/scripts/linux-ref.sh" modules
rm -rf "${d:?}/tree"; mkdir -p "$d/tree/cookie/debs"
python3 -I - "$d/list" "$d/tree/cookie" <<'PY'
import io, lzma, os, sys, tarfile
lst, out = sys.argv[1:]
req, extra = [], []
with tarfile.open(out + "/first.tar", "w", format=tarfile.GNU_FORMAT) as first:
    for line in open(lst):
        pri, name, path = line.split()
        base = os.path.basename(path)
        os.link(path, f"{out}/debs/{base}")
        (extra if pri == "extra" else req).append(base)
    # What dpkg itself needs to run: the essential and required packages and
    # their dependencies are few enough to take everything but the large ones.
    for line in open(lst):
        pri, name, path = line.split()
        if pri == "extra" and not name.startswith("lib") and name not in ("zlib1g", "debconf", "mawk", "gcc-14-base", "perl-base", "tar", "tzdata"):
            continue
        if name in ("libgcc-14-dev", "libc6-dev", "libstdc++-14-dev", "libpython3.13-stdlib") or name.endswith("-dev"):
            continue
        b, at = open(path, "rb").read(), 8
        while at < len(b):
            n, size = b[at:at + 16].decode().strip().rstrip("/"), int(b[at + 48:at + 58])
            if n.startswith("data.tar"):
                data = b[at + 60:at + 60 + size]
                data = lzma.decompress(data) if n.endswith(".xz") else data
                if n not in ("data.tar.xz", "data.tar"):
                    sys.exit(f"mkdebian: {name}: {n}")
                with tarfile.open(fileobj=io.BytesIO(data)) as t:
                    for m in t:
                        p = m.name.lstrip("./")
                        if p in ("bin", "sbin", "lib", "lib64", ""):
                            continue
                        first.addfile(m, t.extractfile(m) if m.isfile() else None)
            at += 60 + size + (size & 1)
open(out + "/required", "w").write(" ".join(req)); open(out + "/extra", "w").write(" ".join(extra))
PY
rm -f "$d/new.img"
E2FSPROGS_FAKE_TIME=1797000000 "$E2/mke2fs" -q -F -t ext4 -b 4096 -U 6b6f6f63-6965-4d30-3900-000000000001 -E root_owner=0:0 -L debian -d "$d/tree" "$d/new.img" 2G
rm -rf "${d:?}/tree"
S=$("$ROOT/scripts/userland.sh" | tail -1); m="$BUILD/linux-ref/mods"
python3 -I "$ROOT/scripts/mkcpio.py" "$d/install.cpio" /init="$ROOT/tests/m09/install/init" /bin/busybox="$S/bin/busybox.static" $([ $ARCH = arm64 ] && echo "/mods/virtio_mmio.ko=$m/virtio_mmio.ko") /mods/virtio_blk.ko="$m/virtio_blk.ko"
accel=$QEMU_ACCEL cpu=$QEMU_CPU bus=(-global virtio-mmio.force-legacy=false) dev=device
[ $ARCH = amd64 ] && bus=() dev=pci
[ $ARCH = arm64 ] && [ "$(sysctl -n kern.hv_support 2>/dev/null)" = 1 ] && accel=hvf cpu=host
"$QEMU" -M "$QEMU_MACHINE" -cpu "$cpu" -accel "$accel" -m 2G -smp 4 -nographic -monitor none -serial stdio -no-reboot \
  -kernel "$BUILD/linux-ref/Image" -initrd "$d/install.cpio" -append "console=$CONSOLE rdinit=/init quiet" ${bus[@]+"${bus[@]}"} \
  -drive "file=$d/new.img,if=none,format=raw,id=d0,cache=writeback" -device virtio-blk-$dev,drive=d0 < /dev/null > "$d/install.log" 2>&1 || true
grep -q '^== INSTALLED' "$d/install.log" && ! grep -q 'INSTALL FAILED' "$d/install.log" || { echo "mkdebian: failed, see $d/install.log" >&2; tail -20 "$d/install.log" >&2; exit 1; }
"$E2/e2fsck" -fn "$d/new.img" > "$d/fsck.log" 2>&1
mv "$d/new.img" "$d/debian.img"; echo "$key" > "$d/key"
grep '^installed: ' "$d/install.log"
