package aml

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Conversions, stores, and fields.

func wrong(what string, v any) error { return fmt.Errorf("aml: %s of %s", what, kindOf(v)) }

func kindOf(v any) string {
	switch v := v.(type) {
	case nil:
		return "nothing"
	case uint64:
		return "an integer"
	case string:
		return "a string"
	case *buffer:
		return "a buffer"
	case *pkg:
		return "a package"
	case *node:
		return v.path()
	}
	return strings.TrimPrefix(fmt.Sprintf("%T", v), "*aml.")
}

func (m *Machine) integer(v any) (uint64, error) {
	v, err := m.value(v)
	if err != nil {
		return 0, err
	}
	switch v := v.(type) {
	case uint64:
		return v & m.ones(), nil
	case string:
		return m.number(v, true), nil
	case *buffer:
		if len(v.b) == 0 {
			return 0, errors.New("aml: the number of an empty buffer")
		}
		var b [8]byte
		copy(b[:m.bits()/8], v.b)
		return binary.LittleEndian.Uint64(b[:]), nil
	}
	return 0, wrong("the number", v)
}

// number reads the digits a string begins with. implied: they are
// hexadecimal in any case (what happens without being asked for).
func (m *Machine) number(s string, implied bool) uint64 {
	s = strings.TrimLeft(s, " \t\n\v\f\r")
	base := uint64(10)
	if len(s) > 1 && s[0] == '0' && (s[1] == 'x' || s[1] == 'X') {
		s, base = s[2:], 16
	}
	if implied {
		base = 16
	}
	v, n := uint64(0), 0
	s = strings.TrimLeft(s, "0")
	for _, c := range []byte(s) {
		d := uint64(99)
		switch {
		case c >= '0' && c <= '9':
			d = uint64(c - '0')
		case c >= 'a' && c <= 'f':
			d = uint64(c-'a') + 10
		case c >= 'A' && c <= 'F':
			d = uint64(c-'A') + 10
		}
		if d >= base || base == 16 && n >= m.bits()/4 {
			break
		}
		if base == 10 && v > (m.ones()-d)/10 {
			break
		}
		v, n = v*base+d, n+1
	}
	return v
}

func (m *Machine) bytes(v any) ([]byte, error) {
	v, err := m.value(v)
	if err != nil {
		return nil, err
	}
	switch v := v.(type) {
	case uint64:
		return binary.LittleEndian.AppendUint64(nil, v)[:m.bits()/8], nil
	case string:
		return append([]byte(v), 0), nil
	case *buffer:
		return v.b, nil
	}
	return nil, wrong("the bytes", v)
}

func (m *Machine) text(v any) (string, error) {
	v, err := m.value(v)
	if err != nil {
		return "", err
	}
	switch v := v.(type) {
	case uint64:
		return fmt.Sprintf("%0*X", m.bits()/4, v), nil
	case string:
		return v, nil
	case *buffer:
		return list(v.b, " ", hex), nil
	}
	return "", wrong("the text", v)
}

func list(b []byte, sep string, f func(byte) string) string {
	l := make([]string, len(b))
	for i, c := range b {
		l[i] = f(c)
	}
	return strings.Join(l, sep)
}

func decimal(c byte) string { return strconv.Itoa(int(c)) }
func hex(c byte) string     { return fmt.Sprintf("0x%02X", c) }

// clone: what is stored is a copy.
func clone(v any, depth int) any {
	switch v := v.(type) {
	case *buffer:
		return &buffer{slices.Clone(v.b)}
	case *pkg:
		if depth > 8 {
			return nil
		}
		p := &pkg{make([]any, len(v.e))}
		for i, e := range v.e {
			p.e[i] = clone(e, depth+1)
		}
		return p
	}
	return v
}

// --- references --------------------------------------------------------------

func (r *ref) get() (any, error) {
	switch {
	case r.node != nil:
		return r.node.obj, nil
	case r.slot != nil:
		return *r.slot, nil
	case r.pk != nil && r.i < len(r.pk.e):
		return r.pk.e[r.i], nil
	case r.buf != nil && r.i < len(r.buf.b):
		return uint64(r.buf.b[r.i]), nil
	case r.str != nil:
		if s, _ := (*r.str).(string); r.i < len(s) {
			return uint64(s[r.i]), nil
		}
	}
	return nil, errors.New("aml: behind the end")
}

// store puts a value into a place. What has a name keeps its type, and so do
// bytes and fields; the others take the value as it is. exact: CopyObject,
// which changes the type of a name.
func (m *Machine) store(to any, v any, exact bool) error {
	switch t := to.(type) {
	case nil: // nowhere
		return nil
	case *field:
		return m.write(t, v)
	case *ref:
		switch {
		case t.slot != nil:
			*t.slot = clone(v, 0)
			return nil
		case t.pk != nil:
			if t.i >= len(t.pk.e) {
				return errors.New("aml: behind the end of a package")
			}
			t.pk.e[t.i] = clone(v, 0)
			return nil
		case t.buf != nil || t.str != nil:
			n, err := m.integer(v)
			if s, ok := v.(string); ok { // (its first letter, as ACPICA does)
				if n = 0; s != "" {
					n = uint64(s[0])
				}
			} else if b, ok := v.(*buffer); ok && len(b.b) > 0 {
				n = uint64(b.b[0])
			} else if err != nil {
				return err
			}
			if t.str != nil {
				s, _ := (*t.str).(string)
				b := []byte(s)
				if t.i >= len(b) {
					return errors.New("aml: behind the end of a string")
				}
				b[t.i] = byte(n)
				*t.str = string(b)
				return nil
			}
			if t.i >= len(t.buf.b) {
				return errors.New("aml: behind the end of a buffer")
			}
			t.buf.b[t.i] = byte(n)
			return nil
		}
		return m.storeNode(t.node, v, exact)
	}
	return wrong("a store to the place", to)
}

func (m *Machine) storeNode(n *node, v any, exact bool) error {
	if exact {
		switch n.obj.(type) {
		case *field, *device, *region, *mutex, *event:
			return wrong("a copy to the place", n)
		}
		n.obj = clone(v, 0)
		return nil
	}
	switch o := n.obj.(type) {
	case *field:
		return m.write(o, v)
	case uint64:
		i, err := m.integer(v)
		if err == nil {
			n.obj = i
		}
		return err
	case string:
		s, err := m.text(v)
		if err == nil {
			n.obj = s
		}
		return err
	case *buffer:
		b, err := m.bytes(v)
		if err != nil {
			return err
		}
		if len(o.b) == 0 {
			o.b = slices.Clone(b)
			return nil
		}
		clear(o.b[copy(o.b, b):])
		return nil
	case *pkg:
		p, ok := v.(*pkg)
		if !ok {
			return wrong("a store to a package", v)
		}
		o.e = clone(p, 0).(*pkg).e // (who refers to it sees it)
		return nil
	case nil:
		n.obj = clone(v, 0)
		return nil
	case *ref, *late:
		n.obj = clone(v, 0)
		return nil
	}
	return wrong("a store to", n)
}

// --- fields --------------------------------------------------------------------

func (m *Machine) read(f *field) (any, error) {
	b := make([]byte, (f.n+7)/8)
	if err := m.move(f, b, false); err != nil {
		return nil, err
	}
	if f.bytes || f.n > m.bits() {
		return &buffer{b}, nil
	}
	var v [8]byte
	copy(v[:], b)
	return binary.LittleEndian.Uint64(v[:]), nil
}

func (m *Machine) write(f *field, v any) error {
	v, err := m.value(v)
	if err != nil {
		return err
	}
	var src []byte
	switch v := v.(type) {
	case string:
		src = []byte(v) // (without the end)
	default:
		if src, err = m.bytes(v); err != nil {
			return err
		}
	}
	b := make([]byte, (f.n+7)/8)
	copy(b, src)
	if f.n%8 != 0 {
		b[len(b)-1] &= 1<<(f.n%8) - 1
	}
	return m.move(f, b, true)
}

// move reads a field into b or writes it from there, in units of its width.
func (m *Machine) move(f *field, b []byte, write bool) error {
	if f.buf != nil { // of a buffer: bit by bit is quick enough
		if f.bit+f.n > 8*len(f.buf.b) {
			return errors.New("aml: a field behind the end of its buffer")
		}
		for i := range f.n {
			at := f.bit + i
			if write {
				f.buf.b[at/8] = f.buf.b[at/8]&^(1<<(at%8)) | b[i/8]>>(i%8)&1<<(at%8)
			} else {
				b[i/8] |= f.buf.b[at/8] >> (at % 8) & 1 << (i % 8)
			}
		}
		return nil
	}
	if f.lock {
		m.h.Lock(true)
		defer m.h.Lock(false)
	}
	if f.bank != nil {
		if err := m.write(f.bank, f.bankV); err != nil {
			return err
		}
	}
	w := f.access
	unit := func(at int, write bool, v uint64) (uint64, error) {
		if f.index != nil { // the register's address is in bytes
			if err := m.write(f.index, uint64(at/8)); err != nil {
				return 0, err
			}
			if write {
				return 0, m.write(f.data, v)
			}
			return m.integer(f.data)
		}
		r, ok := f.region.obj.(*region)
		if !ok {
			return 0, wrong("a field", f.region)
		}
		if uint64(at/8+w/8) > (r.n+uint64(w/8)-1)&^uint64(w/8-1) {
			return 0, fmt.Errorf("aml: byte %#x is outside %s", at/8, f.region.path())
		}
		var dev []uint64
		if r.space == PCIConfig {
			dev = m.function(r.parent)
		}
		if write {
			return 0, m.h.Write(r.space, dev, r.at+uint64(at/8), w, v)
		}
		return m.h.Read(r.space, dev, r.at+uint64(at/8), w)
	}
	for at := f.bit / w * w; at < f.bit+f.n; at += w {
		from, to := max(f.bit, at), min(f.bit+f.n, at+w) // the bits of this unit
		if !write {
			v, err := unit(at, false, 0)
			if err != nil {
				return err
			}
			for i := from; i < to; i++ {
				b[(i-f.bit)/8] |= byte(v>>(i-at)&1) << ((i - f.bit) % 8)
			}
			continue
		}
		v := uint64(0)
		if to-from < w {
			switch f.update {
			case 0:
				var err error
				if v, err = unit(at, false, 0); err != nil {
					return err
				}
			case 1:
				v = ^uint64(0) >> (64 - w)
			}
		}
		for i := from; i < to; i++ {
			v = v&^(1<<(i-at)) | uint64(b[(i-f.bit)/8]>>((i-f.bit)%8)&1)<<(i-at)
		}
		if _, err := unit(at, true, v); err != nil {
			return err
		}
	}
	return nil
}

// function is the way to the PCI function that a node belongs to: the bus
// that the root bridge has, and the _ADR of every device below it.
func (m *Machine) function(n *node) []uint64 {
	var l []uint64
	for ; n != nil; n = n.parent {
		if _, ok := n.obj.(*device); !ok {
			continue
		}
		if m.is(n, "PNP0A03") || m.is(n, "PNP0A08") {
			return append([]uint64{m.inner(n, "_BBN")}, l...)
		}
		if n.kids["_ADR"] != nil {
			l = append([]uint64{m.inner(n, "_ADR")}, l...)
		}
	}
	return append([]uint64{0}, l...)
}
