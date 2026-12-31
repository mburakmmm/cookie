"""Compare an M03 differential run on Cookie with the Linux 6.12 reference.
Usage: diff-linux.py cookie.log linux.log. Only program output and the
"== RUN/STATUS" framing count; kernel/boot noise and "INFO " lines (measurements
that differ by nature, such as memory figures) are ignored. Exit 1 on any
difference."""
import re, sys

def runs(path):
    keep, out, cur = False, {}, None
    wd, pending = False, ""  # inside a "[watchdog]" dump; output cut by it
    for line in open(path, errors="replace").read().replace("\r", "").split("\n"):
        i = line.find("[watchdog] begin")
        if i >= 0:
            wd, pending = True, line[:i]
            continue
        if wd:
            # (a program may write meanwhile. The dump has no escape sequences
            # of its own: those are the program's, readline's before a prompt)
            pending += "".join(re.findall(r"\x1b\[[?0-9;]*[A-Za-z]", line))
            wd = not line.startswith("[watchdog] end")
            continue
        if pending:
            line, pending = pending + line, ""
        if cur is None and "== RUN " in line:  # (the firmware leaves its last line open)
            line = line[line.index("== RUN "):]
        if line.startswith("== RUN "):
            cur = line[7:]
            out[cur] = []
            continue
        if line.startswith("== STATUS ") and cur is not None:
            out[cur].append(line)
            cur = None
            continue
        if cur is not None and not re.match(r"^\[(shim|linux|run\.sh)\]|^M00 TEST |^COOKIE-|^\[ *[0-9]+\.[0-9]+\] |^\t|^goroutine |^main\.|^created by |^cookie/|^syscall\.|^runtime\.|^qemu-system|^TIMING |^INFO ", line) and line:
            out[cur].append(line)
    return out

c, l = runs(sys.argv[1]), runs(sys.argv[2])
bad = 0
for name in l:
    if name not in c:
        print("MISSING on Cookie:", name); bad += 1; continue
    if c[name] != l[name]:
        bad += 1
        print("DIFF", name)
        for a, b in zip(c[name] + [""] * len(l[name]), l[name] + [""] * len(c[name])):
            if a != b:
                print("  cookie:", a); print("  linux: ", b)
lines = sum(len(v) for v in l.values())
print("DIFF-LINUX programs=%d compared_lines=%d differences=%d" % (len(l), lines, bad))
sys.exit(1 if bad else 0)
