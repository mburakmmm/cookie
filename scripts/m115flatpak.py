"""m115flatpak.py OUT [STEP...]: the disk of the Flatpak trial (scripts/
mkflatpak.sh) on Cookie and on Linux 6.12: the steps of tests/m11/flatpak.
Writes what they print and the picture of the application's window; the
differences are for a person to read. Step 60-install takes the application
from Flathub again and wants NET=1. Env: as scripts/m11arch.py."""
import difflib, os, re, subprocess, sys, threading
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import m10abi, m11arch

R, B = m10abi.ROOT, m10abi.BUILD


def disk(path, only):
    src = B + "/flatpak/flatpak.img"
    if subprocess.run(["cp", "-c", src, path], stderr=subprocess.DEVNULL).returncode:
        subprocess.run(["cp", src, path], check=True)
    top = R + "/tests/m11/flatpak"
    busy = subprocess.run(["bash", R + "/scripts/userland.sh"], check=True, capture_output=True, text=True).stdout.split()[-1] + "/bin/busybox.static"
    l = ["mkdir /cookie", "mkdir /cookie/steps"]
    put = [(top + "/run", "/cookie/run"), (busy, "/cookie/busybox")]
    put += [(f"{top}/steps/{f}", "/cookie/steps/" + f) for f in sorted(os.listdir(top + "/steps")) if (f in only if only else f != "60-install")]
    for a, b in put:
        l += [f"write {a} {b}", f"sif {b} mode 0100755"]
    r = subprocess.run([m10abi.E2 + "/debugfs", "-w", "-f", "-", path], input="\n".join(l) + "\n", capture_output=True, text=True)
    bad = [x for x in r.stderr.splitlines() if not x.startswith("debugfs ")]
    if bad:
        sys.exit("m115flatpak: " + "\n".join(bad))


def one(kind, out, only):
    keep = os.unlink

    def last(p):  # before the disk goes: the picture
        if p.endswith(kind + ".img"):
            subprocess.run([m10abi.E2 + "/debugfs", "-R", f"dump /home/user/shot.png {out}/{kind}.png", p], capture_output=True)
        keep(p)
    return m11arch.boot(kind, out, only, last)


def main():
    out, only = os.path.abspath(sys.argv[1]), sys.argv[2:]
    os.makedirs(out, exist_ok=True)
    m11arch.disk, m11arch.FIRST = disk, "/cookie/run"
    kinds = os.environ.get("KINDS", "linux cookie").split()
    ts = [threading.Thread(target=one, args=(k, out, only)) for k in kinds]
    [t.start() for t in ts]
    [t.join() for t in ts]
    got = {}
    for k in kinds:
        l = m10abi.section(f"{out}/{k}.log")
        got[k] = l
        print(f"M11.5 {m10abi.ARCH} flatpak {k}: " + ("did not finish" if l is None else f"{len(l)} lines"))
    if all(got.get(k) for k in ("linux", "cookie")):
        d = list(difflib.unified_diff(got["linux"], got["cookie"], "linux", "cookie", lineterm="", n=0))
        print("\n".join(d))


if __name__ == "__main__":
    main()
