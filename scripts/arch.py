"""M11 inputs: unmodified packages of Arch Linux (ARCH=amd64: the archive's
state of a day) and Arch Linux ARM (arm64: today's), locked by path and
sha256 in tests/m11/arch/packages.lock (packages.amd64.lock).

  arch.py lock CACHE PKG...   resolve from the package lists, write the lock
  arch.py size CACHE PKG...   resolve only: package count and size
  arch.py closure CACHE PKG.. the files of these packages and what they need
  arch.py fetch CACHE         download what the lock names and its signatures

The lock's hashes come from the lists; the signatures are checked by pacman
itself, against the distribution's keyring, when the packages are installed.
Arch Linux ARM keeps no old packages: what has left its mirror is only in the
cache."""
import hashlib, os, re, sys, tarfile, urllib.error, urllib.parse, urllib.request
from concurrent.futures import ThreadPoolExecutor

ARCH = os.environ.get("ARCH", "arm64")
BASE = {"amd64": "https://archive.archlinux.org/repos/2026/12/01/{r}/os/x86_64", "arm64": "http://mirror.archlinuxarm.org/aarch64/{r}"}[ARCH]
SET = os.environ.get("SET", "arch")  # another one: only what is not in the first (tests/m11/SET)
AT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "tests", "m11")
NAME = "packages.lock" if ARCH == "arm64" else f"packages.{ARCH}.lock"
LOCK = os.path.join(AT, SET, NAME)
MORE = "lua54 jq oniguruma".split()  # not installed: the tests do that (+ in the lock)
LIMIT = 1000 << 20  # of an architecture; one file: 500 MB


def get(url, path):
    if not os.path.exists(path):
        for again in range(3):
            try:
                with urllib.request.urlopen(url, timeout=60) as r, open(path + ".part", "wb") as f:
                    while b := r.read(1 << 20):
                        f.write(b)
                break
            except (TimeoutError, ConnectionError):
                if again == 2:
                    raise
        os.rename(path + ".part", path)
    return path


def sha256(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        while b := f.read(1 << 20):
            h.update(b)
    return h.hexdigest()


def lists(cache):
    out, prov = {}, {}
    for repo in "core", "extra":
        with tarfile.open(get(f"{BASE.format(r=repo)}/{repo}.db", f"{cache}/{repo}.db")) as t:
            raw = {}
            for m in t:
                if not m.name.endswith(("/desc", "/depends")):
                    continue
                raw.setdefault(m.name.split("/")[0], []).append(t.extractfile(m).read().decode())
            for texts in raw.values():  # (Arch Linux ARM still has the dependencies in a file of their own)
                e = {k: v.split("\n") for k, v in re.findall(r"%([A-Z0-9]+)%\n(.*?)\n\n", "\n".join(texts) + "\n", re.S)}
                n = e["NAME"][0]
                if n in out:
                    continue
                e["repo"] = repo
                out[n] = e
                for p in e.get("PROVIDES", []):
                    prov.setdefault(re.split("[<>=]", p)[0], []).append(n)
    return out, prov


def resolve(cache, want):
    pk, prov = lists(cache)
    todo, have = list(want), {}
    while todo:
        n = re.split("[<>=]", todo.pop(0))[0]
        if n in have or any(n in [re.split("[<>=]", p)[0] for p in e.get("PROVIDES", [])] for e in have.values()):
            continue
        if n not in pk:
            if n not in prov:
                sys.exit(f"arch: no package {n}")
            n = min(prov[n], key=lambda p: (p not in want, p))
        have[n] = pk[n]
        todo += pk[n].get("DEPENDS", [])
    return have


def main():
    cmd, cache = sys.argv[1:3]
    os.makedirs(cache, exist_ok=True)
    if cmd == "closure":  # the files of the named ones and what they need
        file = {l.split()[0]: l.split()[3] for l in open(LOCK) if l[0] != "#"}
        print("\n".join(f"{cache}/{file[n]}" for n in resolve(cache, sys.argv[3:])))
        return
    if cmd != "fetch":
        have = resolve(cache, sys.argv[3:])
        if SET != "arch":
            first = {l.split()[0]: l.split()[1] for l in open(os.path.join(AT, "arch", NAME)) if l[0] not in "#+"}
            old = [n for n in have if n in first and first[n] != have[n]["VERSION"][0]]
            if old:
                print("other versions on the disk:", *old)
            have = {n: e for n, e in have.items() if n not in first}
        size = sum(int(e["CSIZE"][0]) for e in have.values())
        big = max(have.values(), key=lambda e: int(e["CSIZE"][0]))
        print(f"{len(have)} packages, {size / 1e6:.0f} MB to download, {sum(int(e['ISIZE'][0]) for e in have.values()) >> 20} MiB installed; largest {big['NAME'][0]} {int(big['CSIZE'][0]) / 1e6:.0f} MB")
        if size > LIMIT or int(big["CSIZE"][0]) > 500e6:
            sys.exit("arch: more than agreed")
        if cmd == "lock":
            day = max(int(e["BUILDDATE"][0]) for e in have.values())
            with open(LOCK, "w") as f:
                f.write(f"# {'Arch Linux, archive of 2026-12-01' if ARCH == 'amd64' else 'Arch Linux ARM'} (newest built {day}); scripts/arch.py lock CACHE {' '.join(sys.argv[3:])}\n")
                for n in sorted(have):
                    e = have[n]
                    f.write(f"{n} {e['VERSION'][0]} {e['repo']} {e['FILENAME'][0]} {e['SHA256SUM'][0]}\n")
                for n in MORE if SET == "arch" else []:
                    e = lists(cache)[0][n]
                    f.write(f"+{n} {e['VERSION'][0]} {e['repo']} {e['FILENAME'][0]} {e['SHA256SUM'][0]}\n")
        return
    rows = [l.split() for l in open(LOCK) if l[0] != "#"]

    def one(r):
        name, _, repo, file, want = r
        dst = os.path.join(cache, file)
        url = f"{BASE.format(r=repo)}/{urllib.parse.quote(file)}"
        get(url, dst)
        if sha256(dst) != want:
            os.unlink(dst)
            raise SystemExit(f"arch: sha256 mismatch for {file}")
        get(url + ".sig", dst + ".sig")
        return f"{name} {dst}"
    with ThreadPoolExecutor(6) as ex:
        print("\n".join(ex.map(one, rows)))


main()
