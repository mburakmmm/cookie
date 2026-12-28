"""amlref.py: writes kernel/aml/testdata: small programs in ASL, by hand
(hand.asl) and made up (operators with every kind of operand), compiled by
iasl, and what ACPICA's acpiexec answers for each method. With integers of 64
and of 32 bits. Needs iasl and acpiexec (ACPICA; brew install acpica): only
to write the files; the test reads them."""
import os, random, re, subprocess, sys, tempfile

HERE = os.path.dirname(os.path.dirname(os.path.abspath(__file__))) + "/kernel/aml/testdata"
R = random.Random(20261229)

VALUES = ["0", "1", "5", "0x80", "0xFFFF", "0x12345678", "0xFFFFFFFF", "0x123456789ABCDEF0", "Ones",
          '""', '"abc"', '"1F"', '"0x10"', '"12345"', '"99999999999999999999"', '"FFFFFFFFFFFFFFFFFF"', '" 42 x"', '"a longer text"',
          "Buffer () { 1 }", "Buffer () { 0x31, 0x32, 0 }", "Buffer () { 1, 2, 3, 4, 5, 6, 7, 8, 9 }", "Buffer (4) { 0xFF }", "Buffer () { 0x41, 0x42 }"]
TWO = ["Add", "Subtract", "Multiply", "And", "Or", "Xor", "NAnd", "NOr", "Mod", "Divide", "Concatenate", "LEqual", "LLess", "LGreater", "LAnd", "LOr", "LNotEqual", "LLessEqual"]
ONE = ["Not", "FindSetLeftBit", "FindSetRightBit", "ToInteger", "ToBuffer", "ToDecimalString", "ToHexString", "LNot", "SizeOf", "FromBCD", "ToBCD", "ObjectType"]


def made():
    l = []
    def add(body):
        l.append("    Method (R%03X) { %s }" % (len(l), body))
    let = lambda i, v: "Store (%s, Local%d) " % (v, i)
    for op in ONE:
        for v in VALUES:
            add(let(0, v) + "Return (%s (Local0))" % op)
    for op in TWO:
        for _ in range(22):
            a, b = R.choice(VALUES), R.choice(VALUES)
            add(let(0, a) + let(1, b) + "Return (%s (Local0, Local1))" % op)
    for op in "ShiftLeft", "ShiftRight":
        for n in 0, 1, 31, 32, 33, 63:
            add(let(0, "0x923456789ABCDEF1") + "Return (%s (Local0, %d))" % (op, n))
    for v in VALUES[9:]:
        for a, b in (0, 2), (1, 3), (2, 100), (50, 1):
            add(let(0, v) + "Return (Mid (Local0, %d, %d))" % (a, b))
    for v in VALUES[18:]:
        for n in "Ones", "2", "0":
            add(let(0, v) + "Return (ToString (Local0, %s))" % n)
    for t in "0x55", '"xyz"', "Buffer (3) { 7, 7, 7 }":  # into a name of each kind
        for v in VALUES:
            add("Name (X, %s) Store (%s, X) Return (X)" % (t, v))
    return l


def lists(s):
    def one(m):
        l, depth, cur = [], 0, ""
        for c in m[1]:
            depth += (c == "(") - (c == ")")
            if c == "," and depth == 0:
                l, cur = l + [cur], ""
            else:
                cur += c
        l.append(cur)
        return "Store (Package (%d) { }, Local7) " % len(l) + " ".join("Store (%s, Index (Local7, %d))" % (e.strip(), i) for i, e in enumerate(l)) + " Return (Local7)"
    return re.sub(r"LIST \{ (.*?) \}", one, s)


def answers(text, methods):
    out = {}
    for m in methods:
        a = text.find("Evaluating \\%s\n" % m)
        b = text.find("Evaluating \\", a + 1)
        part = text[a:b if b > 0 else None]
        if re.search("failed with status", part):
            out[m] = "error"
        elif "No object was returned" in part:
            out[m] = "nothing"
        else:
            words = []
            it = iter(part.split("\n"))
            for line in it:
                depth = (len(line) - len(line.lstrip())) // 2
                if x := re.match(r"\s+\[Integer\] = ([0-9A-F]+)$", line):
                    words.append("%d:%X" % (depth, int(x[1], 16)))
                elif x := re.match(r"\s+\[String\] Length [0-9A-F]+ = \"(.*)\"$", line):
                    words.append('%d:"%s"' % (depth, x[1]))
                elif x := re.match(r"\s+\[Buffer\] Length ([0-9A-F]+) =(.*)$", line):
                    n, data, rest = int(x[1], 16), [], x[2]
                    while len(data) < n:
                        if y := re.match(r"\s*[0-9A-F]+: ((?:[0-9A-F]{2} )+)", rest):
                            data += y[1].split()
                        rest = next(it) if len(data) < n else ""
                    words.append("%d:{%s}" % (depth, " ".join(data[:n])))
                elif x := re.match(r"\s+\[Package\] Contains ([0-9A-F]+) Elements", line):
                    words.append("%d:[%s]" % (depth, x[1]))
                elif "[Uninitialized" in line or "[Object Reference]" in line and "NULL" in line or "NULL Object" in line:
                    words.append("%d:-" % depth)
                elif "[Object Reference]" in line:
                    words.append("%d:ref" % depth)
            out[m] = " ".join(words)
    return out


if __name__ == "__main__":
    hand = lists("".join(l for l in open(HERE + "/hand.asl") if not l.strip().startswith("//")))
    body = hand + "\n".join(made()) + "\n"
    methods = re.findall(r"Method \(([HR][0-9A-F]{3})\)", body)
    for wide in 64, 32:
        with tempfile.TemporaryDirectory() as d:
            open(d + "/t.asl", "w").write('DefinitionBlock ("", "DSDT", %d, "COOKIE", "AMLTEST", 1)\n{\n%s}\n' % (2 if wide == 64 else 1, body))
            r = subprocess.run(["iasl", "-f", "-oa", "-of", "-p", d + "/t", d + "/t.asl"], stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
            if not os.path.exists(d + "/t.aml"):
                sys.exit("".join(re.findall(r"^\S+ +\d+: .*\nError .*\n", r.stdout, re.M))[:3000])
            print(r.stdout.strip().split("\n")[-1])
            os.replace(d + "/t.aml", HERE + "/ops%d.aml" % wide)
        got = {}
        for i in range(0, len(methods), 40):
            text = subprocess.run(["acpiexec", "-b", ";".join("execute \\" + m for m in methods[i:i + 40]), HERE + "/ops%d.aml" % wide], stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, errors="replace", stdin=subprocess.DEVNULL).stdout
            got.update(answers(text, methods[i:i + 40]))
        with open(HERE + "/ops%d.txt" % wide, "w") as f:
            f.writelines("%s %s\n" % (m, got[m]) for m in methods)
        print(wide, len(got), "methods,", sum(v == "error" for v in got.values()), "errors")
