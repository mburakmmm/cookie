"""Build the M04 initramfs (cpio newc) from a fixed specification, with
explicit owners, modes and device numbers and mtime 0 (reproducible).
Usage: mkrootfs.py OUT BUSYBOX USERBIN_DIR TESTS_DIR"""
import os, sys

out_path, busybox, userbin, tests = sys.argv[1:5]
profile = sys.argv[5] if len(sys.argv) > 5 else "m04"  # m05: dynamic busybox, ld.so, BusyBox init
APPLETS = """sh ash echo cat ls cp mv rm mkdir rmdir ln chmod chown chgrp touch test [ [[ true false
grep egrep sed awk sort uniq wc head tail cut tr printf env sleep id pwd basename dirname find xargs
stat readlink realpath seq expr yes tee dd od md5sum sha256sum kill date uname mkfifo sync poweroff
mktemp diff cmp gzip gunzip zcat tar sh mount umount whoami hostname nproc timeout nice nohup
printenv rev fold paste nl comm split du df truncate install which time usleep setsid hexdump xxd
free ps uptime pidof pgrep pkill killall mountpoint
insmod nc wget ping ifconfig route ip nslookup telnet logger syslogd df""".split()

ino = [1]
entries = []

def add(name, mode, uid=0, gid=0, data=b"", rdev=(0, 0), nlink=1):
    entries.append((name.lstrip("/"), mode, uid, gid, data, rdev, nlink))

def d(name, perm=0o755, uid=0, gid=0): add(name, 0o040000 | perm, uid, gid, nlink=2)
def f(name, data, perm=0o644, uid=0, gid=0): add(name, 0o100000 | perm, uid, gid, data)
def l(name, target): add(name, 0o120000 | 0o777, data=target.encode())
def c(name, major, minor, perm, uid=0, gid=0): add(name, 0o020000 | perm, uid, gid, rdev=(major, minor))

for x in ["bin", "usr", "usr/bin", "etc", "dev", "root", "home", "tests", "tests/bin", "var"]:
    d(x, 0o700 if x == "root" else 0o755)
d("tmp", 0o1777)
d("home/user", 0o700, 1000, 1000)
c("dev/console", 5, 1, 0o600)
c("dev/tty", 5, 0, 0o666)
c("dev/null", 1, 3, 0o666)
c("dev/zero", 1, 5, 0o666)
c("dev/full", 1, 7, 0o666)
c("dev/random", 1, 8, 0o666)
c("dev/urandom", 1, 9, 0o666)
f("etc/passwd", b"root:x:0:0:root:/root:/bin/sh\nuser:x:1000:1000:user:/home/user:/bin/sh\n")
f("etc/group", b"root:x:0:\nuser:x:1000:\n")
f("etc/hostname", b"cookie\n")
f("bin/busybox", open(busybox, "rb").read(), 0o755)
for a in sorted(set(APPLETS)):
    l("bin/" + a, "busybox")
if profile == "m04":
    f("init", open(os.path.join(userbin, "init"), "rb").read(), 0o755)
else:  # m05: the dynamic loader and libraries, BusyBox init as PID 1
    ldso, libdir = sys.argv[6], sys.argv[7]
    for x in ["lib", "usr/lib", "sbin", "proc", "sys", "mnt", "run", "etc/init.d"]:
        d(x)
    ld = os.path.basename(ldso)  # ld-musl-<machine>.so.1
    f("lib/" + ld, open(ldso, "rb").read(), 0o755)
    l("lib/libc." + ld[3:], ld)
    for n in sorted(os.listdir(libdir)):
        f("usr/lib/" + n, open(os.path.join(libdir, n), "rb").read(), 0o755)
    for a in ["init", "poweroff", "reboot", "halt"]:
        l("sbin/" + a, "/bin/busybox")
    for e in ["inittab", "init.d/rcS"]:
        f("etc/" + e, open(os.path.join(tests, "etc", e), "rb").read(), 0o755 if e.endswith("rcS") else 0o644)
for n in sorted(os.listdir(userbin)):
    if n != "init":
        f("tests/bin/" + n, open(os.path.join(userbin, n), "rb").read(), 0o755)
for n in sorted(os.listdir(tests)):
    p = os.path.join(tests, n)
    if os.path.isfile(p):
        f("tests/" + n, open(p, "rb").read(), 0o755 if n.endswith(".sh") else 0o644)
if profile == "m06":
    d("lib/modules")
    f("etc/resolv.conf", b"nameserver 127.0.0.1\n")
    f("etc/hosts", b"127.0.0.1 localhost\n")
    f("etc/services", b"echo 7/tcp\ndomain 53/udp\n")
if profile == "m04":
    d("sbin")
# permission fixtures
f("root/secret", b"root only\n", 0o600)
f("tests/noexec.sh", b"#!/bin/sh\necho should-not-run\n", 0o644)
d("tests/ro", 0o555)

with open(out_path, "wb") as o:
    for name, mode, uid, gid, data, rdev, nlink in entries:
        ino[0] += 1
        hdr = "070701" + "".join("%08x" % v for v in (
            ino[0], mode, uid, gid, nlink, 0, len(data), 0, 0, rdev[0], rdev[1], len(name) + 1, 0))
        o.write(hdr.encode() + name.encode() + b"\0")
        o.write(b"\0" * ((4 - (110 + len(name) + 1) % 4) % 4))
        o.write(data)
        o.write(b"\0" * ((4 - len(data) % 4) % 4))
    hdr = "070701" + "".join("%08x" % v for v in (0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 11, 0))
    o.write(hdr.encode() + b"TRAILER!!!\0")
    o.write(b"\0" * ((4 - (110 + 11) % 4) % 4))
