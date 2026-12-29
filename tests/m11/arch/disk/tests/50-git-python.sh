export GIT_AUTHOR_NAME=a GIT_AUTHOR_EMAIL=a@b GIT_COMMITTER_NAME=a GIT_COMMITTER_EMAIL=a@b GIT_AUTHOR_DATE='1700000000 +0000' GIT_COMMITTER_DATE='1700000000 +0000'
git init -q -b main r; cd r; for i in $(seq 60); do echo "$i" >> f$((i % 7)); git add .; git commit -qm "c$i"; done; git log --oneline | wc -l; git rev-parse HEAD; git gc -q; git fsck; git count-objects -v | grep -v size
git checkout -qb side HEAD~10; echo s > s; git add s; git commit -qm s; git checkout -q main; git merge -q -m m side; git rev-parse HEAD; git status --short | wc -l; cd ..; git clone -q r q; diff -r r/f1 q/f1 && ls q | wc -l
python - <<'P'
import asyncio, concurrent.futures, ctypes, hashlib, multiprocessing, os, select, signal, socket, sqlite3, subprocess, tempfile, threading, time
def sq(x): return x * x
if __name__ == "__main__":
    print(sum(concurrent.futures.ThreadPoolExecutor(8).map(sq, range(1000))))
    for m in multiprocessing.get_all_start_methods():
        with multiprocessing.get_context(m).Pool(3) as p: print(m, sum(p.map(sq, range(100)))) if m != "spawn" and m != "forkserver" else print(m)
    db = sqlite3.connect("t.db"); db.execute("pragma journal_mode=wal"); db.execute("create table t(a, b)"); db.executemany("insert into t values(?, ?)", ((i, str(i) * 9) for i in range(20000))); db.commit()
    print(db.execute("select count(*), sum(a), max(length(b)) from t").fetchone())
    async def go():
        async def h(r, w): w.write((await r.readline()).upper()); await w.drain(); w.close()
        s = await asyncio.start_unix_server(h, "s.sock"); out = []
        async def one(i): r, w = await asyncio.open_unix_connection("s.sock"); w.write(f"hello {i}\n".encode()); out.append(await r.readline()); w.close()
        await asyncio.gather(*(one(i) for i in range(50))); s.close(); return len(out), sorted(out)[-1]
    print(asyncio.run(go()))
    a, b = socket.socketpair(socket.AF_UNIX, socket.SOCK_SEQPACKET); a.send(b"x"); a.send(b"yy"); print(b.recv(9), b.recv(9))
    b.setsockopt(socket.SOL_SOCKET, socket.SO_PASSCRED, 1); a.send(b"z"); d, anc, *_ = b.recvmsg(9, 99); print(d, len(anc[0][2]))
    print(subprocess.run(["bash", "-c", "exit 3"]).returncode, os.pidfd_open(os.getpid()) > 0, ctypes.CDLL(None).getpid() == os.getpid())
    signal.setitimer(signal.ITIMER_REAL, 0.05); signal.signal(signal.SIGALRM, lambda *a: print("alarm")); time.sleep(0.1); print(hashlib.blake2b(b"a").hexdigest()[:16])
P
