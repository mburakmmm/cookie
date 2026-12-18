#!/usr/bin/env bash
# Install (if missing) and verify the pinned official Go toolchain.
. "$(dirname "$0")/common.sh"
mkdir -p "$ROOT/.toolchain/dl"
arc="$ROOT/.toolchain/dl/$GO_ARCHIVE"
if [ ! -f "$arc" ]; then
  curl -fsSLo "$arc" "$GO_ARCHIVE_URL"
fi
echo "$GO_ARCHIVE_SHA256  $arc" | shasum -a 256 -c -
if [ ! -x "$GOROOT/bin/go" ]; then
  tar -C "$ROOT/.toolchain" -xzf "$arc"
  chmod -R a-w "$GOROOT"
fi
v="$("$GOROOT/bin/go" env GOVERSION)"
[ "$v" = "$GO_VERSION" ] || { echo "toolchain: $v != $GO_VERSION" >&2; exit 1; }
echo "toolchain: $v verified ($GO_ARCHIVE sha256 ok, GOROOT read-only)"
