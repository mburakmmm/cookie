#!/bin/sh
# python3 from Alpine: stdlib, threads, subprocess, sqlite, json, ssl, sockets.
python3 - <<'PY'
import hashlib, json, os, socket, sqlite3, ssl, subprocess, sys, threading, tempfile, zlib
print(sys.version.split()[0], sys.platform, os.uname().machine)
db = sqlite3.connect(":memory:"); db.execute("create table t(x)"); db.executemany("insert into t values(?)", [(i,) for i in range(100)])
print("sqlite", db.execute("select sum(x) from t").fetchone()[0])
out = []
th = [threading.Thread(target=lambda i=i: out.append(sum(range(i * 10000)))) for i in range(4)]
[t.start() for t in th]; [t.join() for t in th]
print("threads", sorted(out)[-1])
print("subprocess", subprocess.run(["echo", "from-child"], capture_output=True, text=True).stdout.strip())
print("json", json.dumps({"k": [1, 2, {"z": None}]}, sort_keys=True))
print("sha256", hashlib.sha256(b"cookie").hexdigest()[:16], "zlib", zlib.crc32(b"cookie"))
print("ssl", ssl.OPENSSL_VERSION.split()[0], ssl.HAS_TLSv1_3)
with tempfile.TemporaryDirectory() as d:
    p = os.path.join(d, "f"); open(p, "w").write("x" * 1000); print("tmpfile", os.path.getsize(p))
a, b = socket.socketpair(); a.sendall(b"pair"); print("socketpair", b.recv(4).decode())
s = socket.create_server(("127.0.0.1", 0)); port = s.getsockname()[1]
c = socket.create_connection(("127.0.0.1", port)); conn, _ = s.accept(); c.sendall(b"tcp"); print("tcp", conn.recv(3).decode())
PY
echo "python status=$?"
