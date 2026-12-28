"""Drive a QEMU guest over QMP (standard library only): screen shots, keys,
pointer. Used by the M10 tests as a module."""
import json, os, socket, struct, time, zlib


class QMP:
    def __init__(self, path, timeout=30):
        end = time.time() + timeout
        while True:
            try:
                self.s = socket.socket(socket.AF_UNIX)
                self.s.connect(path)
                break
            except OSError:
                self.s.close()
                if time.time() > end:
                    raise
                time.sleep(0.05)
        self.f = self.s.makefile("rw")
        json.loads(self.f.readline())
        self.seen = []  # events not asked for yet
        self.cmd("qmp_capabilities")

    def cmd(self, name, /, **args):
        self.f.write(json.dumps({"execute": name, "arguments": args}) + "\n")
        self.f.flush()
        while True:
            line = self.f.readline()
            if not line:
                raise EOFError("QEMU is gone")
            r = json.loads(line)
            if "error" in r:
                raise RuntimeError(r["error"]["desc"])
            if "return" in r:
                return r["return"]
            self.seen.append(r)

    def wait_event(self, name, secs):
        """The next event of that name."""
        end = time.time() + secs
        while True:
            for i, r in enumerate(self.seen):
                if r.get("event") == name:
                    del self.seen[:i + 1]
                    return r
            if time.time() > end:
                raise TimeoutError("no event " + name)
            self.cmd("query-status")  # (a socket with a timeout cannot be read by line)
            time.sleep(0.1)

    def shot(self, path):
        """A PNG of the screen; returns (width, height)."""
        path = os.path.abspath(path)
        self.cmd("screendump", filename=path, format="png")
        with open(path, "rb") as f:
            return struct.unpack(">II", f.read(24)[16:])

    def events(self, *evs):
        self.cmd("input-send-event", events=list(evs))

    def key(self, *codes, hold=0.03):
        """Press the keys (QEMU names) together, then let go."""
        for down in (True, False):
            for c in codes if down else reversed(codes):
                self.events({"type": "key", "data": {"down": down, "key": {"type": "qcode", "data": c}}})
            time.sleep(hold if down else 0.02)

    def move(self, x, y, w, h):
        """Pointer to pixel (x, y) of a w x h screen (a tablet: 0..32767)."""
        self.events({"type": "abs", "data": {"axis": "x", "value": (x * 32767 + w // 2) // w}},
                    {"type": "abs", "data": {"axis": "y", "value": (y * 32767 + h // 2) // h}})

    def button(self, down, name="left"):
        self.events({"type": "btn", "data": {"down": down, "button": name}})


def png(path):
    """Decode an 8-bit RGB(A) PNG: (width, height, rows of RGB bytes)."""
    d = open(path, "rb").read()
    w, h, depth, color, _, _, lace = struct.unpack(">IIBBBBB", d[16:29])
    if depth != 8 or color not in (2, 6) or lace:
        raise ValueError("png: format")
    n, i, z = 3 if color == 2 else 4, 8, b""
    while i < len(d):
        l, t = struct.unpack(">I4s", d[i:i + 8])
        if t == b"IDAT":
            z += d[i + 8:i + 8 + l]
        i += 12 + l
    raw, rows, prev = zlib.decompress(z), [], bytearray(w * n)
    for y in range(h):
        ft, row = raw[y * (w * n + 1)], bytearray(raw[y * (w * n + 1) + 1:(y + 1) * (w * n + 1)])
        for x in range(w * n) if ft else ():
            a = row[x - n] if x >= n else 0
            b, c = prev[x], prev[x - n] if x >= n else 0
            if ft == 1:
                p = a
            elif ft == 2:
                p = b
            elif ft == 3:
                p = (a + b) // 2
            else:
                q = a + b - c
                pa, pb, pc = abs(q - a), abs(q - b), abs(q - c)
                p = a if pa <= pb and pa <= pc else b if pb <= pc else c
            row[x] = (row[x] + p) & 255
        prev = row
        rows.append(bytes(row) if n == 3 else bytes(v for i, v in enumerate(row) if i % 4 != 3))
    return w, h, rows


def pixel(img, x, y):
    return tuple(img[2][y][3 * x:3 * x + 3])
