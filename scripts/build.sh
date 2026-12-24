#!/usr/bin/env bash
# Reproducible M00 build: boot stub (clang+lld), stock Go kernel ELF, image.
. "$(dirname "$0")/common.sh"
mkdir -p "$BUILD"
[ "$(go env GOVERSION)" = "$GO_VERSION" ] || { echo "build: wrong Go toolchain" >&2; exit 1; }
"$CLANG" --target=aarch64-none-elf -march=armv8-a -ffreestanding -c \
  "$ROOT/arch/arm64/boot/boot.S" -o "$BUILD/boot.o"
"$LLD" -T "$ROOT/arch/arm64/boot/link.ld" --build-id=none -o "$BUILD/boot.elf" "$BUILD/boot.o"
# M04 userland: Alpine musl sysroot + unmodified busybox-static (pinned,
# downloaded once), static musl C programs, and the initramfs embedded into
# the test kernel (kernel/m00/initramfs, not committed).
S=$("$ROOT/scripts/userland.sh" | tail -1)
RT=$(find "$S" -name 'libclang_rt.builtins-aarch64.a' | head -1)
mkdir -p "$BUILD/m04/userbin" "$ROOT/kernel/m00/initramfs"
for src in "$ROOT"/userland/*.c; do
  n=$(basename "$src" .c)
  "$CLANG" --target=aarch64-linux-musl --sysroot="$S" -static -fuse-ld=lld -nostdlib -O2 -Wall \
    "$src" "$S/usr/lib/crt1.o" "$S/usr/lib/crti.o" "$S/usr/lib/libc.a" "$RT" "$S/usr/lib/crtn.o" \
    -Wl,--build-id=none -o "$BUILD/m04/userbin/$n"
done
# M03 Go user program: the stock toolchain, unmodified static linux/arm64.
( cd "$ROOT" && mkdir -p kernel/m00/userbin && GOOS=linux GOARCH=arm64 CGO_ENABLED=0 \
  go build -buildvcs=false -trimpath -ldflags=-buildid= -o "$ROOT/kernel/m00/userbin/gohello.elf" ./user/gohello )
# M03 user test programs: freestanding static Linux/arm64 ELFs (no libc),
# embedded into the test kernel. The same binaries run on Linux (diff tests).
mkdir -p "$BUILD/user" "$ROOT/kernel/m00/userbin"
for src in "$ROOT"/user/*.c; do
  n=$(basename "$src" .c)
  "$CLANG" --target=aarch64-linux-gnu -march=armv8-a -O2 -ffreestanding -fno-builtin -fno-stack-protector \
    -fno-pic -fno-asynchronous-unwind-tables -nostdlib -static -c "$src" -o "$BUILD/user/$n.o"
  "$LLD" -static -e _start --build-id=none -o "$ROOT/kernel/m00/userbin/$n.elf" "$BUILD/user/$n.o"
done
for src in "$ROOT"/userland/*.cpp; do
  n=$(basename "$src" .cpp)
  "$CLANG"++ --target=aarch64-linux-musl --sysroot="$S" -static -fuse-ld=lld -nostdlib -nostdinc++ \
    -isystem "$S/usr/include/c++/v1" -O2 -Wall "$src" "$S/usr/lib/crt1.o" "$S/usr/lib/crti.o" \
    "$S/usr/lib/libc++.a" "$S/usr/lib/libc++abi.a" "$S/usr/lib/libunwind.a" "$S/usr/lib/libc.a" "$RT" \
    "$S/usr/lib/crtn.o" -Wl,--build-id=none -o "$BUILD/m04/userbin/$n"
done
cp "$ROOT/kernel/m00/userbin/gohello.elf" "$BUILD/m04/userbin/gohello"
# M05 dynamic programs (scripts/musl-cc: PIE + /lib/ld-musl-aarch64.so.1).
export MUSL_SYSROOT="$S"
D="$BUILD/m05"; mkdir -p "$D/userbin" "$D/lib" "$D/stub"
MCC="$ROOT/scripts/musl-cc"
"$MCC" -O2 -fPIC -shared -Wl,-soname,libcookie.so "$ROOT/userland/dyn/libcookie.c" -o "$D/lib/libcookie.so"
"$MCC" -O2 -fPIC -shared "$ROOT/userland/dyn/plugin.c" -o "$D/lib/libplugin.so"
"$MCC" -O2 -fPIC -shared -Wl,-soname,libmissing.so "$ROOT/userland/dyn/missing.c" -o "$D/stub/libmissing.so"
"$MCC" -O2 -fPIE "$ROOT/userland/dyn/dynhello.c" -L"$D/lib" -lcookie -o "$D/userbin/dynhello"
"$MCC" -O2 -fPIE "$ROOT/userland/dyn/needmissing.c" -L"$D/stub" -lmissing -o "$D/userbin/needmissing"
"$MCC" -O2 -fPIE "$ROOT/userland/dyn/fmap.c" -o "$D/userbin/fmap"
"$MCC" -O2 -fPIE "$ROOT/userland/dyn/needmissing.c" -L"$D/stub" -lmissing -Wl,-dynamic-linker,/lib/ld-missing.so.1 -o "$D/userbin/badinterp"
# (-g off: clang's DWARF would name the build directory, and the kernel image embeds this file)
( cd "$ROOT" && CGO_ENABLED=1 CGO_CFLAGS=-O2 GOOS=linux GOARCH=arm64 CC="$MCC" \
  go build -buildvcs=false -trimpath -ldflags=-buildid= -o "$D/userbin/gocgo" ./user/gocgo )
cp "$BUILD/m04/userbin/runas" "$D/userbin/runas"
# M06 programs and rootfs (dynamic, like M05; the disk image is made per run
# by scripts/mkdisk.sh).
D6="$BUILD/m06"; mkdir -p "$D6/userbin"
for src in "$ROOT"/userland/m06/*.c; do
  "$MCC" -O2 -Wall -fPIE "$src" -o "$D6/userbin/$(basename "$src" .c)"
done
cp "$D/userbin/runas" "$D6/userbin/runas"
# M07: the Alpine root (minirootfs + locked packages + tests) as one tar for
# scripts/mkalpinedisk.sh, and the stage-1 initramfs that switches to it.
D7="$BUILD/m07"; mkdir -p "$D7"
"$MCC" -O2 -Wall -fPIE "$ROOT/userland/m07/locktest.c" -o "$D7/locktest"
apks=$(python3 -I "$ROOT/scripts/alpine.py" fetch "$BUILD/alpine")
python3 -I "$ROOT/scripts/mkalpine.py" "$D7/alpine-root.tar" "$BUILD/alpine/alpine-minirootfs-3.21.10-aarch64.tar.gz" \
  "$ROOT/tests/m07/disk" gohello="$BUILD/m04/userbin/gohello" gocgo="$D/userbin/gocgo" locktest="$D7/locktest" -- $apks
python3 -I "$ROOT/scripts/tar2ext2.py" "$D7/alpine-root.tar" "$D7/root.d" "$D7/owners.debugfs"
# M07H: the same minirootfs with the wider package set (tests/m07h/packages.lock)
# and the hardening workloads; recomposed only when an input changed (~100 MB).
D7H="$BUILD/m07h"; mkdir -p "$D7H"
if [ ! -f "$D7H/owners.debugfs" ] || [ -n "$(find "$ROOT/tests/m07h" "$ROOT/scripts/mkalpine.py" "$D7/locktest" -newer "$D7H/owners.debugfs" -print -quit)" ]; then
  apksh=$(ALPINE_LOCK="$ROOT/tests/m07h/packages.lock" python3 -I "$ROOT/scripts/alpine.py" fetch "$BUILD/alpine")
  python3 -I "$ROOT/scripts/mkalpine.py" "$D7H/alpine-root.tar" "$BUILD/alpine/alpine-minirootfs-3.21.10-aarch64.tar.gz" \
    "$ROOT/tests/m07h/disk" locktest="$D7/locktest" -- $apksh
  python3 -I "$ROOT/scripts/tar2ext2.py" "$D7H/alpine-root.tar" "$D7H/root.d" "$D7H/owners.debugfs"
fi
bb="$S/bin/busybox.static"
largs=( /bin/busybox="$bb" /init="$ROOT/tests/m07/stage1/init" )
python3 -I "$ROOT/scripts/mkcpio.py" "$ROOT/kernel/m00/initramfs/m07.cpio" "${largs[@]}"
python3 -I "$ROOT/scripts/mkstage1.py" "$ROOT/kernel/m00/initramfs/m07.cpio"
python3 -I "$ROOT/scripts/mkrootfs.py" "$ROOT/kernel/m00/initramfs/initramfs.cpio" \
  "$S/bin/busybox.static" "$BUILD/m04/userbin" "$ROOT/tests/m04"
python3 -I "$ROOT/scripts/mkrootfs.py" "$ROOT/kernel/m00/initramfs/m05.cpio" \
  "$S/bin/busybox" "$D/userbin" "$ROOT/tests/m05" m05 "$S/lib/ld-musl-aarch64.so.1" "$D/lib"
python3 -I "$ROOT/scripts/mkrootfs.py" "$ROOT/kernel/m00/initramfs/m06.cpio" \
  "$S/bin/busybox" "$D6/userbin" "$ROOT/tests/m06" m06 "$S/lib/ld-musl-aarch64.so.1" "$D/lib"
( cd "$ROOT" && GOOS=$GOOS GOARCH=$GOARCH GOARM64=$GOARM64 CGO_ENABLED=$CGO_ENABLED \
  go build -buildvcs=false -ldflags="-buildid= -T 0x800000011000 -X cookie/kernel/linux.Version=$(cat "$ROOT/VERSION") -X cookie/kernel/linux.Commit=$(git -C "$ROOT" rev-parse HEAD 2>/dev/null || echo unknown)" -o "$BUILD/kernel-m00.elf" ./kernel/m00 )
( cd "$ROOT" && GOOS= GOARCH= CGO_ENABLED=0 go build -o "$BUILD/mkimage" ./cmd/mkimage \
  && GOOS= GOARCH= CGO_ENABLED=0 go build -o "$BUILD/shimcheck" ./cmd/shimcheck )
"$BUILD/shimcheck" -go "$GOROOT/bin/go" "$BUILD/kernel-m00.elf"
"$BUILD/mkimage" -stub "$BUILD/boot.elf" -kernel "$BUILD/kernel-m00.elf" \
  -o "$BUILD/cookie-m00.img" -manifest "$BUILD/cookie-m00.manifest.json" -go-version "$GO_VERSION"
