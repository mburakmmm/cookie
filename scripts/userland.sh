#!/usr/bin/env bash
# M04 userland inputs: official Alpine 3.21 packages, sha256-pinned,
# downloaded once into build/userland/ (never committed: BusyBox is GPLv2).
#   musl-dev 1.2.5   static libc, crt files, headers (MIT)
#   compiler-rt 19.1 builtins for long double / 128-bit helpers (Apache-2.0 WITH LLVM-exception)
#   busybox-static 1.37.0  the unmodified distribution binary (GPL-2.0)
#   busybox 1.37.0         the dynamically linked distribution binary (M05)
#   libc++ / libc++abi / libunwind 19.1.4  C++ runtime (Apache-2.0 WITH LLVM-exception)
. "$(dirname "$0")/common.sh"
U="$BUILD/userland"; mkdir -p "$U"
base=https://dl-cdn.alpinelinux.org/alpine/v3.21/main/$MACH
pkgs=(
  "musl-1.2.5-r12 f37e73d41880bbc653b771c7d8962c8739bff773503f5155c14fab1bd7c4d52f"
  "musl-dev-1.2.5-r12 638945ad611696b7be27f46c4839a3f487ccd1479b648dfe5e2bc87c4710d587"
  "compiler-rt-19.1.4-r1 a2d090b6d4a1bbb65b52f2944dd67772bd0602a8a4d9a81ce2e98af809f63b64"
  "busybox-static-1.37.0-r15 47e3f057ab7742f95245a61d9bd0908f67bcb5660777b9dbab03de1c8eb51b76"
  "busybox-1.37.0-r15 2e68f256500e52f2a99b82d19a9499fa8bd8c4ef5621eeec0a575618811b9130"
  "libc++-dev-19.1.4-r1 0ff7de0cec1c2b94b3f3b82289ea8ee0d0a8efeba181124b4d3533e7d907afbc"
  "libc++-static-19.1.4-r1 3cb6dd7b4765c9fd46104e4be87cf3b3b36f3d100c06c2a10229f45719b5b8c0"
  "llvm-libunwind-dev-19.1.4-r1 4cb8f0f5f649c9ed0b8107b7c9461b4ae368f1ceb359106ff424bcd7de46f382"
  "llvm-libunwind-static-19.1.4-r1 472f47d99b2fff39b10b6404491fdb155ce9a8d52bb0e7201a6abbd68b1303e7"
)
[ $ARCH = amd64 ] && pkgs=(
  "busybox-1.37.0-r15 67e1e173513bb4d066b8961c3c3c445822567a744d5ed3b3a2c1eb384077cd5c"
  "busybox-static-1.37.0-r15 70b3e33622ef605102f3d0d589ff8bc3aa7f7b10438348f7e78b867225f5f92c"
  "compiler-rt-19.1.4-r1 c099604eb4395ad225ed500e7c21ef5f0c724e0b7d74b1107f826c8137407a43"
  "libc++-dev-19.1.4-r1 abeba1b33ac193fa2e6c8843c40b92117b138d27753a68093312cf69340c3cdb"
  "libc++-static-19.1.4-r1 cb6ff29a8c1d1b9aa91cc7b915d83861786a3d8fb3f3c9d563dde3af2baacbf1"
  "llvm-libunwind-dev-19.1.4-r1 6c0a9fb759bb3b7911903e976a8ad3cea775f9269370ee290022a7c8cf3cb67a"
  "llvm-libunwind-static-19.1.4-r1 3a08a01665ed1dca97b8d4101f7d8a99fc360b397be89db1c9bb70e1ce04398c"
  "musl-1.2.5-r12 abfcfe822d37bb6fa621d7d682e26eba95152c642dc5619b768b4e4a9789133e"
  "musl-dev-1.2.5-r12 0b0357736d51253ddf82a4338378848cfbbe6d695aba60cf7790423670d61b2a"
)
for e in "${pkgs[@]}"; do
  set -- $e
  f="$U/$1.apk"
  if [ ! -f "$f" ] || ! echo "$2  $f" | shasum -a 256 -c - >/dev/null 2>&1; then
    curl -sSfL -o "$f" "$base/$1.apk"
    echo "$2  $f" | shasum -a 256 -c - >/dev/null || { echo "userland: sha256 mismatch for $1" >&2; exit 1; }
  fi
  if [ ! -f "$U/.extracted-$1" ]; then
    mkdir -p "$U/sysroot" && tar -xzf "$f" -C "$U/sysroot" 2>/dev/null && touch "$U/.extracted-$1"
  fi
done
echo "$U/sysroot"
