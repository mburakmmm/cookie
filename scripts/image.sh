#!/bin/sh
# The kernel image alone: boot stub (clang and lld), stock Go kernel ELF,
# image and manifest. build.sh calls it once the test inputs are there;
# TAGS=nopayload leaves them out and needs nothing but Go, clang and ld.lld.
#   [TAGS=...] [VERSION=...] COMMIT=... image.sh OUTDIR
# Plain sh: Cookie OS builds its kernel package with it, in a machine that
# has no bash and no git.
set -eu
root=$(cd "$(dirname "$0")/.." && pwd); out=${1:?usage: image.sh OUTDIR}
. "$root/toolchain.lock"
export GOTOOLCHAIN=local GOFLAGS=-trimpath GOPROXY=off GOWORK=off
[ "$(go env GOVERSION)" = "$GO_VERSION" ] || { echo "image: wrong Go toolchain" >&2; exit 1; }
"${CLANG:-clang}" --target=aarch64-none-elf -march=armv8-a -ffreestanding -c "$root/arch/arm64/boot/boot.S" -o "$out/boot.o"
"${LLD:-ld.lld}" -T "$root/arch/arm64/boot/link.ld" --build-id=none -o "$out/boot.elf" "$out/boot.o"
cd "$root"
GOOS=$GOOS GOARCH=$GOARCH GOARM64=$GOARM64 CGO_ENABLED=$CGO_ENABLED go build -buildvcs=false ${TAGS:+-tags=$TAGS} \
  -ldflags="-buildid= -T 0x800000011000 -X cookie/kernel/linux.Version=${VERSION:-$(cat VERSION)} -X cookie/kernel/linux.Commit=${COMMIT:-unknown}" \
  -o "$out/kernel-m00.elf" ./kernel/m00
for c in mkimage shimcheck; do GOOS= GOARCH= CGO_ENABLED=0 go build -buildvcs=false -o "$out/$c" ./cmd/$c; done
"$out/shimcheck" -go "$(go env GOROOT)/bin/go" "$out/kernel-m00.elf"
"$out/mkimage" -stub "$out/boot.elf" -kernel "$out/kernel-m00.elf" -o "$out/cookie-m00.img" -manifest "$out/cookie-m00.manifest.json" -go-version "$GO_VERSION"
cp "$(go env GOROOT)/LICENSE" "$out/LICENSE.go"; chmod 644 "$out/LICENSE.go"
