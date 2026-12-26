# Python: threads, processes, shared memory, sockets, signals, asyncio, ssl.
python3 - <<'P'
import sys, threading, queue, subprocess, multiprocessing as mp, os, signal, mmap, socket, asyncio, sqlite3, ssl, hashlib, tempfile, time, ctypes, select, struct, zlib, json, locale, resource
print(sys.version.split()[0], sys.platform, os.uname().machine)
q, tot = queue.Queue(), []
def w():
    while (x := q.get()) is not None: tot.append(x * x)
ts = [threading.Thread(target=w) for _ in range(8)]
[t.start() for t in ts]; [q.put(i) for i in range(2000)]; [q.put(None) for _ in ts]; [t.join() for t in ts]
print("threads", sum(tot))
ev = threading.Event(); t0 = time.monotonic(); print("event timeout", ev.wait(0.05), time.monotonic() - t0 >= 0.05)
c = threading.Condition(); got = []
def cw():
    with c: got.append(c.wait(5))
cs = [threading.Thread(target=cw) for _ in range(6)]; [t.start() for t in cs]; time.sleep(0.1)
with c: c.notify_all()
[t.join() for t in cs]; print("condition", got)
print(subprocess.run(["sh", "-c", "cat; echo err >&2; exit 7"], input=b"in", capture_output=True))
def f(x): return x ** 2
if True:
    for m in ("fork", "spawn", "forkserver"):
        if m == "fork":
            with mp.get_context(m).Pool(4) as p: print(m, sum(p.map(f, range(100))))
    v, l = mp.Value("i", 0), mp.Lock()
    def inc():
        for _ in range(500):
            with l: v.value += 1
    ps = [mp.Process(target=inc) for _ in range(4)]; [p.start() for p in ps]; [p.join() for p in ps]; print("shared", v.value, [p.exitcode for p in ps])
    from multiprocessing import shared_memory
    s = shared_memory.SharedMemory(create=True, size=100); s.buf[:3] = b"abc"; s2 = shared_memory.SharedMemory(s.name); print(bytes(s2.buf[:3])); s2.close(); s.close(); s.unlink()
hits = []; signal.signal(signal.SIGALRM, lambda *a: hits.append(1)); signal.setitimer(signal.ITIMER_REAL, 0.02, 0.02); time.sleep(0.2); signal.setitimer(signal.ITIMER_REAL, 0); print("itimer", len(hits) >= 3)
a, b = socket.socketpair(); a.sendmsg([b"x"], [(socket.SOL_SOCKET, socket.SCM_RIGHTS, struct.pack("i", 1))]); m = b.recvmsg(1, 100); print("fd passed", os.fstat(struct.unpack("i", m[1][0][2])[0]).st_mode == os.fstat(1).st_mode)
async def srv(r, w): w.write((await r.readline()).upper()); await w.drain(); w.close()
async def main():
    s = await asyncio.start_server(srv, "127.0.0.1", 0); p = s.sockets[0].getsockname()[1]
    async def one(i):
        r, w = await asyncio.open_connection("127.0.0.1", p); w.write(b"m%d\n" % i); d = await r.read(); w.close(); return d
    print("asyncio", len(set(await asyncio.gather(*(one(i) for i in range(50))))))
    p = await asyncio.create_subprocess_exec("echo", "sub", stdout=-1); print(await p.communicate(), p.returncode); s.close()
asyncio.run(main())
with tempfile.TemporaryFile() as t: t.write(b"0" * 8192); t.flush(); m = mmap.mmap(t.fileno(), 8192); m[0:3] = b"map"; m.flush(); t.seek(0); print(t.read(5)); m.close()
libc = ctypes.CDLL(None, use_errno=True); print("ctypes", libc.getpid() == os.getpid(), libc.close(-1), ctypes.get_errno())
print(ssl.OPENSSL_VERSION.split()[0], hashlib.sha256(zlib.compress(b"a" * 10000)).hexdigest()[:16]); print(resource.getrlimit(resource.RLIMIT_NOFILE)[0] > 100)
e = select.epoll(); r, wr = os.pipe2(os.O_NONBLOCK); e.register(r, select.EPOLLIN | select.EPOLLET); os.write(wr, b"1"); print(len(e.poll(1)), len(e.poll(0)))
fd = os.memfd_create("m"); os.write(fd, b"mem"); print(os.pread(fd, 3, 0), os.sched_getaffinity(0) != set(), os.cpu_count() >= 1); print(os.copy_file_range(os.open("/etc/hostname", 0) if os.path.exists("/etc/hostname") else fd, os.memfd_create("n"), 2) >= 0)
try: os.kill(2**22 + 5, 0)
except ProcessLookupError as x: print(x)
print(threading.get_native_id() == os.getpid(), signal.pthread_sigmask(signal.SIG_BLOCK, [signal.SIGUSR2]), signal.sigtimedwait([signal.SIGUSR2], 0.01))
P
echo "python=$?"
{ python3 -c 'import os,sys; os.abort()'; } 2>/dev/null; echo "abort=$?"
python3 -m venv --without-pip v && v/bin/python -c 'import sys; print(sys.prefix != sys.base_prefix)'
python3 -m compileall -q -f -j 4 /usr/lib/python3.13/json; echo "compileall=$?"
