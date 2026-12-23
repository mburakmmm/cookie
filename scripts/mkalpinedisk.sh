#!/usr/bin/env bash
# Make the M07 disk: the composed Alpine root tar written into a 256 MiB
# ext2 image, with owners, modes and times from the tar (scripts/tar2ext2.py).
# ROOTSET=m07h SIZE=1G: the M07H root (wider package set, hardening workloads).
# FSTYPE=ext4: mke2fs's ext4 defaults (journal, extents, 64bit, flex_bg,
# metadata_csum, ...) instead of the plain ext2 profile.
. "$(dirname "$0")/common.sh"
E2="${E2FSPROGS:-/opt/homebrew/opt/e2fsprogs/sbin}"
out=$1
# The unpacked tree and the debugfs script are made once by scripts/build.sh
# and only read here, so several disks can be made at the same time.
set_="${ROOTSET:-m07}"; size="${SIZE:-256M}"
tmp="$BUILD/$set_/root.d"
[ -d "$tmp" ] && [ -f "$BUILD/$set_/owners.debugfs" ] || { echo "mkalpinedisk: run scripts/build.sh" >&2; exit 1; }
err=$(mktemp "$BUILD/$set_/debugfs.XXXXXX")
trap 'rm -f "$err"' EXIT
rm -f "$out"
fs="${FSTYPE:-ext2}"; feat=(-O ^resize_inode,^dir_index,^ext_attr)
[ "$fs" = ext4 ] && feat=(-O has_journal)
E2FSPROGS_FAKE_TIME=1797000000 "$E2/mke2fs" -q -F -t "$fs" -b 4096 "${feat[@]}" \
  -U 6b6f6f63-6965-4d30-3700-000000000001 -E hash_seed=6b6f6f63-6965-4d30-3700-000000000002 \
  -L alpine -d "$tmp" "$out" "$size"
E2FSPROGS_FAKE_TIME=1797000000 "$E2/debugfs" -w -f "$BUILD/$set_/owners.debugfs" "$out" >/dev/null 2>"$err"
if grep -v '^debugfs ' "$err" | grep -q .; then cat "$err" >&2; exit 1; fi
LC_ALL=C "$E2/e2fsck" -fn "$out" >/dev/null
