#!/usr/bin/env bash
# M07.5 measurement: the M07 Alpine scenarios on Cookie and on Linux 6.12,
# same QEMU profile (TCG, SMP=2 unless set), same fresh disk, one boot at a
# time (no parallel load). Two boots per kernel (install, then persisted).
# Output: artifacts/logs/perf-<stamp>/{cookie,linux}-b{1,2}.log, perf.txt
# (per-scenario seconds from /proc/uptime "== TIME" lines, and the totals).
# macOS: run under caffeinate so host sleep does not stretch guest time.
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/.." && pwd)
. "$ROOT/scripts/common.sh"
out="$ROOT/artifacts/logs/perf-$(date -u +%Y%m%dT%H%M%SZ)"; mkdir -p "$out"
export SMP="${SMP:-2}" NETFWD=",guestfwd=tcp:10.0.2.100:80-cmd:$ROOT/tests/m07/host-peer.sh"
feed="$ROOT/tests/m07/feed.txt"
E2="${E2FSPROGS:-/opt/homebrew/opt/e2fsprogs/sbin}"
kernels="cookie linux"; [ -n "${COOKIE_ONLY:-}" ] && kernels=cookie
for k in $kernels; do
  img="$out/$k.img"; "$ROOT/scripts/mkalpinedisk.sh" "$img" >/dev/null
  for b in 1 2; do
    t0=$(python3 -I -c 'import time;print(time.time())')
    if [ $k = cookie ]; then
      TIMEOUT=900 FEED="$feed" DISK="$img" NET=1 RNG=1 LOG="$out/$k-b$b.log" "$ROOT/scripts/run.sh" m07 ${PROF:+shim.prof=1} ${KARGS:-} >/dev/null 2>&1 || true
    else
      l=$(FEED="$feed" DISK="$img" NET=1 "$ROOT/scripts/linux-ref.sh" m07 2>>"$out/linux-ref.err") && cp "$l" "$out/$k-b$b.log"
    fi
    python3 -I -c "import time;print('$k-b$b wall_s=%.1f' % (time.time()-$t0))" >> "$out/wall.txt"
    LC_ALL=C "$E2/e2fsck" -fn "$img" > "$out/$k-b$b.fsck" 2>&1 && echo "$k-b$b e2fsck clean" >> "$out/wall.txt" || echo "$k-b$b E2FSCK ERRORS" >> "$out/wall.txt"
  done
  rm -f "$img"
done
python3 -I - "$out" > "$out/perf.txt" <<'EOF'
import re, sys, os
out = sys.argv[1]
def times(path):
    t = {}
    for line in open(path, errors="replace"):
        m = re.match(r"== TIME (\S+) start=([\d.]+) end=([\d.]+)", line.strip())
        if m:
            t[m.group(1)] = float(m.group(3)) - float(m.group(2))
    return t
wall = dict(l.split()[0:2] for l in open(os.path.join(out, "wall.txt")) if "wall_s=" in l)
for b in (1, 2):
    lp = os.path.join(out, f"linux-b{b}.log")
    c = times(os.path.join(out, f"cookie-b{b}.log")); l = times(lp) if os.path.exists(lp) else {}
    print(f"boot {b}: scenario cookie_s linux_s ratio")
    for name in sorted(set(c) | set(l)):
        cs, ls = c.get(name), l.get(name)
        r = f"{cs/ls:.2f}" if cs and ls else "-"
        f = lambda v: f"{v:8.2f}" if v is not None else f"{'-':>8}"
        print(f"  {name:18} {f(cs)} {f(ls)} {r:>6}")
    tc, tl = sum(c.values()), sum(l.values())
    print(f"  {'TOTAL':18} {tc:8.2f} {tl:8.2f} {tc/tl if tl else 0:6.2f}")
    print(f"  wall: cookie {wall.get(f'cookie-b{b}','?')} linux {wall.get(f'linux-b{b}','?')}")
EOF
cat "$out/perf.txt"; grep e2fsck -i "$out/wall.txt"
grep -h '^\[perf\]' "$out/cookie-b1.log" | head -30 | tr -d '\r'
[ -n "${PROF:-}" ] && python3 -I "$ROOT/scripts/prof.py" "$out/cookie-b2.log" "$BUILD/kernel-m00.elf" go > "$out/prof-b2.txt" && head -60 "$out/prof-b2.txt"
echo "logs=$out"
