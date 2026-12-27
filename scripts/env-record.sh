#!/usr/bin/env bash
# Record the development environment for milestone evidence.
. "$(dirname "$0")/common.sh"
out="${1:-$ROOT/artifacts/env.txt}"
mkdir -p "$(dirname "$out")"
{
  echo "date: $(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "host: $(uname -sm) $(sw_vers -productVersion 2>/dev/null | sed "s/^/macOS /")"
  echo "go: $(go version) GOROOT=${GOROOT#"$ROOT"/}"
  echo "go archive: $GO_ARCHIVE sha256=$GO_ARCHIVE_SHA256"
  echo "go target: GOOS=$GOOS GOARCH=$GOARCH $([ $ARCH = arm64 ] && echo "GOARM64=$GOARM64" || echo "GOAMD64=$GOAMD64") CGO_ENABLED=$CGO_ENABLED"
  echo "qemu: $("$QEMU" --version | head -1)"
  echo "qemu profile: -M $QEMU_MACHINE -cpu $QEMU_CPU -accel $QEMU_ACCEL -m $QEMU_MEM -smp $QEMU_SMP"
  echo "clang: $("$CLANG" --version | head -1)"
  echo "lld: $("$LLD" --version | head -1)"
  echo "rtk: $(rtk --version 2>/dev/null || echo missing)"
  echo "graphify: $(graphify --version 2>/dev/null || command -v graphify || echo missing)"
} > "$out"
cat "$out"
