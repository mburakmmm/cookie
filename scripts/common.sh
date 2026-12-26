# Shared environment for Cookie scripts. Source, do not execute.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck disable=SC1091
. "$ROOT/toolchain.lock"
export GOROOT="$ROOT/.toolchain/go"
export PATH="$GOROOT/bin:$PATH"
export GOTOOLCHAIN=local GOFLAGS=-trimpath GOPROXY=off GONOSUMDB= GOWORK=off
BUILD="$ROOT/build"
QEMU="${QEMU:-qemu-system-aarch64}"
LLVM_BIN="${LLVM_BIN:-/opt/homebrew/opt/llvm/bin}"
# Prefer Homebrew LLVM's clang (the same compiler locally and in CI);
# Apple clang works too but generates different user test binaries.
if [ -z "${CLANG:-}" ] && [ -x "$LLVM_BIN/clang" ]; then CLANG="$LLVM_BIN/clang"; fi
CLANG="${CLANG:-clang}"
LLD="${LLD:-ld.lld}"
# The empty UEFI variable store: QEMU 11.1 and earlier call it edk2-arm-vars.fd.
edk2_vars() {
  local d f; d="$(dirname "$(command -v "$QEMU")")/../share/qemu"
  for f in "${EDK2_VARS:-}" "$d/edk2-aarch64-vars.fd" "$d/edk2-arm-vars.fd"; do
    [ -n "$f" ] && [ -f "$f" ] && { echo "$f"; return; }
  done
  echo "no UEFI variable store (set EDK2_VARS)" >&2; return 1
}

# clone FROM TO: copy a disk image. An APFS clone where there is one: cp of
# a sparse image of 256 MB was seen to take minutes of CPU time on macOS.
clone() { cp -c "$1" "$2" 2>/dev/null || cp "$1" "$2"; }
