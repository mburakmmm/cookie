"""Unpack a root tar into DIR for mke2fs -d and write a debugfs script that
gives every entry the owner, mode and time recorded in the tar (the host
unpack cannot: it runs unprivileged on a case-insensitive file system, so
case collisions are refused). Usage: tar2ext2.py ROOT.tar DIR SCRIPT"""
import os, shutil, sys, tarfile

tarp, out, script = sys.argv[1:4]
shutil.rmtree(out, ignore_errors=True)
os.makedirs(out)
seen = {}
cmds = []
with tarfile.open(tarp) as t:
    for m in t.getmembers():
        name = os.path.normpath(m.name).lstrip("./") if m.name not in (".", "./") else ""
        key = name.lower()
        if key in seen and seen[key] != name:
            sys.exit(f"tar2ext2: case collision {name!r} / {seen[key]!r}")
        seen[key] = name
        dst = os.path.join(out, name)
        if m.isdir():
            os.makedirs(dst, exist_ok=True)
        elif m.issym():
            os.symlink(m.linkname, dst)
        elif m.islnk():
            os.link(os.path.join(out, os.path.normpath(m.linkname).lstrip("./")), dst)
            continue
        elif m.isreg():
            with t.extractfile(m) as src, open(dst, "wb") as f:
                shutil.copyfileobj(src, f)
            os.chmod(dst, 0o600)
        else:
            sys.exit(f"tar2ext2: unsupported entry {name!r} type {m.type!r}")
        typ = 0o040000 if m.isdir() else 0o120000 if m.issym() else 0o100000
        p = "/" + name
        cmds.append(f'sif "{p}" uid {m.uid}')
        cmds.append(f'sif "{p}" gid {m.gid}')
        cmds.append(f'sif "{p}" mode 0{typ | (m.mode & 0o7777):o}')
        for f in ("mtime", "ctime", "atime"):
            cmds.append(f'sif "{p}" {f} {m.mtime}')
for d, _, fs in os.walk(out):  # make the tree readable for mke2fs
    os.chmod(d, 0o755)
    for f in fs:
        q = os.path.join(d, f)
        if not os.path.islink(q):
            os.chmod(q, 0o644)
open(script, "w").write("\n".join(cmds) + "\n")
