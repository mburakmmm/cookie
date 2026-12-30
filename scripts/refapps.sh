#!/usr/bin/env bash
# The reference applications of M20: applications of GNOME, unmodified, out of
# Flathub by the commits of tests/m20/refapps/list, as single files for both
# architectures. Test input only; nothing of it is published. Needs the disk of
# scripts/mkflatpak.sh. refapps.sh OUT: OUT/{arm64,amd64}/ID-{new,old}-CPU.flatpak
# and OUT/files.txt with size and SHA-256.
. "$(dirname "$0")/common.sh"
E2="${E2FSPROGS:-/opt/homebrew/opt/e2fsprogs/sbin}"; out="${1:?the directory for the files}"; w="$BUILD/refs"
mkdir -p "$w" "$out/arm64" "$out/amd64"
if [ -z "${KEEP:-}" ]; then # (KEEP=1: the disk of the run before)
  rm -f "$w/refs.img"; "$E2/mke2fs" -q -F -t ext4 -O ^has_journal -d "$ROOT/tests/m20/refapps" "$w/refs.img" 700M
  bash "$ROOT/scripts/mkflatpak.sh" run - "$w/refs.img"
fi
"$E2/debugfs" -R 'cat /log' "$w/refs.img" 2> /dev/null > "$w/log"
! /usr/bin/grep FAILED "$w/log" || exit 1
while read -r id cpu _ when _; do
  a=arm64; [ "$cpu" = x86_64 ] && a=amd64
  f="$id-$when-$cpu.flatpak"; "$E2/debugfs" -R "dump /$f $out/$a/$f" "$w/refs.img" 2> /dev/null
  [ -s "$out/$a/$f" ] || { echo "no $f" >&2; exit 1; }
done < "$ROOT/tests/m20/refapps/list"
(cd "$out" && shasum -a 256 arm64/*.flatpak amd64/*.flatpak | while read -r h f; do echo "$h $(stat -f %z "$f") $f"; done) > "$out/files.txt"
awk '{n++; s+=$2} END {print n, "files,", int(s/1e6), "MB"}' "$out/files.txt"
