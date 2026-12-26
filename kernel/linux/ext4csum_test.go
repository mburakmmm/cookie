package linux

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The kernel's crc32c with seed ~0, inverted, is standard CRC-32C.
func TestCRC32C(t *testing.T) {
	if got := ^crc32cRaw(^uint32(0), []byte("123456789")); got != 0xe3069283 {
		t.Fatalf("crc32c check value %#x", got)
	}
	// Chaining equals one pass.
	a := crc32cRaw(crc32cRaw(7, []byte("abc")), []byte("def"))
	if b := crc32cRaw(7, []byte("abcdef")); a != b {
		t.Fatalf("chained %#x, one pass %#x", a, b)
	}
}

// TestExt4IndexedDirectory: directories indexed by e2fsck -D (htree with
// inner nodes at a block size of 1 KiB) load whole, a leaf's old tail in
// the root's unused slots changes nothing, and a changed byte in the root,
// an inner node or a leaf is refused.
func TestExt4IndexedDirectory(t *testing.T) {
	src := t.TempDir()
	const n = 6000
	for i := range n {
		if err := os.WriteFile(filepath.Join(src, fmt.Sprintf("a-rather-long-file-name-%05d", i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	img := mkfsExt4(t, 1024, "32M", "-N", "8000", "-d", src)
	if out, err := exec.Command(e2tool(t, "e2fsck"), "-fyD", img).CombinedOutput(); err != nil && len(out) == 0 {
		t.Fatal(err)
	}
	fsck(t, img)
	h := mountTest(t, img)
	x := h.root.x
	if x.flags&ext2IndexFl == 0 || len(h.root.ents) < n {
		t.Fatalf("indexed=%v entries=%d", x.flags&ext2IndexFl != 0, len(h.root.ents))
	}
	b, err := h.fs.readFile(x, 0, x.size)
	if err != nil {
		t.Fatal(err)
	}
	seed, bs := h.fs.inodeSeed(x), int(h.fs.bs)
	inner, leaf := 0, 0
	for s := bs; s < len(b); s += bs {
		if le32(b[s:]) == 0 && int(le16(b[s+4:])) == bs {
			inner = s
		} else {
			leaf = s
		}
	}
	if inner == 0 || leaf == 0 {
		t.Fatalf("no inner node (%d) or leaf (%d)", inner, leaf)
	}
	root := bytes.Clone(b[:bs])
	copy(root[bs-12:], []byte{0, 0, 0, 0, 12, 0, 0, 0xDE}) // (its second half is dx_tail's reserved word)
	c := crc32cRaw(seed, root[:32+8*int(le16(root[34:]))])
	put32(root[bs-4:], crc32cU32(crc32cRaw(c, root[bs-8:bs-4]), 0))
	if !dirBlockCsumOK(seed, root, true, true) {
		t.Error("a leaf's old tail in the root was believed")
	}
	for _, s := range []int{0, inner, leaf} {
		c := bytes.Clone(b[s : s+bs])
		if !dirBlockCsumOK(seed, c, true, s == 0) {
			t.Errorf("block %d refused", s/bs)
		}
		c[40] ^= 1
		if dirBlockCsumOK(seed, c, true, s == 0) {
			t.Errorf("a changed byte in block %d not seen", s/bs)
		}
	}
	// A change writes the directory linear again; e2fsck agrees.
	h.create(h.root, "new", sIFREG|0o644, []byte("x"))
	h.unmount()
	fsck(t, img)
}
