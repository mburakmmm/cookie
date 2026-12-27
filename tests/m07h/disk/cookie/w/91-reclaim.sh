#!/bin/sh
# Page-cache reclaim: cache a 160 MiB file, then have processes take more
# than the free memory, within MemAvailable (which counts reclaimable
# cache, as on Linux): the allocations must succeed by evicting the cache,
# not OOM, and the file must read back intact afterwards (from disk).
# Four processes share the load so no single one meets a per-process
# limit; the memory is private anonymous (not shmem, which is Cached).
F=/var/tmp/reclaim.bin
cached() { awk '/^Cached:/{print $2}' /proc/meminfo; }
c0=$(cached)
dd if=/dev/zero bs=1M count=160 2>/dev/null | tr '\0' 'c' > $F && sync
s1=$(sha256sum < $F | cut -c1-16)
cat $F > /dev/null; c1=$(cached)
[ $((c1 - c0)) -gt 60000 ] && echo "file cached: yes" || echo "file cached: no ($c0 -> $c1 kB)"
C1=$c1 python3 - <<'P'
import mmap, os
def mi(k):
    return int([l.split()[1] for l in open('/proc/meminfo') if l.startswith(k + ':')][0]) * 1024
avail, free = mi('MemAvailable'), mi('MemFree')
take = avail - 64 * 2**20  # leave room for the processes themselves
print("INFO avail %d MiB free %d MiB take %d MiB" % (avail >> 20, free >> 20, take >> 20))
print("asks more than is free:", "yes" if take > free else "no")
part, kids = take // 4 & ~4095, []
for _ in range(4):
    r, w = os.pipe()
    g_r, g_w = os.pipe()
    pid = os.fork()
    if pid == 0:
        m = mmap.mmap(-1, part, flags=mmap.MAP_PRIVATE | mmap.MAP_ANONYMOUS)
        for off in range(0, part, 4096):
            m[off] = 1
        os.write(w, b"k")
        os.read(g_r, 1)  # hold the memory until the parent has looked
        os._exit(0)
    kids.append((pid, r, g_w))
ok = all(os.read(r, 1) == b"k" for _, r, _ in kids)
c = mi('Cached') // 1024
for pid, _, g in kids:
    os.write(g, b"g")
st = [os.waitpid(pid, 0)[1] for pid, _, _ in kids]
print("allocation under pressure:", "ok" if ok and st == [0] * 4 else "FAILED %s" % st)
c1 = int(os.environ["C1"])
print("cache gave way:", "yes" if c < c1 - 16000 else "no (%d -> %d kB)" % (c1, c))
P
s2=$(sha256sum < $F | cut -c1-16)
[ "$s1" = "$s2" ] && echo "file intact after reclaim: yes" || echo "file intact after reclaim: NO"
rm -f $F
