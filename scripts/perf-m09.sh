#!/usr/bin/env bash
# M13 measurement: the Debian scenarios on Linux 6.12 and on Cookie, one after
# the other, same disk and QEMU profile; seconds of the guest per scenario.
# Meant for a real CPU (ACCEL=hvf|kvm CPU=host).
#   perf-m09.sh OUTDIR [cookie|linux]...   (ONLY, SMP, KARGS as m09run.sh)
# A kernel left out is taken from an earlier run in OUTDIR.
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
out=${1:?usage: perf-m09.sh OUTDIR [cookie|linux]...}; shift; [ $# -gt 0 ] || set -- linux cookie
for k; do "$ROOT/scripts/m09run.sh" "$out" "$k" < /dev/null || true; done
python3 -I - "$out" <<'P'
import os, re, sys
def times(k):
    t, p = {}, os.path.join(sys.argv[1], k + ".log")
    for l in open(p, errors="replace") if os.path.exists(p) else ():
        m = re.match(r"== TIME (\S+) start=([\d.]+) end=([\d.]+)", l.strip())
        if m: t[m[1]] = float(m[3]) - float(m[2])
    return t
l, c = times("linux"), times("cookie")
for n in sorted(set(l) | set(c)):
    print(f"{n:16}" + "".join(f"{t[n]:9.2f}" if n in t else "        -" for t in (l, c)) + (f"{c[n]/max(l[n], .01):7.1f}x" if n in l and n in c else ""))
b = set(l) & set(c)
if b: print(f"{'total':16}{sum(l[n] for n in b):9.2f}{sum(c[n] for n in b):9.2f}{sum(c[n] for n in b)/sum(l[n] for n in b):7.1f}x")
P
