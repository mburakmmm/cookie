"""Feed console input to QEMU in step with the guest: wait until the serial
log contains a marker, then send bytes. Usage: feed.py FIFO LOG SCRIPT.
Script lines: "wait TEXT" or "send BYTES" (Python escapes, e.g. \\x03)."""
import os, sys, time
fifo, log, script = sys.argv[1:4]
out = open(fifo, "wb", buffering=0)
seen = 0
for line in open(script).read().splitlines():
    if not line.strip():
        continue
    op, arg = line.split(" ", 1)
    if op == "wait":
        deadline = time.time() + float(os.environ.get("FEED_WAIT", "3600"))  # serialised CI runs are slow
        while time.time() < deadline:
            try:
                data = open(log, "rb").read()
            except FileNotFoundError:
                data = b""
            i = data.find(arg.encode(), seen)
            if i >= 0:
                seen = i + len(arg)
                break
            time.sleep(0.05)
        else:
            sys.exit("feed: marker %r not seen" % arg)
        time.sleep(0.2)  # the guest is now blocked in read()
    elif op == "send":
        out.write(arg.encode().decode("unicode_escape").encode("latin-1"))
time.sleep(3600)  # keep stdin open until QEMU exits (killed by the caller)
