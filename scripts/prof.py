#!/usr/bin/env python3
"""Symbolise the shim sampling profiler ("[prof]" lines, shim.prof=1).

Usage: scripts/prof.py LOG KERNEL_ELF [GO]
Prints where the CPUs were (idle / EL0 user / EL1 runtime domain), then the
runtime-domain samples by function and by package (go tool addr2line).
"""
import collections, re, subprocess, sys

log, elf = sys.argv[1], sys.argv[2]
go = sys.argv[3] if len(sys.argv) > 3 else "go"
head, pcs = None, {}
for line in open(log, errors="replace"):
    line = line.strip()
    m = re.match(r"\[prof\] hz=(\d+) idle=(\d+) user=(\d+) kernel=(\d+) lost=(\d+)", line)
    if m:
        head = [int(x) for x in m.groups()]
    m = re.match(r"\[prof\] pc=0x([0-9a-f]+) n=(\d+)", line)
    if m:
        pcs[int(m.group(1), 16)] = int(m.group(2))
if head is None:
    sys.exit("no [prof] header in log (boot with shim.prof=1)")
hz, idle, user, kern, lost = head
tot = idle + user + kern
print(f"samples={tot} ({tot/hz:.1f} CPU-s at {hz} Hz): idle {100*idle/tot:.1f}%  EL0 user {100*user/tot:.1f}%  "
      f"EL1 runtime domain {100*kern/tot:.1f}%  (unrecorded PCs: {lost})")
addrs = sorted(pcs)
out = subprocess.run([go, "tool", "addr2line", elf], input="".join(f"0x{a:x}\n" for a in addrs),
                     capture_output=True, text=True, check=True).stdout.splitlines()
fn = collections.Counter(); pkg = collections.Counter()
for i, a in enumerate(addrs):
    name = out[2 * i] if 2 * i < len(out) else "?"
    fn[name] += pcs[a]
    p = name.split("(")[0]
    p = p.rsplit("/", 1)
    base = p[-1].split(".")[0]
    pkg[(p[0] + "/" if len(p) > 1 else "") + base] += pcs[a]
print("\nby package (share of all samples):")
for name, n in pkg.most_common(15):
    print(f"  {100*n/tot:5.1f}%  {n:7}  {name}")
print("\nby function:")
for name, n in fn.most_common(40):
    print(f"  {100*n/tot:5.1f}%  {n:7}  {name}")
