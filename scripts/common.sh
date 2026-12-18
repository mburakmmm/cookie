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
CLANG="${CLANG:-clang}"
LLD="${LLD:-ld.lld}"
