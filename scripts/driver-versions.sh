#!/usr/bin/env bash
# Each driver has a version of its own (const Version in its package), which
# the kernel log, /sys/module/<name>/version and Settings show. This lists
# them, and fails if a driver has changed since the last release without a
# new version. Tests do not count. Usage: driver-versions.sh [COMMIT] (the
# release to compare with; default: the newest tag v*).
set -euo pipefail
cd "$(dirname "$0")/.."
old=${1:-$(git tag --list 'v*' --sort=-v:refname | head -1)}
version() { sed -n 's/^const Version = "\(.*\)"$/\1/p'; }
bad=0
# name, and the directories that it is made of
while read -r name dirs; do
  dir=${dirs%% *}; now=$(cat "$dir"/*.go | version)
  [[ $now =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "FAIL $name: no version in $dir"; bad=1; continue; }
  was=; note=new
  if [ -n "$old" ] && [ -n "$(git ls-tree "$old" "$dir")" ]; then
    was=$(git grep -h '^const Version = ' "$old" -- "$dir" | version) || true
    if [ -z "$was" ]; then note="had none in $old"
    elif git diff --quiet "$old" -- $(printf '%s ' $dirs) ':!*_test.go' ':!*/testdata/*'; then note="as in $old"
    elif [ "$was" = "$now" ]; then echo "FAIL $name $now: changed since $old, and has the same version"; bad=1; continue
    else note="was $was in $old"; fi
  fi
  printf '%-9s %-8s %s\n' "$name" "$now" "$note"
done <<'L'
ahci kernel/ahci
nvme kernel/nvme
usb kernel/usb kernel/hid
ps2 kernel/ps2
touchpad kernel/touchpad kernel/hid
screen kernel/screen
intelnet kernel/intelnet
iwx kernel/iwx kernel/wlan
virtio kernel/virtio
i6300esb platform/i6300esb
amdfch platform/amdfch
amdtemp kernel/amdtemp
amdmic kernel/amdmic
hda kernel/hda
acpi kernel/acpi kernel/aml
backlight kernel/backlight
L
exit $bad
