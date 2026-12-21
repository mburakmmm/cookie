"""M07 Alpine inputs (ADR-0008): the pinned minirootfs and the dependency
closure of the extra packages, resolved from APKINDEX and locked by file
name and sha256 in tests/m07/packages.lock.

  alpine.py lock CACHE PKG...   resolve, download, (re)write the lock
  alpine.py fetch CACHE         download what the lock names, verify sha256
Packages already in the minirootfs (its /lib/apk/db/installed) are left out.
"""
import hashlib, io, os, sys, tarfile, urllib.request

REL = "3.21"
ARCH = "aarch64"
MINI = ("alpine-minirootfs-3.21.10-aarch64.tar.gz",
        "fc957a820e80660eec7c1dde2b619385f153f1c04d0eb537449eb6b6c24ba107")
BASE = f"https://dl-cdn.alpinelinux.org/alpine/v{REL}"
LOCK = os.path.join(os.path.dirname(__file__), "..", "tests", "m07", "packages.lock")

def get(url, path):
    if not os.path.exists(path):
        with urllib.request.urlopen(url) as r, open(path + ".part", "wb") as f:
            f.write(r.read())
        os.rename(path + ".part", path)
    return path

def sha256(path):
    return hashlib.sha256(open(path, "rb").read()).hexdigest()

def minirootfs(cache):
    p = get(f"{BASE}/releases/{ARCH}/{MINI[0]}", os.path.join(cache, MINI[0]))
    if sha256(p) != MINI[1]:
        sys.exit("alpine: minirootfs sha256 mismatch")
    return p

def parse_index(data):
    pk = []
    for block in data.decode().split("\n\n"):
        e = {}
        for line in block.splitlines():
            if len(line) > 2 and line[1] == ":":
                e[line[0]] = line[2:]
        if "P" in e:
            pk.append(e)
    return pk

def index(cache, repo):
    p = get(f"{BASE}/{repo}/{ARCH}/APKINDEX.tar.gz", os.path.join(cache, f"APKINDEX-{repo}.tar.gz"))
    with tarfile.open(p) as t:
        return parse_index(t.extractfile("APKINDEX").read())

def installed(mini):
    with tarfile.open(mini) as t:
        db = t.extractfile("./lib/apk/db/installed").read().decode()
    names, provides = set(), set()
    for block in db.split("\n\n"):
        for line in block.splitlines():
            if line.startswith("P:"):
                names.add(line[2:])
            if line.startswith("p:"):
                provides.update(x.split("=")[0] for x in line[2:].split())
    return names, provides

def lock(cache, want):
    mini = minirootfs(cache)
    have, haveprov = installed(mini)
    pk = [(r, e) for r in ("main", "community") for e in index(cache, r)]
    by_name, by_prov = {}, {}
    for r, e in pk:
        by_name.setdefault(e["P"], (r, e))
        for p in e.get("p", "").split():
            by_prov.setdefault(p.split("=")[0], (r, e))
    out, seen = [], set()
    todo = list(want)
    while todo:
        d = todo.pop()
        if d.startswith("!"):
            continue
        name = d.split("=")[0].split(">")[0].split("<")[0].split("~")[0]
        if name in have or name in haveprov:
            continue
        ent = by_name.get(name) or by_prov.get(name)
        if ent is None:
            sys.exit(f"alpine: cannot resolve {d!r}")
        r, e = ent
        if e["P"] in seen or e["P"] in have:
            continue
        seen.add(e["P"])
        out.append((r, e["P"], e["V"]))
        todo.extend(e.get("D", "").split())
    # install_if (i:): apk also installs a package once everything it names
    # is present (python3-pycache-pyc0 for python3); add those, to a fixpoint.
    def present(dep):
        name = dep.split("=")[0]
        return name in have or name in haveprov or any(n == name for _, n, _ in out)
    while True:
        added = False
        for r, e in pk:
            cond = e.get("i", "").split()
            if cond and e["P"] not in seen and e["P"] not in have and all(present(c) for c in cond):
                seen.add(e["P"])
                out.append((r, e["P"], e["V"]))
                for d in e.get("D", "").split():
                    n = d.split("=")[0].split(">")[0].split("<")[0].split("~")[0]
                    if not d.startswith("!") and not present(n):
                        ent = by_name.get(n) or by_prov.get(n)
                        if ent and ent[1]["P"] not in seen:
                            seen.add(ent[1]["P"])
                            out.append((ent[0], ent[1]["P"], ent[1]["V"]))
                added = True
        if not added:
            break
    lines = []
    for r in sorted({r for r, _, _ in out}):  # the signed index apk resolves against
        f = f"APKINDEX-{r}.tar.gz"
        lines.append(f"{r} {f} {sha256(os.path.join(cache, f))}")
    for r, n, v in sorted(out, key=lambda x: x[1]):
        f = f"{n}-{v}.apk"
        p = get(f"{BASE}/{r}/{ARCH}/{f}", os.path.join(cache, f))
        lines.append(f"{r} {f} {sha256(p)}")
    with open(LOCK, "w") as fh:
        fh.write(f"# Alpine {REL} {ARCH} packages for M07 (scripts/alpine.py lock); minirootfs {MINI[0]} {MINI[1]}\n")
        fh.write("\n".join(lines) + "\n")
    print(f"{len(lines)} packages locked")

def fetch(cache):
    minirootfs(cache)
    files = []
    for line in open(LOCK):
        if line.startswith("#") or not line.strip():
            continue
        r, f, h = line.split()
        url = f"{BASE}/{r}/{ARCH}/" + ("APKINDEX.tar.gz" if f.startswith("APKINDEX-") else f)
        p = get(url, os.path.join(cache, f))
        if sha256(p) != h:
            sys.exit(f"alpine: sha256 mismatch for {f} (upstream moved on: re-run 'alpine.py lock' and re-validate)")
        files.append(f"{r}={p}")
    print("\n".join(files))

if __name__ == "__main__":
    cache = sys.argv[2]
    os.makedirs(cache, exist_ok=True)
    if sys.argv[1] == "lock":
        lock(cache, sys.argv[3:])
    else:
        fetch(cache)
