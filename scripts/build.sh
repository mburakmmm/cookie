#!/usr/bin/env bash
# Reproducible M00 build: boot stub (clang+lld), stock Go kernel ELF, image.
. "$(dirname "$0")/common.sh"
mkdir -p "$BUILD"
[ "$(go env GOVERSION)" = "$GO_VERSION" ] || { echo "build: wrong Go toolchain" >&2; exit 1; }
"$CLANG" --target=aarch64-none-elf -march=armv8-a -ffreestanding -c \
  "$ROOT/arch/arm64/boot/boot.S" -o "$BUILD/boot.o"
"$LLD" -T "$ROOT/arch/arm64/boot/link.ld" --build-id=none -o "$BUILD/boot.elf" "$BUILD/boot.o"
( cd "$ROOT" && GOOS=$GOOS GOARCH=$GOARCH GOARM64=$GOARM64 CGO_ENABLED=$CGO_ENABLED \
  go build -buildvcs=false -ldflags=-buildid= -o "$BUILD/kernel-m00.elf" ./kernel/m00 )
( cd "$ROOT" && GOOS= GOARCH= CGO_ENABLED=0 go build -o "$BUILD/mkimage" ./cmd/mkimage \
  && GOOS= GOARCH= CGO_ENABLED=0 go build -o "$BUILD/shimcheck" ./cmd/shimcheck )
"$BUILD/shimcheck" -go "$GOROOT/bin/go" "$BUILD/kernel-m00.elf"
"$BUILD/mkimage" -stub "$BUILD/boot.elf" -kernel "$BUILD/kernel-m00.elf" \
  -o "$BUILD/cookie-m00.img" -manifest "$BUILD/cookie-m00.manifest.json" -go-version "$GO_VERSION"
