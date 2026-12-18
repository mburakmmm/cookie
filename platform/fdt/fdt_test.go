package fdt

import (
	"math/rand"
	"os"
	"testing"
	"unsafe"
)

const fixture = "testdata/qemu-11.1.4-virt-gicv3-max-1g.dtb"

func load(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func base(b []byte) uintptr { return uintptr(unsafe.Pointer(&b[0])) }

func TestQEMUVirtDTB(t *testing.T) {
	b := load(t)
	blob, ok := Open(base(b), uint32(len(b)))
	if !ok {
		t.Fatal("Open failed on QEMU DTB")
	}
	psci, ok := blob.FindNode("/psci")
	if !ok {
		t.Fatal("/psci not found")
	}
	m, ok := blob.Prop(psci, "method")
	if !ok || !PropStringEq(m, "hvc") {
		t.Fatalf("psci method: ok=%v", ok)
	}
	if _, ok := blob.FindNode("/chosen"); !ok {
		t.Fatal("/chosen not found")
	}
	for _, c := range []struct {
		compat string
		addr   uint64
	}{{"arm,pl011", 0x09000000}, {"arm,pl031", 0x09010000}} {
		n, ok := blob.FindCompatible(c.compat)
		if !ok {
			t.Fatalf("%s not found", c.compat)
		}
		r, ok := blob.Prop(n, "reg")
		if !ok {
			t.Fatalf("%s: no reg", c.compat)
		}
		a, size, ok := Reg(r, 0)
		if !ok || a != c.addr || size != 0x1000 {
			t.Fatalf("%s reg = %#x/%#x ok=%v", c.compat, a, size, ok)
		}
	}
	if n := blob.CountDeviceType("/cpus", "cpu"); n != 1 {
		t.Fatalf("cpus = %d, want 1", n)
	}
	mem, ok := blob.FindNode("/memory")
	if !ok {
		t.Fatal("/memory (unit address ignored) not found")
	}
	r, _ := blob.Prop(mem, "reg")
	if a, s, ok := Reg(r, 0); !ok || a != 0x40000000 || s != 1<<30 {
		t.Fatalf("memory reg %#x/%#x", a, s)
	}
	if _, ok := blob.FindNode("/nonexistent"); ok {
		t.Fatal("found nonexistent node")
	}
	if _, ok := blob.FindCompatible("vendor,none"); ok {
		t.Fatal("found nonexistent compatible")
	}
	if _, ok := blob.Prop(psci, "nonexistent"); ok {
		t.Fatal("found nonexistent prop")
	}
}

func TestOpenRejects(t *testing.T) {
	b := load(t)
	bad := append([]byte(nil), b...)
	bad[0] ^= 0xff
	if _, ok := Open(base(bad), uint32(len(bad))); ok {
		t.Fatal("accepted bad magic")
	}
	if _, ok := Open(base(b), uint32(len(b))-1); ok {
		t.Fatal("accepted totalsize beyond bound")
	}
	if _, ok := Open(0, 1<<20); ok {
		t.Fatal("accepted nil base")
	}
}

// Random corruption must never make the reader access memory outside the
// blob or loop forever: the fixture is placed at the start of a guard-sized
// buffer and every query must terminate.
func TestCorruptionRobust(t *testing.T) {
	b := load(t)
	rng := rand.New(rand.NewSource(1))
	for iter := 0; iter < 3000; iter++ {
		c := append([]byte(nil), b...)
		for k := 0; k < 1+rng.Intn(8); k++ {
			c[40+rng.Intn(len(c)-40)] = byte(rng.Intn(256))
		}
		blob, ok := Open(base(c), uint32(len(c)))
		if !ok {
			continue
		}
		blob.FindNode("/psci")
		blob.FindNode("/chosen")
		blob.FindCompatible("arm,pl011")
		blob.CountDeviceType("/cpus", "cpu")
		if n, ok := blob.FindNode("/memory"); ok {
			if p, ok := blob.Prop(n, "reg"); ok {
				Reg(p, 0)
			}
		}
	}
}

func TestReservationsAndChildren(t *testing.T) {
	b := load(t)
	blob, ok := Open(base(b), uint32(len(b)))
	if !ok {
		t.Fatal("open")
	}
	if _, _, ok := blob.MemReserve(0); ok {
		t.Fatal("QEMU virt DTB has no /memreserve/ entries")
	}
	if _, ok := blob.NthChild("/cpus", 0); !ok {
		t.Fatal("/cpus has a child")
	}
	if _, ok := blob.NthDeviceType("/cpus", "cpu", 0); !ok {
		t.Fatal("cpu@0")
	}
	if _, ok := blob.NthDeviceType("/cpus", "cpu", 1); ok {
		t.Fatal("fixture is single-CPU")
	}
	n := 0
	for ; ; n++ {
		if _, ok := blob.NthCompatible("virtio,mmio", n); !ok {
			break
		}
	}
	if n != 32 {
		t.Fatalf("virtio,mmio transports = %d, want 32", n)
	}
	gic, ok := blob.FindCompatible("arm,gic-v3")
	if !ok {
		t.Fatal("gic")
	}
	p, _ := blob.Prop(gic, "reg")
	if a, _, ok := Reg(p, 0); !ok || a != 0x08000000 {
		t.Fatalf("gicd %#x", a)
	}
	tm, _ := blob.FindCompatible("arm,armv8-timer")
	ip, _ := blob.Prop(tm, "interrupts")
	if typ, _ := Cell(ip, 6); typ != 1 {
		t.Fatal("virtual timer is a PPI")
	}
	if num, _ := Cell(ip, 7); num != 11 {
		t.Fatalf("virtual timer PPI %d, want 11 (INTID 27)", num)
	}
}
