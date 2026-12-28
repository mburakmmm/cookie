#!/usr/bin/env bash
# Formats an existing image file as FAT with macOS's newfs_msdos,
# or on Linux with mkfs.vfat. TOOL=newfs_exfat: as exFAT; fsck_exfat with
# MKFAT_ATTACH=1 checks one (both only on macOS).
# Usage: mkfat.sh IMAGE newfs_msdos-options...
# The newfs_msdos of macOS 15 refuses regular files ("Cannot get partition
# offset"): there the image is attached as a raw disk (hdiutil, not
# mounted), formatted through the device and detached. MKFAT_ATTACH=1
# forces that way.
set -euo pipefail
img="${1:?usage: mkfat.sh IMAGE options...}"; shift; tool=/sbin/${TOOL:-newfs_msdos}
if [ ! -x /sbin/newfs_msdos ]; then # Linux: the same layout with dosfstools
  o=()
  while [ $# -gt 1 ]; do case $1 in
    -F) o+=(-F "$2") ;; -c) o+=(-s "$2") ;; -S) o+=(-S "$2") ;; -h) h=$2 ;; -u) o+=(-g "$h/$2") ;;
    -o) [ "$2" = 0 ] ;; -s) kb=$(($2 / 2)) ;; -v) o+=(-n "$2") ;; -I) o+=(-i "${2#0x}") ;;
    *) echo "mkfat: option $1" >&2; exit 1 ;; esac; shift 2; done
  exec /usr/sbin/mkfs.vfat "${o[@]}" "$img" "$kb" > /dev/null
fi
if [ "${MKFAT_ATTACH:-0}" != 1 ] && err=$("$tool" "$@" "$img" 2>&1 >/dev/null); then exit 0; fi
dev=$(hdiutil attach -nomount -imagekey diskimage-class=CRawDiskImage "$img" 2>/dev/null | awk 'NR==1 {print $1}')
case "$dev" in /dev/disk[0-9]*) ;; *) echo "mkfat: cannot attach $img (${err:-})" >&2; exit 1 ;; esac
rc=0; said=$("$tool" "$@" "${dev/disk/rdisk}" 2>&1) || { rc=$?; echo "$said" >&2; }
for i in 1 2 3 4 5; do hdiutil detach "$dev" >/dev/null 2>&1 && exit $rc; sleep 1; done
echo "mkfat: cannot detach $dev" >&2; exit 1
