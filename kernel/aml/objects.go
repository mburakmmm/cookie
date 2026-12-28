package aml

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Declarations, and the operators on packages and buffers.

// declaration runs the terms that make names. done: it was one.
func (x *frame) declaration() (done bool, err error) {
	m := x.m
	c := x.peek(0)
	switch {
	case c == 0x06: // Alias
		x.p++
		from, err := x.name()
		if err != nil {
			return true, err
		}
		to, err := x.name()
		if err != nil {
			return true, err
		}
		n := x.scope.find(from)
		if n == nil {
			return true, badName(from)
		}
		_, err = x.declare(to, n.obj)
		if err == nil {
			switch n.obj.(type) {
			case uint64, string, nil: // (its own value has only the first)
				x.scope.find(to).obj = &ref{node: n, i: madeRef}
			}
		}
		return true, err
	case c == 0x08: // Name
		x.p++
		name, err := x.name()
		if err != nil {
			return true, err
		}
		v, err := x.value()
		if err != nil {
			return true, err
		}
		_, err = x.declare(name, clone(v, 0))
		return true, err
	case c == 0x10: // Scope
		x.p++
		end, err := x.length()
		if err != nil {
			return true, err
		}
		name, err := x.name()
		if err != nil {
			return true, err
		}
		n := x.scope.find(name)
		if n == nil {
			x.p = end
			if x.load {
				m.h.Log("a scope for what is not there: " + name)
				return true, nil
			}
			return true, badName(name)
		}
		_, err = x.inScope(n, end)
		return true, err
	case c == 0x14: // Method
		x.p++
		end, err := x.length()
		if err != nil {
			return true, err
		}
		name, err := x.name()
		if err != nil {
			return true, err
		}
		f, err := x.byte()
		if err != nil || x.p > end {
			return true, errEnd
		}
		_, err = x.declare(name, &method{args: int(f & 7), body: x.b[x.p:end], wide: m.wide})
		x.p = end
		return true, err
	case c == 0x15: // External
		x.p++
		name, err := x.name()
		if err == nil {
			_, err = x.number(2)
		}
		if err == nil && x.scope.find(name) == nil && len(name) >= 4 {
			x.declare(name, &noted{})
		}
		return true, err
	case c >= 0x8a && c <= 0x8d || c == 0x8f:
		x.p++
		return true, x.piece(map[byte]int{0x8a: 32, 0x8b: 16, 0x8c: 8, 0x8d: 1, 0x8f: 64}[c])
	case c != 0x5b:
		return false, nil
	}
	switch c = x.peek(1); c {
	case 0x01, 0x02: // Mutex, Event
		x.p += 2
		name, err := x.name()
		if err != nil {
			return true, err
		}
		if c == 0x02 {
			_, err = x.declare(name, &event{})
			return true, err
		}
		if _, err = x.byte(); err == nil {
			_, err = x.declare(name, &mutex{})
		}
		return true, err
	case 0x13:
		x.p += 2
		return true, x.piece(0)
	case 0x80: // OperationRegion
		x.p += 2
		name, err := x.name()
		if err != nil {
			return true, err
		}
		space, err := x.byte()
		if err != nil {
			return true, err
		}
		at, err := x.integer()
		if err != nil {
			return true, err
		}
		n, err := x.integer()
		if err != nil {
			return true, err
		}
		_, err = x.declare(name, &region{space, at, n, x.scope})
		return true, err
	case 0x81, 0x86, 0x87: // Field, IndexField, BankField
		x.p += 2
		end, err := x.length()
		if err != nil {
			return true, err
		}
		_, err = x.within(end, func() (outcome, error) { return goesOn, x.fields(c) })
		return true, err
	case 0x82, 0x83, 0x84, 0x85: // Device, Processor, PowerResource, ThermalZone
		x.p += 2
		end, err := x.length()
		if err != nil {
			return true, err
		}
		name, err := x.name()
		if err != nil {
			return true, err
		}
		if _, err = x.number(map[byte]int{0x83: 6, 0x84: 3}[c]); err != nil {
			return true, err
		}
		n, err := x.declare(name, &device{map[byte]string{0x82: "Device", 0x83: "Processor", 0x84: "PowerResource", 0x85: "ThermalZone"}[c]})
		if err != nil {
			x.p = end
			return true, err
		}
		_, err = x.inScope(n, end)
		return true, err
	case 0x88: // DataTableRegion
		return true, errors.New("aml: DataTableRegion is not supported")
	}
	return false, nil
}

// fields reads the pieces of a region.
func (x *frame) fields(kind byte) error {
	place := func() (*node, error) {
		name, err := x.name()
		if err != nil {
			return nil, err
		}
		n := x.scope.find(name)
		if n == nil {
			return nil, badName(name)
		}
		return n, nil
	}
	of := func() (*field, error) {
		n, err := place()
		if err != nil {
			return nil, err
		}
		f, ok := n.obj.(*field)
		if !ok {
			return nil, wrong("a field", n)
		}
		return f, nil
	}
	var all field
	var err error
	if kind == 0x86 {
		if all.index, err = of(); err == nil {
			all.data, err = of()
		}
	} else {
		if all.region, err = place(); err == nil && kind == 0x87 {
			if all.bank, err = of(); err == nil {
				all.bankV, err = x.integer()
			}
		}
	}
	if err != nil {
		return err
	}
	if all.region != nil {
		if _, ok := all.region.obj.(*region); !ok {
			return wrong("a field", all.region)
		}
	}
	access := func(c byte) int {
		if n := []int{8, 8, 16, 32, 64}; int(c&15) < len(n) {
			return n[c&15]
		}
		return 0 // by whole buffers: of buses that we do not have
	}
	c, err := x.byte()
	if err != nil {
		return err
	}
	all.access, all.lock, all.update = access(c), c>>4&1 != 0, int(c>>5&3)
	for bit := 0; x.p < len(x.b); {
		switch c := x.peek(0); c {
		case 0x00:
			x.p++
			n, err := x.lengthOf()
			if err != nil {
				return err
			}
			bit += n
		case 0x01, 0x03:
			x.p++
			v, err := x.number(map[byte]int{1: 2, 3: 3}[c])
			if err != nil {
				return err
			}
			all.access = access(byte(v))
		case 0x02: // the connection of a bus
			return errors.New("aml: fields of buses are not supported")
		default:
			if x.p+4 > len(x.b) {
				return errEnd
			}
			at := x.p
			if x.p++; !isLead(c) || c == '\\' || c == '^' || c < 'A' {
				return errors.New("aml: a bad field")
			}
			x.p = at + 4
			name := string(x.b[at:x.p])
			n, err := x.lengthOf()
			if err != nil {
				return err
			}
			f := all
			f.bit, f.n = bit, n
			if n > 8*maxBuffer || bit > 1<<40 {
				return errors.New("aml: a field without bounds")
			}
			if f.access == 0 {
				return errors.New("aml: fields of buses are not supported")
			}
			if n > 0 {
				if _, err := x.declare(name, &f); err != nil {
					return err
				}
			}
			bit += n
		}
	}
	return nil
}

// piece makes a field of a buffer; n = 0: as many bits as it says.
func (x *frame) piece(n int) error {
	v, err := x.value()
	if err != nil {
		return err
	}
	b, ok := v.(*buffer)
	if !ok {
		return wrong("a field", v)
	}
	at, err := x.integer()
	if err != nil {
		return err
	}
	any0 := n == 0
	switch n {
	case 0:
		k, err := x.integer()
		if err != nil {
			return err
		}
		if k == 0 || k > 8*maxBuffer {
			return errors.New("aml: a field without bits")
		}
		n = int(k)
	case 1:
	default:
		at *= 8
	}
	name, err := x.name()
	if err != nil {
		return err
	}
	if at > uint64(8*len(b.b)) || int(at)+n > 8*len(b.b) {
		return errors.New("aml: a field behind the end of its buffer")
	}
	_, err = x.declare(name, &field{buf: b, bit: int(at), n: n, bytes: any0})
	return err
}

func (x *frame) pkg(variable bool) (any, error) {
	end, err := x.length()
	if err != nil {
		return nil, err
	}
	var n uint64
	if variable {
		n, err = x.integer()
	} else {
		n, err = x.number(1)
	}
	if err != nil {
		return nil, err
	}
	if n > 1<<16 {
		return nil, errors.New("aml: a package without bounds")
	}
	p := &pkg{make([]any, n)}
	_, err = x.within(end, func() (outcome, error) {
		for i := 0; x.p < len(x.b); i++ {
			var v any
			var err error
			if isLead(x.peek(0)) {
				var name string
				if name, err = x.name(); err == nil {
					v = &late{name, x.scope}
				}
			} else {
				v, err = x.value()
			}
			if err != nil {
				return goesOn, err
			}
			if i < len(p.e) {
				p.e[i] = v
			}
		}
		return goesOn, nil
	})
	return p, err
}

// index is Index: a reference to an element.
func (x *frame) index() (any, error) {
	var at *any // where a string is, which is changed in its place
	switch c := x.peek(0); {
	case c >= 0x60 && c <= 0x67:
		at = &x.locals[c-0x60]
	case c >= 0x68 && c <= 0x6e:
		at = &x.args[c-0x68]
	case isLead(c):
		was := x.p
		if name, err := x.name(); err == nil {
			if n := x.scope.find(name); n != nil {
				at = &n.obj
			}
		}
		x.p = was
	}
	r, err := x.sized()
	if err != nil {
		return nil, err
	}
	i, err := x.integer()
	if err != nil {
		return nil, err
	}
	v := &ref{i: int(min(i, 1<<30))}
	size := 0
	switch o := r.(type) {
	case *pkg:
		v.pk, size = o, len(o.e)
	case *buffer:
		v.buf, size = o, len(o.b)
	case string:
		if at != nil {
			if _, ok := (*at).(string); !ok {
				at = nil
			}
		}
		if at == nil {
			at = &r
		}
		v.str, size = at, len(o)
	default:
		return nil, wrong("Index", r)
	}
	if i >= uint64(size) {
		return nil, fmt.Errorf("aml: element %d of %d", i, size)
	}
	t, err := x.target()
	if err != nil {
		return nil, err
	}
	return v, x.m.store(t, v, false)
}

// sized reads an operand and gives the object itself, not a copy.
func (x *frame) sized() (any, error) {
	v, err := x.term()
	if err != nil {
		return nil, err
	}
	return x.m.value(v)
}

var kinds = map[string]uint64{"Device": 6, "PowerResource": 11, "Processor": 12, "ThermalZone": 13}

func (x *frame) kind() (any, error) {
	var v any
	var err error
	if c := x.peek(0); c == 0x5b && x.peek(1) == 0x31 {
		x.p += 2
		return uint64(16), nil
	} else if isLead(c) {
		name, err := x.name()
		if err != nil {
			return nil, err
		}
		n := x.scope.find(name)
		if n == nil {
			return nil, badName(name)
		}
		v = &ref{node: n}
	} else if v, err = x.term(); err != nil {
		if strings.Contains(err.Error(), "was not set") {
			return uint64(0), nil
		}
		return nil, err
	}
	for range 10 {
		switch o := v.(type) {
		case *ref:
			if o.node == nil {
				if v, err = o.get(); err != nil {
					return nil, err
				}
				continue
			}
			v = o.node.obj
		case *late:
			n := o.scope.find(o.name)
			if n == nil {
				return nil, badName(o.name)
			}
			v = n.obj
		case uint64:
			return uint64(1), nil
		case string:
			return uint64(2), nil
		case *buffer:
			return uint64(3), nil
		case *pkg:
			return uint64(4), nil
		case *field:
			if o.buf != nil {
				return uint64(14), nil
			}
			return uint64(5), nil
		case *device:
			return kinds[o.kind], nil
		case *event:
			return uint64(7), nil
		case *method, builtin:
			return uint64(8), nil
		case *mutex:
			return uint64(9), nil
		case *region:
			return uint64(10), nil
		default:
			return uint64(0), nil
		}
	}
	return uint64(0), nil
}

// match is Match: the first element from a place for which two comparisons
// hold.
func (x *frame) match() (any, error) {
	v, err := x.value()
	if err != nil {
		return nil, err
	}
	p, ok := v.(*pkg)
	if !ok {
		return nil, wrong("Match", v)
	}
	var op [2]byte
	var with [2]any
	for i := range op {
		if op[i], err = x.byte(); err != nil {
			return nil, err
		}
		if with[i], err = x.value(); err != nil {
			return nil, err
		}
	}
	from, err := x.integer()
	if err != nil {
		return nil, err
	}
	for i := from; i < uint64(len(p.e)); i++ {
		e, err := x.m.value(p.e[i])
		if err != nil || e == nil {
			continue
		}
		all := true
		for j := range op {
			if op[j] == 0 {
				continue
			}
			n, err := x.m.compare(e, with[j])
			if err != nil || op[j] > 5 {
				all = false
				break
			}
			all = all && []bool{1: n == 0, 2: n <= 0, 3: n < 0, 4: n >= 0, 5: n > 0}[op[j]]
		}
		if all {
			return i, nil
		}
	}
	return x.m.ones(), nil
}

// compare: the second operand becomes what the first is.
func (m *Machine) compare(a, b any) (int, error) {
	switch a := a.(type) {
	case uint64:
		n, err := m.integer(b)
		switch {
		case a < n:
			return -1, err
		case a > n:
			return 1, err
		}
		return 0, err
	case string:
		s, err := m.text(b)
		return strings.Compare(a, s), err
	case *buffer:
		c, err := m.bytes(b)
		return bytes.Compare(a.b, c), err
	}
	return 0, wrong("a comparison", a)
}

func (m *Machine) concat(a, b any) (any, error) {
	switch a := a.(type) {
	case uint64, *buffer:
		if _, ok := a.(uint64); ok {
			n, err := m.integer(b)
			if err != nil {
				return nil, err
			}
			b = n
		}
		x, err := m.bytes(a)
		if err != nil {
			return nil, err
		}
		y, err := m.bytes(b)
		if err != nil {
			return nil, err
		}
		if len(x)+len(y) > maxBuffer {
			return nil, errors.New("aml: a buffer without bounds")
		}
		return &buffer{slices.Concat(x, y)}, nil
	}
	s, err := m.text(a)
	if err != nil {
		return nil, err
	}
	t, err := m.text(b)
	if len(s)+len(t) > maxBuffer {
		return nil, errors.New("aml: a string without bounds")
	}
	return s + t, err
}

// resources is a list of resources without its end.
func resources(b []byte) []byte {
	for i := 0; i < len(b); {
		n := int(b[i]&7) + 1
		if b[i]&0x80 != 0 {
			if i+3 > len(b) {
				return b[:i]
			}
			n = int(b[i+1]) | int(b[i+2])<<8 + 3
		} else if b[i]>>3 == 15 {
			return b[:i]
		}
		i += n
	}
	return b
}
