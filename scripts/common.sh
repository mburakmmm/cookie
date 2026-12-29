# Shared environment for Cookie scripts. Source, do not execute.
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck disable=SC1091
. "$ROOT/toolchain.lock"
export GOROOT="$ROOT/.toolchain/go"
export PATH="$GOROOT/bin:$PATH"
export GOTOOLCHAIN=local GOFLAGS=-trimpath GOPROXY=off GONOSUMDB= GOWORK=off
# ARCH: the architecture that is built and tested, arm64 (default) or amd64.
export ARCH="${ARCH:-$GOARCH}"
GOARCH=$ARCH
PAYLOAD="$ROOT/kernel/m00/payload/$ARCH" # test programs and root file systems embedded in the test kernel
case $ARCH in
arm64)
  BUILD="$ROOT/build" LOGS="$ROOT/artifacts/logs" MACH=aarch64 CONSOLE=ttyAMA0
  CPU_OLD=cortex-a72 # without PAN and random number instructions
  ;;
amd64)
  BUILD="$ROOT/build/amd64" LOGS="$ROOT/artifacts/logs/amd64" MACH=x86_64 CONSOLE=ttyS0
  QEMU_MACHINE=$QEMU_MACHINE_AMD64
  CPU_OLD=max,-smap,-rdrand,-rdseed
  ;;
*) echo "no architecture $ARCH" >&2; exit 1 ;;
esac
export MACH
QEMU="${QEMU:-qemu-system-$MACH}"
LLVM_BIN="${LLVM_BIN:-/opt/homebrew/opt/llvm/bin}"
# Prefer Homebrew LLVM's clang (the same compiler locally and in CI);
# Apple clang works too but generates different user test binaries.
if [ -z "${CLANG:-}" ] && [ -x "$LLVM_BIN/clang" ]; then CLANG="$LLVM_BIN/clang"; fi
CLANG="${CLANG:-clang}"
LLD="${LLD:-ld.lld}"
# The UEFI firmware.
edk2_code() {
  local d f; d="$(dirname "$(command -v "$QEMU")")/../share"
  for f in "${EDK2_CODE:-}" "$d/qemu/edk2-$MACH-code.fd" $([ $ARCH = amd64 ] && echo "$d/OVMF/OVMF_CODE_4M.fd"); do
    [ -n "$f" ] && [ -f "$f" ] && { echo "$f"; return; }
  done
  echo "no UEFI firmware (set EDK2_CODE)" >&2; return 1
}
# probe OUT PACKAGE: a static test program for the guest.
probe() { ( cd "$ROOT" && GOOS=linux GOARCH=$ARCH CGO_ENABLED=0 go build -trimpath -o "$1" "./$2" ); }
# The empty UEFI variable store. Homebrew's QEMU has none for x86-64: there
# it is made by scripts/ovmf-vars.py, as the firmware formats one. QEMU 11.1 and earlier call it edk2-arm-vars.fd.
edk2_vars() {
  local d f; d="$(dirname "$(command -v "$QEMU")")/../share/qemu"
  if [ $ARCH = amd64 ] && [ -z "${EDK2_VARS:-}" ]; then
    f="$BUILD/ovmf-vars.fd"; [ -f "$f" ] || { python3 -I "$ROOT/scripts/ovmf-vars.py" "$f.$$" && mv "$f.$$" "$f"; }
    echo "$f"; return
  fi
  for f in "${EDK2_VARS:-}" "$d/edk2-aarch64-vars.fd" "$d/edk2-arm-vars.fd"; do
    [ -n "$f" ] && [ -f "$f" ] && { echo "$f"; return; }
  done
  echo "no UEFI variable store (set EDK2_VARS)" >&2; return 1
}

# lock DIR: the package lock of this architecture in tests/DIR.
lock() { local s=""; [ $ARCH = arm64 ] || s=".$ARCH"; echo "$ROOT/tests/$1/packages$s.lock"; }

# clone FROM TO: copy a disk image. An APFS clone where there is one: cp of
# a sparse image of 256 MB was seen to take minutes of CPU time on macOS.
clone() { cp -c "$1" "$2" 2>/dev/null || cp "$1" "$2"; }

# fatck IMAGE: check a FAT volume without changing it (macOS or dosfstools).
fatck() { if [ -x /sbin/fsck_msdos ]; then /sbin/fsck_msdos -n "$1"; else /usr/sbin/fsck.vfat -n "$1"; fi; }

# For the EXIT trap of a test suite with its run in $out: what a run that passed leaves behind goes, and what older
# runs of the same suite kept because they failed (scripts/sweep.sh).
swept() {
  local rc=$? d old=()
  [ -n "${out:-}" ] && [ -d "$out" ] || return $rc
  for d in "${out%-*}"-2*; do [ "$d" = "$out" ] || [ ! -d "$d" ] || old+=("$d"); done
  MIN=120 "$ROOT/scripts/sweep.sh" ${old[@]+"${old[@]}"} >&2 || true
  [ $rc != 0 ] || "$ROOT/scripts/sweep.sh" "$out" >&2 || true
  return $rc
}
