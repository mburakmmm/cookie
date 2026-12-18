#!/usr/bin/env bash
# Prove the pinned GOROOT is byte-identical to the verified official archive.
. "$(dirname "$0")/common.sh"
arc="$ROOT/.toolchain/dl/$GO_ARCHIVE"
echo "$GO_ARCHIVE_SHA256  $arc" | shasum -a 256 -c - >/dev/null
tmp="$(mktemp -d)"; trap 'chmod -R u+w "$tmp"; rm -rf "$tmp"' EXIT
tar -C "$tmp" -xzf "$arc"
if diff -rq "$tmp/go" "$GOROOT" >/dev/null; then
  echo "verify-goroot: PASS ($GOROOT identical to $GO_ARCHIVE, sha256 $GO_ARCHIVE_SHA256)"
else
  echo "verify-goroot: FAIL (GOROOT differs from official archive)"; diff -rq "$tmp/go" "$GOROOT" | head; exit 1
fi
