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
python3 -I "$ROOT/scripts/mkrootfs.py" "$ROOT/kernel/m00/initramfs/initramfs.cpio" \
  "$S/bin/busybox.static" "$BUILD/m04/userbin" "$ROOT/tests/m04"
( cd "$ROOT" && GOOS=$GOOS GOARCH=$GOARCH GOARM64=$GOARM64 CGO_ENABLED=$CGO_ENABLED \
  go build -buildvcs=false -ldflags="-buildid= -T 0x800000011000" -o "$BUILD/kernel-m00.elf" ./kernel/m00 )
( cd "$ROOT" && GOOS= GOARCH= CGO_ENABLED=0 go build -o "$BUILD/mkimage" ./cmd/mkimage \
  && GOOS= GOARCH= CGO_ENABLED=0 go build -o "$BUILD/shimcheck" ./cmd/shimcheck )
"$BUILD/shimcheck" -go "$GOROOT/bin/go" "$BUILD/kernel-m00.elf"
"$BUILD/mkimage" -stub "$BUILD/boot.elf" -kernel "$BUILD/kernel-m00.elf" \
  -o "$BUILD/cookie-m00.img" -manifest "$BUILD/cookie-m00.manifest.json" -go-version "$GO_VERSION"
