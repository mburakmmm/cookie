"""M09 inputs: unmodified Debian 13 (trixie) packages of $ARCH (arm64 by
default, or amd64), resolved from the signed release list and locked by path
and sha256 in tests/m09/packages.lock (packages.amd64.lock).

  debian.py lock CACHE PKG...   verify the list's signature, resolve, write the lock
  debian.py size CACHE PKG...   resolve only: package count and download size
  debian.py fetch CACHE         download what the lock names, verify sha256

With DEBIAN_LOCK=<file> it is another lock, of only the named packages and
what they need, but for the ones given as -NAME (M10's Wayland clients).

The signature is checked with gpgv against the archive key, which is pinned
by fingerprint here. "fetch" needs no signature: the lock has the hashes;
packages that left the mirror come from snapshot.debian.org.
"""
import hashlib, lzma, os, re, subprocess, sys, urllib.request
from concurrent.futures import ThreadPoolExecutor

MIRROR = "https://deb.debian.org/debian"
SNAPSHOT = "https://snapshot.debian.org/archive/debian/{when}"
KEYS = {  # Debian Archive Automatic Signing Keys: primary fingerprints
    "https://ftp-master.debian.org/keys/archive-key-12.asc": "B8B80B5B623EAB6AD8775C45B7C5D7D6350947F8",
    "https://ftp-master.debian.org/keys/archive-key-13.asc": "04B54C3CDCA79751B16BC6B5225629DF75B188BD",
}
ARCH = os.environ.get("ARCH", "arm64")
LOCK = os.environ.get("DEBIAN_LOCK") or os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "tests", "m09", "packages.lock" if ARCH == "arm64" else f"packages.{ARCH}.lock")
LIMIT = 500 << 20  # what the project's owner allowed


def get(url, path):
    if not os.path.exists(path):
        with urllib.request.urlopen(url) as r, open(path + ".part", "wb") as f:
            while b := r.read(1 << 20):
                f.write(b)
        os.rename(path + ".part", path)
    return path


def sha256(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        while b := f.read(1 << 20):
            h.update(b)
    return h.hexdigest()


def release(cache):
    """The signed list: file name -> sha256, and its date."""
    ring = os.path.join(cache, "archive-keys.gpg")
    with open(ring, "wb") as f:
        for url in KEYS:
            f.write(subprocess.run(["gpg", "--batch", "--dearmor", "-o", "-", get(url, os.path.join(cache, os.path.basename(url)))], capture_output=True, check=True).stdout)
    inrel = get(f"{MIRROR}/dists/trixie/InRelease", os.path.join(cache, "InRelease"))
    r = subprocess.run(["gpgv", "--status-fd", "2", "--keyring", os.path.abspath(ring), "-o", "-", inrel], capture_output=True, text=True)
    if not any(re.search(rf"^\[GNUPG:\] VALIDSIG .* {k}$", r.stderr, re.M) for k in KEYS.values()):
        sys.exit("debian: InRelease has no valid signature of a pinned key\n" + r.stderr)
    t = r.stdout  # only what the signature covers
    sums = {m[2]: m[1] for m in re.finditer(r"^ ([0-9a-f]{64}) +\d+ (\S+)$", t, re.M)}
    return sums, re.search(r"^Version: (.*)$", t, re.M)[1], re.search(r"^Date: (.*)$", t, re.M)[1]


def packages(cache):
    sums, version, date = release(cache)
    p = get(f"{MIRROR}/dists/trixie/main/binary-{ARCH}/Packages.xz", os.path.join(cache, "Packages.xz"))
    if sha256(p) != sums[f"main/binary-{ARCH}/Packages.xz"]:
        sys.exit("debian: Packages.xz is not the one that the release list names")
    out, prov = {}, {}
    for block in lzma.open(p, "rt").read().split("\n\n"):
        e = dict(re.findall(r"^([A-Za-z0-9-]+): ?(.*)$", block, re.M))
        if not e:
            continue
        out[e["Package"]] = e
        for v in re.split(r", *", e.get("Provides", "")):
            if v:
                prov.setdefault(v.split()[0], []).append(e["Package"])
    return out, prov, version, date


def resolve(cache, want):
    pk, prov, version, date = packages(cache)
    todo = [n for n in want if n[0] != "-"]
    if "DEBIAN_LOCK" not in os.environ:
        todo = [n for n, e in pk.items() if e.get("Essential") == "yes" or e.get("Priority") == "required"] + todo
    skip = {n[1:] for n in want if n[0] == "-"}
    have = {}
    while todo:
        n = todo.pop(0)
        if n in have or n in skip:
            continue
        if n not in pk:
            sys.exit(f"debian: no package {n}")
        have[n] = pk[n]
        for f in ("Pre-Depends", "Depends"):
            for dep in filter(None, re.split(r", *", pk[n].get(f, ""))):
                alts = [re.sub(r"[ (:].*", "", a.strip()) for a in dep.split("|")]
                if any(a in have or a in todo for a in alts) or any(p in have or p in todo for a in alts for p in prov.get(a, [])):
                    continue
                for a in alts:
                    if a in pk or prov.get(a):
                        todo.append(a if a in pk else prov[a][0])
                        break
                else:
                    sys.exit(f"debian: {n} needs {dep}")
    return have, version, date


def main():
    cmd, cache = sys.argv[1:3]
    os.makedirs(cache, exist_ok=True)
    if cmd != "fetch":
        have, version, date = resolve(cache, sys.argv[3:])
        size = sum(int(e["Size"]) for e in have.values())
        print(f"{len(have)} packages, {size / 1e6:.0f} MB to download, {sum(int(e.get('Installed-Size', 0)) for e in have.values()) // 1024} MiB installed")
        if size > LIMIT:
            sys.exit("debian: more than the agreed 500 MB")
        if cmd == "lock":
            with open(LOCK, "w") as f:
                f.write(f"# Debian {version} {ARCH} (list of {date}); scripts/debian.py lock CACHE {' '.join(sys.argv[3:])}\n")
                for n in sorted(have):
                    e = have[n]
                    pri = "essential" if e.get("Essential") == "yes" else "required" if e.get("Priority") == "required" else "extra"
                    f.write(f"{pri} {n} {e['Version']} {e['Filename']} {e['SHA256']}\n")
        return
    head, *rows = [l.split() for l in open(LOCK)]
    when = re.search(r"list of (.*?)\)", " ".join(head))[1]
    from email.utils import parsedate_to_datetime
    when = parsedate_to_datetime(when).strftime("%Y%m%dT%H%M%SZ")

    def one(r):
        pri, name, version, path, want = r
        dst = os.path.join(cache, os.path.basename(path))
        try:
            get(f"{MIRROR}/{path}", dst)
        except urllib.error.HTTPError:
            get(f"{SNAPSHOT.format(when=when)}/{path}", dst)
        if sha256(dst) != want:
            os.unlink(dst)
            raise SystemExit(f"debian: sha256 mismatch for {path}")
        return f"{pri} {name} {dst}"
    with ThreadPoolExecutor(6) as ex:
        print("\n".join(ex.map(one, rows)))


main()
