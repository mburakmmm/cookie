#!/usr/bin/env bash
# Copy a gate run's compact evidence into docs/<milestone>/evidence/ for the
# repository (full raw logs stay in artifacts/logs/, which is not committed).
# Usage: scripts/evidence.sh <milestone> <artifacts/logs/run-dir> [extra log names...]
. "$(dirname "$0")/common.sh"
ms=$1; run=$2; shift 2
dst="$ROOT/docs/$ms/evidence"
rm -rf "$dst"; mkdir -p "$dst"
for f in summary.txt timing.txt sha256.txt env.txt *.manifest.json "$@"; do
  for src in "$run"/$f; do
    [ -f "$src" ] || continue
    sed -e "s#$ROOT/##g" -e "s#$HOME#~#g" "$src" > "$dst/$(basename "$src")"
  done
done
echo "source run: $(basename "$run")" > "$dst/README"
ls "$dst"
