#!/bin/sh
# python3 beyond M07: multiprocessing (POSIX semaphores on /dev/shm),
# anonymous shared mmap, threads, subprocess.
python3 - <<'P'
import multiprocessing as mp, mmap, threading, subprocess
def sq(x): return x * x
if __name__ == "__main__":
    try:
        with mp.Pool(2) as p: print("pool", sum(p.map(sq, range(100))))
    except Exception as e: print("pool failed:", type(e).__name__, e)
    try:
        m = mmap.mmap(-1, 4096); m[0:5] = b"hello"; print("anon mmap", m[0:5])
    except Exception as e: print("anon mmap failed:", type(e).__name__, e)
    out = []
    ts = [threading.Thread(target=lambda i=i: out.append(i)) for i in range(8)]
    [t.start() for t in ts]; [t.join() for t in ts]; print("threads", sorted(out))
    print("subprocess", subprocess.run(["echo", "child"], capture_output=True, text=True).stdout.strip())
P
