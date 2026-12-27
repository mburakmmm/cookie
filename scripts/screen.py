#!/usr/bin/env python3
"""The kernel's console on a UEFI screen (M14), read back.

usage: screen.py OUT IMAGE FIRMWARE [display device] [argument...]

Boots the x86-64 image on a machine without a serial port, stops it where it
powers off, takes the picture and compares each 8x16 cell with the kernel's
own font. Prints the text; OUT.png is the picture. Environment: QEMU, ACCEL,
CPU, SMP, WAIT (seconds), UNTIL: do not wait for the power-off but for this
text on the screen, with the machine still on; PICTURE (rrggbb): the whole
screen must have had this colour before; DISK: an image, virtio-blk."""
import os, re, subprocess, sys, tempfile, time

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import qmp


def font():
    """Glyph rows -> character, from shim/screenfont.go."""
    src = open(os.path.join(os.path.dirname(os.path.abspath(__file__)), "../shim/screenfont.go")).read()
    g = re.findall(r'^\t"((?:\\x[0-9a-f]{2}){16})"', src, re.M)
    if len(g) != 95:
        raise SystemExit("screen.py: font")
    return {bytes.fromhex(v.replace("\\x", "")): chr(32 + i) for i, v in enumerate(g)}


def text(img):
    """The lines on the screen; a cell that is no character: U+FFFD."""
    w, h, rows = img
    f, out = font(), []
    for y in range(0, h - 15, 16):
        line = ""
        for x in range(0, w - 7, 8):
            cell = bytes(sum((rows[y + r][3 * (x + p)] > 100) << (7 - p) for p in range(8)) for r in range(16))
            line += f.get(cell, "\ufffd")
        out.append(line.rstrip())
    return out


def main():
    out, image, firmware = sys.argv[1:4]
    display = sys.argv[4] if len(sys.argv) > 4 else "VGA"
    args = sys.argv[5:] or ["smoke"]
    with tempfile.TemporaryDirectory(prefix="ck", dir="/tmp") as d:
        sock = d + "/q"
        q = subprocess.Popen([os.environ.get("QEMU", "qemu-system-x86_64"), "-M", "q35", "-accel", os.environ.get("ACCEL", "tcg,thread=multi"),
                              "-cpu", os.environ.get("CPU", "max"), "-m", "1G", "-smp", os.environ.get("SMP", "2"),
                              "-nodefaults", "-serial", "none", "-display", "none", "-device", display, "-no-reboot", "-no-shutdown",
                              "-drive", "if=pflash,format=raw,readonly=on,file=" + firmware, "-kernel", image,
                              *(["-drive", "if=none,format=raw,id=d0,file=" + os.environ["DISK"], "-device", "virtio-blk-pci,drive=d0"] if os.environ.get("DISK") else []),
                              "-append", " ".join(args), "-qmp", "unix:" + sock + ",server=on,wait=off"], stdin=subprocess.DEVNULL)
        try:
            m = qmp.QMP(sock)
            end = time.time() + float(os.environ.get("WAIT", "90"))
            until = os.environ.get("UNTIL")
            colour = os.environ.get("PICTURE")
            while until and time.time() < end:
                m.shot(out + ".png")
                if colour:
                    one = bytes.fromhex(colour)
                    if all(r == one * (len(r) // 3) for r in qmp.png(out + ".png")[2]):
                        os.replace(out + ".png", out + "-picture.png")
                        colour = None
                elif any(until in l for l in text(qmp.png(out + ".png"))):
                    break
                time.sleep(1)
            while not until and (state := m.cmd("query-status")["status"]) != "shutdown" and time.time() < end:
                time.sleep(0.2)
            state = m.cmd("query-status")["status"]
            m.shot(out + ".png")
        finally:
            q.kill()
            q.wait()
    img = qmp.png(out + ".png")
    lines = text(img)
    print("\n".join(lines).rstrip())
    print("SCREEN %dx%d, power %s" % (len(img[2][0]) // 3, img[1], state))
    if state != ("running" if until else "shutdown"):
        raise SystemExit("screen.py: the machine is " + state)
    if until and colour:
        raise SystemExit("screen.py: the picture was not shown")
    if until and not any(until in l for l in lines):
        raise SystemExit("screen.py: not on the screen: " + until)


main()
