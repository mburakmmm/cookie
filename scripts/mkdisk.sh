#!/usr/bin/env bash
# Make the M06 ext2 disk image: 32 MiB, 4 KiB blocks, rev 1 without
# resize_inode/dir_index, seeded from tests/m06/seed, with a fixed UUID, hash
# seed and time so that every run starts from the same bytes.
# Usage: mkdisk.sh OUT.img. Needs Homebrew e2fsprogs (mke2fs).
. "$(dirname "$0")/common.sh"
E2="${E2FSPROGS:-/opt/homebrew/opt/e2fsprogs/sbin}"
out=$1
rm -f "$out"
E2FSPROGS_FAKE_TIME=1797000000 "$E2/mke2fs" -q -F -t ext2 -b 4096 -O ^resize_inode,^dir_index,^ext_attr \
  -U 6b6f6f63-6965-4d30-3600-000000000001 -E hash_seed=6b6f6f63-6965-4d30-3600-000000000002,root_owner=0:0 \
  -L cookie -d "$ROOT/tests/m06/seed" "$out" 32M
