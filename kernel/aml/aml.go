// Package aml runs the bytecode (AML) in which a PC's firmware describes
// what is on its board and how to use it: batteries, the charger, the lid,
// the embedded controller. Written from the ACPI specification 6.5; what
// that leaves open was compared with ACPICA's acpiexec (testdata).
//
// The bytecode is the machine's, not a user's, but it is not trusted to be
// right: whatever it does wrong ends the method that it is in, with an
// error. What it reads and writes outside goes through a Host.
package aml

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Host is the machine for the bytecode.
type Host interface {
	// Read and Write access width bits (8 to 64) at an address of a space:
	// SystemMemory, SystemIO, PCIConfig (the address is the register, dev
	// the function's _ADR and those of the bridges before it), EC.
	Read(space uint8, dev []uint64, at uint64, width int) (uint64, error)
	Write(space uint8, dev []uint64, at uint64, width int, v uint64) error
	Notify(path string, v uint64)
	Lock(take bool) // the lock that is shared with the firmware
	Log(string)
}

const (
	SystemMemory, SystemIO, PCIConfig, EC = 0, 1, 2, 3

	maxDepth   = 40              // of methods that call others
	maxNesting = 200             // of terms
	maxBuffer  = 1 << 20         // bytes
	maxTime    = 5 * time.Second // of one evaluation
	maxNodes   = 200000
)

// The objects. An integer is a uint64, a string a string; nil is what was
// never set.
type (
	buffer  struct{ b []byte }
	pkg     struct{ e []any }
	device  struct{ kind string } // Device, Processor, PowerResource, ThermalZone
	mutex   struct{ held int }
	event   struct{ n int }
	noted   struct{} // External: only a name
	builtin func(m *Machine, a []any) (any, error)
	method  struct {
		args  int
		body  []byte
		wide  bool // integers of 64 bits
		scope *node
	}
	region struct {
		space  uint8
		at, n  uint64
		parent *node
	}
	// field is a piece of a region, of an index register, or of a buffer.
	field struct {
		region      *node
		index, data *field // instead of a region
		bank        *field // to be set to bankV before
		bankV       uint64
		buf         *buffer
		bit, n      int
		access      int // bits
		update      int // 0 preserve, 1 ones, 2 zeros
		lock        bool
		bytes       bool // gives a buffer however short it is
	}
	// ref names a place: a node, an element of a package, a byte of a buffer
	// or string, a local or an argument.
	ref struct {
		node *node
		pk   *pkg
		buf  *buffer
		str  *any // that holds a string
		i    int
		slot *any
	}
	// late is a name in a package: looked up when somebody asks.
	late struct {
		name  string
		scope *node
	}
)

type node struct {
	name   string
	parent *node
	kids   map[string]*node
	order  []*node
	obj    any
}

func (n *node) path() string {
	if n.parent == nil {
		return `\`
	}
	p := n.parent.path()
	if p != `\` {
		p += "."
	}
	return p + n.name
}

// Machine is the tables of one machine, loaded.
type Machine struct {
	h     Host
	root  *node
	nodes int
	wide  bool
	end   time.Time
	depth int // of methods
	nest  int
	osi   func(string) bool
	Sleep func(time.Duration)
	since time.Time
	limit time.Duration // of one evaluation
}

var errDeep = errors.New("aml: nested too deeply")

type badName string

func (e badName) Error() string { return "aml: no " + string(e) }

// New gives a machine without tables. known says which systems' names _OSI
// is told to know.
func New(h Host, known func(string) bool) *Machine {
	m := &Machine{h: h, root: &node{name: `\`}, wide: true, osi: known, Sleep: time.Sleep, since: time.Now(), limit: maxTime}
	for _, n := range []string{"_GPE", "_PR_", "_SB_", "_SI_", "_TZ_"} {
		m.add(m.root, n).obj = &device{"Scope"}
	}
	m.add(m.root, "_GL_").obj = &mutex{}
	m.add(m.root, "_REV").obj = uint64(2)
	m.add(m.root, "_OS_").obj = "Microsoft Windows NT"
	m.add(m.root, "_OSI").obj = builtin(func(m *Machine, a []any) (any, error) {
		s, _ := a[0].(string)
		if m.osi != nil && m.osi(s) {
			return m.ones(), nil
		}
		return uint64(0), nil
	})
	return m
}

func (m *Machine) add(p *node, name string) *node {
	n := &node{name: name, parent: p}
	if p.kids == nil {
		p.kids = map[string]*node{}
	}
	p.kids[name] = n
	p.order = append(p.order, n)
	m.nodes++
	return n
}

func (m *Machine) drop(n *node) {
	delete(n.parent.kids, n.name)
	n.parent.order = slices.DeleteFunc(n.parent.order, func(x *node) bool { return x == n })
	m.nodes--
}

func (m *Machine) ones() uint64 {
	if m.wide {
		return ^uint64(0)
	}
	return 0xffffffff
}

func (m *Machine) bits() int {
	if m.wide {
		return 64
	}
	return 32
}

// Load runs a table: the names in it come to be. The first is the DSDT; its
// revision says how wide integers are. What fails is told, and the rest of
// what it was in is left out.
func (m *Machine) Load(table []byte) error {
	if len(table) < 36 {
		return errors.New("aml: a table without a header")
	}
	if string(table[:4]) == "DSDT" {
		m.wide = table[8] >= 2
	}
	m.end = time.Now().Add(m.limit)
	m.depth, m.nest = 0, 0
	x := &frame{m: m, scope: m.root, b: table[36:], load: true}
	_, err := x.list()
	return err
}

// --- what others ask for -----------------------------------------------------

// Find lists the devices that have one of the names as _HID or _CID.
func (m *Machine) Find(ids ...string) (paths []string) {
	m.end = time.Now().Add(m.limit)
	var walk func(n *node)
	walk = func(n *node) {
		for _, k := range n.order {
			if d, ok := k.obj.(*device); ok && d.kind == "Device" && slices.ContainsFunc(ids, func(id string) bool { return m.is(k, id) }) {
				paths = append(paths, k.path())
			}
			walk(k)
		}
	}
	walk(m.root)
	return
}

func (m *Machine) is(n *node, id string) bool {
	same := func(v any) bool {
		switch v := v.(type) {
		case uint64:
			return EISA(uint32(v)) == id
		case string:
			return v == id
		}
		return false
	}
	for _, name := range []string{"_HID", "_CID"} {
		if n.kids[name] == nil {
			continue
		}
		v, err := m.call(n.kids[name], nil)
		if err == nil {
			v, err = m.plain(v, 0)
		}
		if l, ok := v.([]any); ok && err == nil && slices.ContainsFunc(l, same) || err == nil && same(v) {
			return true
		}
	}
	return false
}

// inner is a number that belongs to a node, asked for in the middle of
// something; 0: there is none.
func (m *Machine) inner(n *node, name string) uint64 {
	if k := n.kids[name]; k != nil {
		if v, err := m.call(k, nil); err == nil {
			i, _ := m.integer(v)
			return i
		}
	}
	return 0
}

// EISA is the text of a compressed identifier: PNP0C0A.
func EISA(v uint32) string {
	v = v>>24 | v>>8&0xff00 | v<<8&0xff0000 | v<<24
	return fmt.Sprintf("%c%c%c%04X", '@'+v>>26&31, '@'+v>>21&31, '@'+v>>16&31, v&0xffff)
}

// Has: the name is there.
func (m *Machine) Has(path string) bool { return m.at(path) != nil }

// Devices lists all devices, those that hold others first.
func (m *Machine) Devices() (paths []string) {
	var walk func(n *node)
	walk = func(n *node) {
		for _, k := range n.order {
			if d, ok := k.obj.(*device); ok && d.kind == "Device" {
				paths = append(paths, k.path())
			}
			walk(k)
		}
	}
	walk(m.root)
	return
}

func (m *Machine) at(path string) *node {
	n := m.root
	for _, p := range strings.Split(strings.Trim(path, `\`), ".") {
		if p == "" {
			continue
		}
		if n = n.kids[(p + "____")[:4]]; n == nil {
			return nil
		}
	}
	return n
}

// Eval gives the value of a name, running it if it is a method: a uint64, a
// string, a []byte, or a []any of these; nil: nothing.
func (m *Machine) Eval(path string, args ...any) (any, error) {
	n := m.at(path)
	if n == nil {
		return nil, badName(path)
	}
	m.end = time.Now().Add(m.limit)
	m.depth, m.nest = 0, 0
	for i, a := range args {
		if b, ok := a.([]byte); ok {
			args[i] = &buffer{slices.Clone(b)}
		} else if v, ok := a.(int); ok {
			args[i] = uint64(v)
		}
	}
	v, err := m.call(n, args)
	if err == nil {
		v, err = m.plain(v, 0)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return v, nil
}

// Integer is Eval for a number; no is given if there is none.
func (m *Machine) Integer(path string, no uint64) uint64 {
	if v, err := m.Eval(path); err == nil {
		if n, ok := v.(uint64); ok {
			return n
		}
	}
	return no
}

// Status is _STA, and what it is without: present, working, all.
func (m *Machine) Status(path string) uint64 { return m.Integer(path+"._STA", 15) }

// plain is a value without anything of the machine in it.
func (m *Machine) plain(v any, depth int) (any, error) {
	if depth > 8 {
		return nil, errDeep
	}
	v, err := m.value(v)
	if err != nil {
		return nil, err
	}
	switch v := v.(type) {
	case nil, uint64, string:
		return v, nil
	case *buffer:
		return slices.Clone(v.b), nil
	case *pkg:
		l := make([]any, len(v.e))
		for i, e := range v.e {
			if l[i], err = m.plain(e, depth+1); err != nil {
				var bad badName
				if !errors.As(err, &bad) {
					return nil, err
				}
				l[i] = nil // (a name that is nowhere is no reason to lose the rest)
			}
		}
		return l, nil
	case *node:
		return v.path(), nil
	}
	return nil, nil
}

// value follows references and reads fields: a value, or a *node that has
// none (a device).
func (m *Machine) value(v any) (any, error) {
	for range maxNesting {
		switch x := v.(type) {
		case *late:
			n := x.scope.find(x.name)
			if n == nil {
				return nil, badName(x.name)
			}
			v = &ref{node: n}
		case *ref:
			switch {
			case x.node != nil:
				switch o := x.node.obj.(type) {
				case *method, builtin:
					w, err := m.call(x.node, nil)
					if err != nil {
						return nil, err
					}
					v = w
				case *field, nil, uint64, string, *buffer, *pkg, *ref, *late:
					v = o
				default:
					return x.node, nil
				}
			default:
				w, err := x.get()
				if err != nil {
					return nil, err
				}
				v = w
			}
		case *field:
			return m.read(x)
		default:
			return v, nil
		}
	}
	return nil, errDeep
}

// call runs a method; anything else is its own value.
func (m *Machine) call(n *node, args []any) (any, error) {
	switch o := n.obj.(type) {
	case builtin:
		if len(args) == 0 {
			return nil, errors.New("aml: too few arguments")
		}
		return o(m, args)
	case *method:
		if m.depth >= maxDepth {
			return nil, errDeep
		}
		m.depth++
		wide := m.wide
		defer func() { m.depth-- }()
		x := &frame{m: m, scope: n, b: o.body}
		for i := range min(len(args), o.args, 7) {
			x.args[i] = args[i]
		}
		done, err := x.list()
		m.wide = wide
		for _, k := range x.made { // the names that it made go with it
			if k.parent.kids[k.name] == k {
				m.drop(k)
			}
		}
		if err != nil {
			return nil, err
		}
		if done == doReturn {
			return x.ret, nil
		}
		return nil, nil
	}
	return m.value(&ref{node: n})
}

// find looks a name up as the specification says: a single name also in all
// that surrounds the scope.
func (n *node) find(name string) *node {
	up := name
	at := n
	if strings.HasPrefix(up, `\`) {
		for at.parent != nil {
			at = at.parent
		}
		up = up[1:]
	}
	for strings.HasPrefix(up, "^") {
		if up = up[1:]; at.parent == nil {
			return nil
		}
		at = at.parent
	}
	if up == "" {
		return at
	}
	if len(name) == 4 {
		for ; at != nil; at = at.parent {
			if k := at.kids[name]; k != nil {
				return k
			}
		}
		return nil
	}
	for ; len(up) >= 4 && at != nil; up = up[4:] {
		at = at.kids[up[:4]]
	}
	return at
}
