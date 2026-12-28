"""m14dev.py OUT [cookie] [linux]: the devices in /sys and their uevents
(tests/m14/devices, x86-64) on Cookie and on Linux 6.12, with USB devices that
are unplugged and plugged in again. Env: as for m14usb.py. Exit 1 on a
difference."""
import difflib, os, re, subprocess, sys, threading
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import m14usb, m10abi  # (the first says which machine)


def main():
    out = os.path.abspath(sys.argv[1])
    os.makedirs(out, exist_ok=True)
    prog = os.path.join(out, "devices")
    subprocess.run(["go", "build", "-trimpath", "-o", prog, "./tests/m14/devices"], cwd=m10abi.ROOT, check=True, env=dict(os.environ, GOOS="linux", GOARCH="amd64", CGO_ENABLED="0"))
    ts = [threading.Thread(target=m14usb.boot, args=(k, out, prog)) for k in sys.argv[2:] or ["cookie", "linux"]]
    [t.start() for t in ts]
    [t.join() for t in ts]
    logs = {}
    for k in "cookie", "linux":
        lines = m10abi.section("%s/%s.log" % (out, k))
        if lines is None:
            sys.exit("m14dev: the run on %s is missing or did not finish" % k)
        # (the controller's place is the machine's; SCSI hosts are counted on)
        logs[k] = [re.sub(r"0000:00:\d\d\.0", "PCI", l) for l in lines if not l.startswith("[usb]") and l]
    diff = [l for l in difflib.unified_diff(logs["linux"], logs["cookie"], "linux", "cookie", lineterm="", n=0) if not l.startswith(("---", "+++"))]
    open(out + "/diff.txt", "w").write("\n".join(diff) + "\n")
    print("\n".join(diff[:90]))
    n = sum(l.startswith(("add@", "remove@")) for l in logs["linux"])
    print("uevents=%d lines=%d differences=%d" % (n, len(logs["linux"]), len(diff)))
    sys.exit(bool(diff) or n < 20)


if __name__ == "__main__":
    main()
