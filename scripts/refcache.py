"""What the reference Linux said, kept: it is the same kernel, disk and test
every time, so quick and gate need not start it again (REF_CACHE=1, set by
tier.sh). full, deep and a suite called by itself start it always.

  refcache.py NAME PART...   prints the file for this run of Linux

A PART is f:PATH (a file, or all files below a directory, by content), s:PATH
(a large image, by size and time of change) or any text. The file exists only
if such a run was complete and Cookie said the same; whoever runs Linux puts it there with
put(). Change a test, a script or the kernel package and the name changes."""
import hashlib, os, shutil, subprocess, sys

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))


def _below(p):
    if os.path.isfile(p):
        return [p]
    return sorted(os.path.join(d, f) for d, _, fs in os.walk(p) for f in fs)


def path(name, parts):
    arch = os.environ.get("ARCH", "arm64")
    build = os.environ.get("BUILD") or os.path.join(ROOT, "build", *(["amd64"] if arch == "amd64" else []))
    h = hashlib.sha256()
    qemu = os.environ.get("QEMU") or ("qemu-system-x86_64" if arch == "amd64" else "qemu-system-aarch64")
    parts = [arch, subprocess.run([qemu, "--version"], capture_output=True, text=True, check=True).stdout, "f:" + __file__] + list(parts)
    for p in parts:
        if p[:2] == "f:":
            for f in _below(p[2:]):
                b = open(f, "rb").read()
                h.update(b"%s %d\0" % (os.path.relpath(f, ROOT).encode(), len(b)) + b)
        elif p[:2] == "s:":
            st = os.stat(p[2:])
            h.update(b"%s %d %d\0" % (os.path.basename(p).encode(), st.st_size, st.st_mtime_ns))
        else:
            h.update(p.encode() + b"\0")
    return os.path.join(build, "ref-cache", "%s-%s.log" % (name, h.hexdigest()[:24]))


def get(name, parts, to):
    """The kept log goes to the file `to`; False if there is none."""
    if os.environ.get("REF_CACHE") != "1":
        return False
    p = path(name, parts)
    if not os.path.exists(p):
        return False
    shutil.copy(p, to)
    return True


def put(name, parts, log):
    if os.environ.get("REF_CACHE") != "1":
        return
    p = path(name, parts)
    os.makedirs(os.path.dirname(p), exist_ok=True)
    shutil.copy(log, p + ".%d" % os.getpid())
    os.rename(p + ".%d" % os.getpid(), p)


if __name__ == "__main__":
    print(path(sys.argv[1], sys.argv[2:]))
