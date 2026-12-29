#!/usr/bin/env bash
# sweep.sh DIR...: what a test run leaves and nobody reads again: disk images,
# firmware variables, initramfs archives and the programs built for the guest.
# Logs, results and pictures stay. MIN=N: only files older than N minutes.
# Only below artifacts/ and build/ of a checkout; follows no links.
# The suites call it (gatelib.sh): a run that passed is swept when it ends, one
# that failed when its suite runs the next time. KEEP=1 keeps everything.
set -euo pipefail
[ -z "${KEEP:-}" ] || exit 0
for d in "$@"; do
  [ -d "$d" ] || continue
  d=$(cd "$d" && pwd -P)
  case $d in */artifacts/logs/*|*/build/*/*) ;; *) echo "sweep: not a place of test runs: $d" >&2; exit 1 ;; esac
  python3 -I - "$d" "${MIN:-0}" <<'P'
import os, sys, time
top, before = sys.argv[1], time.time() - 60 * float(sys.argv[2])
ends = (".img", ".fd", ".efi", ".esp", ".root", ".cpio", ".elf", ".iso")
n = size = 0
for at, _, files in os.walk(top):
    for f in files:
        p = os.path.join(at, f)
        try:
            s = os.lstat(p)
            if os.path.islink(p) or not os.path.isfile(p) or s.st_mtime > before:
                continue
            if not f.endswith(ends):
                with open(p, "rb") as h:
                    if h.read(4) != b"\x7fELF":
                        continue
            os.unlink(p)
        except FileNotFoundError:
            continue
        n, size = n + 1, size + s.st_blocks * 512
if n and size > 1 << 20:
    print(f"swept {os.path.basename(top)}: {n} files, {size >> 20} MB")
P
done
