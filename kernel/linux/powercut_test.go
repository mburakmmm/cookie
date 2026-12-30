package linux

import (
	"bytes"
	"fmt"
	"maps"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The power goes at any moment: a disk with a cache of its own keeps, of
// what was written since the last flush, whatever it likes, in any order,
// and of one write perhaps only some of its sectors. Whatever that leaves,
// the volume must mount, be consistent to the real e2fsck, and hold what
// was synced before, unchanged.

type cutWrite struct {
	off int64
	b   []byte
}

// cutDev is such a disk. cut is asked before each write.
type cutDev struct {
	safe, now []byte // after the last flush, and as it reads
	cache     []cutWrite
	n         int
	cut       func(d *cutDev)
}

func (d *cutDev) ReadAt(p []byte, off int64) error { copy(p, d.now[off:]); return nil }
func (d *cutDev) Size() int64                      { return int64(len(d.now)) }
func (d *cutDev) Flush() error {
	for _, w := range d.cache {
		copy(d.safe[w.off:], w.b)
	}
	d.cache = nil
	return nil
}

func (d *cutDev) WriteAt(p []byte, off int64) error {
	if d.n++; d.cut != nil {
		d.cut(d)
	}
	d.cache = append(d.cache, cutWrite{off, bytes.Clone(p)})
	copy(d.now[off:], p)
	return nil
}

// left is what is on the disk when the power is back.
func (d *cutDev) left(r *rand.Rand) []byte {
	img := bytes.Clone(d.safe)
	keep := []float64{0, .1, .5, .9, 1}[r.Intn(5)]
	unit := []int{512, 4096, 1 << 20}[r.Intn(3)]
	for _, i := range r.Perm(len(d.cache)) {
		w := d.cache[i]
		for s := 0; s < len(w.b); s += unit {
			if r.Float64() < keep {
				copy(img[w.off+int64(s):], w.b[s:min(s+unit, len(w.b))])
			}
		}
	}
	// (of two writes to one place without a flush between, the later one can
	// be lost, but not come first)
	for i, w := range d.cache {
		for _, v := range d.cache[:i] {
			for s := max(w.off, v.off) &^ 511; s < min(w.off+int64(len(w.b)), v.off+int64(len(v.b))); s += 512 {
				if at := s - w.off; at >= 0 && bytes.Equal(img[s:s+512], v.b[s-v.off:][:512]) && keep == 1 {
					copy(img[s:s+512], w.b[at:])
				}
			}
		}
	}
	return img
}

type cutState struct {
	img   []byte
	sure  map[string][]byte   // must be there, just so
	known map[string][][]byte // may be there, as one of these
	zeros map[string][][2]int // and there with zeros: the end of a file's last block is cleared when it is cut off, before that is committed
	where string
}

func TestExt4PowerCut(t *testing.T) {
	e2tool(t, "e2fsck")
	cuts, cutSeed := 120, 0
	if os.Getenv("COOKIE_CUTS") != "" {
		fmt.Sscan(os.Getenv("COOKIE_CUTS"), &cuts, &cutSeed) // "NUMBER SEED"
	}
	for _, c := range []struct {
		name string
		bs   int
		opt  []string
	}{
		{"4k", 4096, []string{"-g", "1024"}}, {"1k", 1024, nil},
		{"nocsum", 4096, []string{"-O", "^metadata_csum,^64bit", "-g", "1024"}},
		{"small", 1024, []string{"-J", "size=1"}},
	} {
		for seed := range int64(3) {
			seed += int64(cutSeed)
			t.Run(fmt.Sprintf("%s/%d", c.name, seed), func(t *testing.T) {
				t.Parallel()
				powerCut(t, mkfsExt4(t, c.bs, "16M", c.opt...), c.bs, c.name == "small", seed, cuts/12)
			})
		}
	}
}

func powerCut(t *testing.T, img string, bs int, small bool, seed int64, cuts int) {
	base, err := os.ReadFile(img)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "cut.img")
	run := func(at map[int]bool) (writes int) {
		r := rand.New(rand.NewSource(seed))
		d := &cutDev{safe: bytes.Clone(base), now: bytes.Clone(base)}
		sure, now := map[string][]byte{}, map[string][]byte{}
		known, zeros := map[string][][]byte{}, map[string][][2]int{}
		step := ""
		h := mountDev(t, d)
		d.cut = func(d *cutDev) {
			if at[d.n] && !t.Failed() {
				cutCheck(t, p, cutState{d.left(rand.New(rand.NewSource(int64(d.n)))), sure, known, zeros, fmt.Sprintf("write %d, %s", d.n, step)}, d.n%4 == 3)
			}
		}
		put := func(name string, b []byte) { now[name] = b; known[name] = append(known[name], b); delete(sure, name) }
		for round := range 16 {
			step = fmt.Sprint("round ", round)
			dir := h.root
			if round%3 == 1 {
				dir = h.create(h.root, fmt.Sprint("d", round), sIFDIR|0755, nil)
				h.k.dirLoad(dir)
			}
			pre := ""
			if dir != h.root {
				pre = fmt.Sprint("d", round, "/")
			}
			files := 12 + r.Intn(30)
			if round == 4 && small { // more than fits in a quarter of the small journal
				files = 1100
			}
			for i := range files {
				n := fmt.Sprintf("f%d-%d", round, i)
				b := make([]byte, r.Intn(6)*bs+r.Intn(bs))
				if files > 1000 {
					b = b[:min(r.Intn(100), len(b))]
				}
				if i == 0 {
					b = make([]byte, 90*bs)
				}
				r.Read(b)
				f := h.create(dir, n, sIFREG|0644, nil)
				if e := h.k.writeAt(f, 0, b); e == -ENOSPC { // the volume is full from here on
					h.remove(dir, n)
					break
				} else if e < 0 {
					t.Fatalf("write: %d", e)
				}
				put(pre+n, b)
			}
			for _, n := range slices.Sorted(maps.Keys(now)) {
				b := now[n]
				if strings.Contains(n, "/") {
					continue
				}
				switch i := h.dir().ents[n]; r.Intn(6) {
				case 0:
					h.remove(h.root, n)
					delete(now, n)
					delete(sure, n)
				case 1:
					more := make([]byte, r.Intn(3*bs)+1)
					r.Read(more)
					if e := h.k.writeAt(i, int64(len(b)), more); e == -ENOSPC {
						if e := h.k.setSize(i, int64(len(b))); e < 0 {
							t.Fatalf("back: %d", e)
						}
						continue
					} else if e < 0 {
						t.Fatalf("append: %d", e)
					}
					put(n, append(b[:len(b):len(b)], more...))
				case 2:
					if e := h.k.setSize(i, int64(len(b)/2)); e < 0 {
						t.Fatalf("truncate: %d", e)
					}
					put(n, b[:len(b)/2])
					zeros[n] = append(zeros[n], [2]int{len(b) / 2, (len(b)/2 + bs - 1) / bs * bs})
				}
			}
			if err := h.fs.sync(); err != nil {
				t.Fatal(err)
			}
			sure = maps.Clone(now)
		}
		step = "unmount"
		if err := h.fs.unmount(); err != nil {
			t.Fatal(err)
		}
		return d.n
	}
	writes := run(nil)
	r, at := rand.New(rand.NewSource(seed+100)), map[int]bool{}
	for len(at) < cuts {
		at[1+r.Intn(writes)] = true
	}
	run(at)
}

// cutCheck looks at what is left, in the file p.
func cutCheck(t *testing.T, p string, s cutState, repair bool) {
	if err := os.WriteFile(p, s.img, 0o644); err != nil {
		t.Fatal(err)
	}
	if repair { // as another system would repair it
		out, err := cutFsck(t, "-p", p)
		// (e2fsck does not take a superblock of which one sector is older)
		if ee, ok := err.(*exec.ExitError); err != nil && (!ok || ee.ExitCode() > 1) && !bytes.Contains(out, []byte("Superblock checksum does not match")) {
			t.Errorf("%s: e2fsck -p: %v\n%s", s.where, err, out)
			return
		}
	}
	h := mountTest(t, p)
	if h.fs.readOnly {
		t.Errorf("%s: mounted read-only", s.where)
	}
	for n, b := range s.sure {
		if f := cutFind(h, n); f == nil || !bytes.Equal(h.read(f), b) {
			t.Errorf("%s: %s was synced, and is not there as it was (there: %v)", s.where, n, f != nil)
			break
		}
	}
	for n, v := range s.known {
		f := cutFind(h, n)
		if f == nil {
			continue
		}
		got, ok := h.read(f), false
		for _, b := range v {
			ok = ok || len(got) == len(b) && cutSame(got, b, s.zeros[n])
		}
		if !ok {
			t.Errorf("%s: %s holds what was never written to it (%d bytes)", s.where, n, len(got))
			break
		}
	}
	h.unmount()
	if out, err := cutFsck(t, "-fn", p); err != nil {
		t.Errorf("%s: e2fsck: %v\n%s", s.where, err, out[:min(len(out), 1500)])
	}
}

func cutFsck(t *testing.T, how, img string) ([]byte, error) {
	c := exec.Command(e2tool(t, "e2fsck"), how, img)
	c.Env = append(os.Environ(), "LC_ALL=C")
	return c.CombinedOutput()
}

func cutSame(got, b []byte, zeros [][2]int) bool {
	for i := range got {
		if got[i] != b[i] && (got[i] != 0 || !slices.ContainsFunc(zeros, func(z [2]int) bool { return i >= z[0] && i < z[1] })) {
			return false
		}
	}
	return true
}

func cutFind(h *ext4Harness, name string) *inode {
	d := h.dir()
	if at, n, ok := strings.Cut(name, "/"); ok {
		if d.ents[at] == nil {
			return nil
		}
		d, name = h.dir(at), n
	}
	return d.ents[name]
}

// A full volume: the blocks of a file that has just been removed are all
// there is for the next one. If the power goes before the removal is on the
// disk, the removed file is there again, and must hold what it held.
func TestExt4PowerCutFull(t *testing.T) {
	img, err := os.ReadFile(mkfsExt4(t, 4096, "16M", "-g", "1024"))
	if err != nil {
		t.Fatal(err)
	}
	d := &cutDev{safe: bytes.Clone(img), now: img}
	h := mountDev(t, d)
	old := pattern(2<<20, 1)
	h.create(h.root, "old", sIFREG|0644, old)
	fill := h.create(h.root, "fill", sIFREG|0644, nil)
	for off, b := int64(0), pattern(4096, 2); ; off += 4096 {
		if e := h.k.writeAt(fill, off, b); e == -ENOSPC {
			break
		} else if e < 0 {
			t.Fatal(e)
		}
	}
	if err := h.fs.sync(); err != nil {
		t.Fatal(err)
	}
	p, at := filepath.Join(t.TempDir(), "cut.img"), 0
	d.cut = func(d *cutDev) {
		if at++; at%3 != 1 || t.Failed() {
			return
		}
		all := bytes.Clone(d.now)
		cutCheck(t, p, cutState{all, nil, map[string][][]byte{"old": {old}, "new": {pattern(2<<20-8192, 3), nil}}, nil, fmt.Sprintf("write %d", at)}, false)
	}
	h.remove(h.root, "old")
	h.create(h.root, "new", sIFREG|0644, pattern(2<<20-8192, 3))
	if err := h.fs.sync(); err != nil {
		t.Fatal(err)
	}
	if at < 5 {
		t.Fatalf("%d writes only", at)
	}
}
