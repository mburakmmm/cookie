#!/usr/bin/env bash
# What is given to others: the kernel without the test programs, in
# build/release. Needs the pinned Go toolchain, clang and ld.lld; none of
# the test inputs (Alpine, musl) and no network.
. "$(dirname "$0")/common.sh"
mkdir -p "$BUILD/release"
CLANG="$CLANG" LLD="$LLD" TAGS=nopayload COMMIT=$(git -C "$ROOT" rev-parse HEAD 2>/dev/null || echo unknown) "$ROOT/scripts/image.sh" "$BUILD/release"
