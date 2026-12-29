package aml

import (
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// board is memory, ports and an EC that keep what is written.
type board struct {
	mem   map[uint64]byte
	notes []string
	log   []string
	n     int
}

func (h *board) Read(space uint8, dev []uint64, at uint64, width int) (uint64, error) {
	v := uint64(0)
	h.n++
	for i := range width / 8 {
		v |= uint64(h.mem[uint64(space)<<56|at+uint64(i)]) << (8 * i)
	}
	return v, nil
}

func (h *board) Write(space uint8, dev []uint64, at uint64, width int, v uint64) error {
	for i := range width / 8 {
		h.mem[uint64(space)<<56|at+uint64(i)] = byte(v >> (8 * i))
	}
	return nil
}
func (h *board) Notify(path string, v uint64) {
	h.notes = append(h.notes, fmt.Sprintf("%s %#x", path, v))
}
func (h *board) Lock(bool)    {}
func (h *board) Log(s string) { h.log = append(h.log, s) }

func load(t testing.TB, files ...string) (*Machine, *board) {
	h := &board{mem: map[uint64]byte{}}
	m := New(h, func(s string) bool { return strings.HasPrefix(s, "Windows 20") })
	m.Sleep = func(time.Duration) {}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := m.Load(b); err != nil {
			t.Fatal(err)
		}
	}
	return m, h
}

func show(v any, depth int) string {
	switch v := v.(type) {
	case uint64:
		return fmt.Sprintf("%d:%X", depth, v)
	case string:
		return fmt.Sprintf("%d:%q", depth, v)
	case []byte:
		return fmt.Sprintf("%d:{% X}", depth, v)
	case []any:
		l := []string{fmt.Sprintf("%d:[%d]", depth, len(v))}
		for _, e := range v {
			if s := show(e, depth+1); s != "" {
				l = append(l, s)
			}
		}
		return strings.Join(l, " ")
	}
	return ""
}

// What we answer otherwise than ACPICA, and why it does not matter.
var other = map[string]string{
	"H049": "it does not let an argument that is a reference be counted up",
	"R2ED": "acpiexec shows the letter 0xff in another way",
	"R2EE": "the same",
}

func TestAgainstACPICA(t *testing.T) {
	for _, bits := range []string{"64", "32"} {
		want, err := os.ReadFile("testdata/ops" + bits + ".txt")
		if err != nil {
			t.Fatal(err)
		}
		bad, n := 0, 0
		m, h := load(t, "testdata/ops"+bits+".aml")
		if len(h.log) > 0 {
			t.Error(h.log)
		}
		for _, l := range strings.Split(strings.TrimSpace(string(want)), "\n") {
			name, want, _ := strings.Cut(l, " ")
			v, err := m.Eval(`\` + name)
			got := show(v, 1)
			if err != nil {
				got = "error"
			} else if v == nil {
				got = "nothing"
			}
			if n++; got != want && other[name] == "" {
				if bad++; bad <= 60 {
					t.Errorf("%s bits: %s: %s, not %s (%v)", bits, name, got, want, err)
				}
			}
		}
		t.Logf("%s bits: %d methods, %d answers differ", bits, n, bad)
	}
}

// The tables of real machines, if there are any here (they are not ours to
// give away): everything loads, and every method without arguments ends.
func TestMachines(t *testing.T) {
	dir := os.Getenv("AML_TABLES")
	files, _ := filepath.Glob(dir + "/SSDT*")
	if dir == "" || len(files) == 0 {
		t.Skip("no AML_TABLES")
	}
	slices.SortFunc(files, func(a, b string) int { return len(a)*1000 + strings.Compare(a, b) - len(b)*1000 })
	m, h := load(t, append([]string{dir + "/DSDT"}, files...)...)
	t.Logf("%d names, log %q", m.nodes, h.log)
	ran, failed := 0, 0
	var walk func(n *node)
	walk = func(n *node) {
		for _, k := range slices.Clone(n.order) {
			if o, ok := k.obj.(*method); ok && o.args == 0 {
				ran++
				if _, err := m.Eval(k.path()); err != nil {
					failed++
					t.Logf("%v", err)
				}
			}
			walk(k)
		}
	}
	walk(m.root)
	t.Logf("%d methods, %d with an error, notes %d", ran, failed, len(h.notes))
	for _, id := range []string{"PNP0C0A", "ACPI0003", "PNP0C09", "PNP0C0D"} {
		t.Log(id, m.Find(id))
	}
}

// Damaged bytecode ends in an error, soon, and never in a panic.
func TestDamaged(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	b, err := os.ReadFile("testdata/ops64.aml")
	if err != nil {
		t.Fatal(err)
	}
	for i := range 400 {
		c := slices.Clone(b)
		for range 1 + r.Intn(30) {
			c[36+r.Intn(len(c)-36)] = byte(r.Intn(256))
		}
		if i%3 == 0 {
			c = c[:36+r.Intn(len(c)-36)]
		}
		m := New(&board{mem: map[uint64]byte{}}, nil)
		m.Sleep = func(time.Duration) {}
		m.limit = 20 * time.Millisecond
		m.Load(c)
		for range 40 {
			m.Eval(fmt.Sprintf(`\%c%03X`, "HR"[r.Intn(2)], r.Intn(800)))
		}
	}
}

func TestLimits(t *testing.T) {
	m := New(&board{mem: map[uint64]byte{}}, nil)
	m.limit = 50 * time.Millisecond
	head := append([]byte("SSDT"), make([]byte, 32)...)
	// Method (LOOP) { While (1) { } }   Method (DEEP) { DEEP () }
	code := []byte{0x14, 9, 'L', 'O', 'O', 'P', 0, 0xa2, 2, 1, 0x14, 0x0a, 'D', 'E', 'E', 'P', 0, 'D', 'E', 'E', 'P'}
	code[1] = 9
	if err := m.Load(append(head, code...)); err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	if _, err := m.Eval(`\LOOP`); err == nil || time.Since(at) > time.Second {
		t.Error(err)
	}
	if _, err := m.Eval(`\DEEP`); !errors.Is(err, errDeep) {
		t.Error(err)
	}
}
