package aml

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math/bits"
	"slices"
	"strings"
	"time"
)

// frame is a method, or a table, that runs: it reads its bytecode and does
// what it says in the same go.
type frame struct {
	m      *Machine
	scope  *node
	b      []byte
	p      int
	args   [7]any
	locals [8]any
	ret    any
	made   []*node // by a method
	load   bool    // a table: errors are told, and it goes on
}

type outcome int

const (
	goesOn outcome = iota
	doReturn
	doBreak
	doContinue
)

var errEnd = errors.New("aml: the bytecode ends in the middle")

func (x *frame) byte() (byte, error) {
	if x.p >= len(x.b) {
		return 0, errEnd
	}
	x.p++
	return x.b[x.p-1], nil
}

func (x *frame) peek(i int) byte {
	if x.p+i < len(x.b) {
		return x.b[x.p+i]
	}
	return 0
}

func (x *frame) number(n int) (uint64, error) {
	if x.p+n > len(x.b) {
		return 0, errEnd
	}
	var b [8]byte
	copy(b[:], x.b[x.p:x.p+n])
	x.p += n
	return binary.LittleEndian.Uint64(b[:]), nil
}

// length reads a PkgLength and gives where that ends.
func (x *frame) length() (int, error) {
	at := x.p
	n, err := x.lengthOf()
	if err != nil {
		return 0, err
	}
	if at+n > len(x.b) || at+n < x.p {
		return 0, errEnd
	}
	return at + n, nil
}

func (x *frame) lengthOf() (int, error) {
	c, err := x.byte()
	if err != nil || c>>6 == 0 {
		return int(c), err
	}
	v, err := x.number(int(c >> 6))
	return int(c&15) | int(v)<<4, err
}

func isLead(c byte) bool {
	return c >= 'A' && c <= 'Z' || c == '_' || c == '\\' || c == '^' || c == 0x2e || c == 0x2f
}

// name reads a NameString.
func (x *frame) name() (string, error) {
	s := ""
	for c := x.peek(0); c == '\\' || c == '^'; c = x.peek(0) {
		s += string(c)
		x.p++
		if len(s) > 32 {
			return "", errors.New("aml: a bad name")
		}
	}
	n := 1
	switch c := x.peek(0); c {
	case 0:
		if x.p >= len(x.b) {
			return "", errEnd
		}
		x.p++
		return s, nil
	case 0x2e:
		x.p, n = x.p+1, 2
	case 0x2f:
		x.p, n = x.p+2, int(x.peek(1))
	}
	for range n {
		if x.p+4 > len(x.b) {
			return "", errEnd
		}
		for i, c := range x.b[x.p : x.p+4] {
			if !(c >= 'A' && c <= 'Z' || c == '_' || i > 0 && c >= '0' && c <= '9') {
				return "", fmt.Errorf("aml: a bad name, % x", x.b[x.p:x.p+4])
			}
		}
		s += string(x.b[x.p : x.p+4])
		x.p += 4
	}
	return s, nil
}

// declare makes a name in the scope that it is for.
func (x *frame) declare(name string, obj any) (*node, error) {
	if len(name) < 4 {
		return nil, errors.New("aml: a declaration without a name")
	}
	p, last := x.scope, name[len(name)-4:]
	if len(name) > 4 {
		if p = x.scope.find(name[:len(name)-4]); p == nil {
			return nil, badName(name[:len(name)-4])
		}
	}
	if k := p.kids[last]; k != nil {
		if _, ok := k.obj.(*noted); ok || x.load && k.obj == nil {
			k.obj = obj
			return k, nil
		}
		return nil, errors.New("aml: there is already " + k.path())
	}
	if x.m.nodes >= maxNodes {
		return nil, errors.New("aml: too many names")
	}
	k := x.m.add(p, last)
	k.obj = obj
	if !x.load {
		x.made = append(x.made, k)
	}
	return k, nil
}

// within runs f on the bytecode up to end.
func (x *frame) within(end int, f func() (outcome, error)) (outcome, error) {
	was := x.b
	x.b = x.b[:end]
	o, err := f()
	x.b, x.p = was, end
	return o, err
}

func (x *frame) inScope(n *node, end int) (outcome, error) {
	was := x.scope
	x.scope = n
	o, err := x.within(end, x.list)
	x.scope = was
	return o, err
}

// list runs terms to the end.
func (x *frame) list() (outcome, error) {
	if x.m.nest++; x.m.nest > maxNesting {
		return goesOn, errDeep
	}
	defer func() { x.m.nest-- }()
	for x.p < len(x.b) {
		if time.Now().After(x.m.end) {
			return goesOn, errors.New("aml: takes too long")
		}
		at := x.p
		o, err := x.statement()
		if err != nil && x.load {
			x.m.h.Log(fmt.Sprintf("in %s, at %d: %v", x.scope.path(), at, err))
			return goesOn, nil
		}
		if err != nil || o != goesOn {
			return o, err
		}
	}
	return goesOn, nil
}

// statement runs one term whose value nobody wants.
func (x *frame) statement() (outcome, error) {
	m := x.m
	c := x.peek(0)
	switch c {
	case 0xa3, 0xcc: // Noop, BreakPoint
		x.p++
		return goesOn, nil
	case 0xa5:
		x.p++
		return doBreak, nil
	case 0x9f:
		x.p++
		return doContinue, nil
	case 0xa4: // Return
		x.p++
		v, err := x.term()
		if err != nil {
			return goesOn, err
		}
		// A name gives its value; a reference that was made stays one.
		if r, ok := v.(*ref); !ok || r.node != nil && x.named(v) {
			if v, err = m.value(v); err != nil {
				return goesOn, err
			}
		}
		x.ret = clone(v, 0)
		return doReturn, nil
	case 0xa0: // If
		x.p++
		end, err := x.length()
		if err != nil {
			return goesOn, err
		}
		yes := uint64(0)
		if yes, err = x.integer(); err != nil {
			if x.load {
				x.p = end
			}
			return goesOn, err
		}
		o := goesOn
		if yes != 0 {
			o, err = x.within(end, x.list)
		}
		x.p = end
		if err != nil {
			return o, err
		}
		if x.peek(0) == 0xa1 {
			x.p++
			end, err := x.length()
			if err != nil {
				return goesOn, err
			}
			if yes == 0 {
				return x.within(end, x.list)
			}
			x.p = end
		}
		return o, nil
	case 0xa1:
		return goesOn, errors.New("aml: Else without If")
	case 0xa2: // While
		x.p++
		end, err := x.length()
		if err != nil {
			return goesOn, err
		}
		for start := x.p; ; {
			x.p = start
			if time.Now().After(m.end) {
				return goesOn, errors.New("aml: a loop does not end")
			}
			yes, err := x.integer()
			if err != nil {
				return goesOn, err
			}
			if yes == 0 {
				break
			}
			o, err := x.within(end, x.list)
			if err != nil || o == doReturn {
				return o, err
			}
			if o == doBreak {
				break
			}
		}
		x.p = end
		return goesOn, nil
	}
	if done, err := x.declaration(); done || err != nil {
		return goesOn, err
	}
	_, err := x.term()
	return goesOn, err
}

// named: the term before was a plain name, not RefOf or Index.
func (x *frame) named(v any) bool { return !v.(*ref).made() }

func (r *ref) made() bool { return r.i == madeRef }

const madeRef = -1 // of a ref to a node: from RefOf

// integer, value and text are operands.
func (x *frame) integer() (uint64, error) {
	v, err := x.term()
	if err != nil {
		return 0, err
	}
	return x.m.integer(v)
}

func (x *frame) value() (any, error) {
	v, err := x.term()
	if err != nil {
		return nil, err
	}
	return x.m.value(v)
}

// target reads where a result goes; nil: nowhere.
func (x *frame) target() (any, error) {
	c := x.peek(0)
	switch {
	case c == 0 && x.p < len(x.b):
		x.p++
		return nil, nil
	case c == 0x5b && x.peek(1) == 0x31: // Debug
		x.p += 2
		return &ref{slot: new(any)}, nil
	case c >= 0x60 && c <= 0x67:
		x.p++
		return &ref{slot: &x.locals[c-0x60]}, nil
	case c >= 0x68 && c <= 0x6e:
		x.p++
		// An argument that is a reference is the way to what it names.
		if r, ok := x.args[c-0x68].(*ref); ok {
			return r, nil
		}
		return &ref{slot: &x.args[c-0x68]}, nil
	case isLead(c):
		name, err := x.name()
		if err != nil {
			return nil, err
		}
		n := x.scope.find(name)
		if n == nil {
			return nil, badName(name)
		}
		if _, ok := n.obj.(*method); ok {
			v, err := x.invoke(n)
			if err != nil {
				return nil, err
			}
			if _, ok := v.(*ref); ok {
				return v, nil
			}
			return nil, wrong("a store to the result", v)
		}
		return &ref{node: n}, nil
	case c == 0x88 || c == 0x83 || c == 0x71: // Index, DerefOf, RefOf
		v, err := x.term()
		if err != nil {
			return nil, err
		}
		if _, ok := v.(*ref); ok {
			return v, nil
		}
		return nil, wrong("a store to the value", v)
	}
	return nil, fmt.Errorf("aml: %#x is no place", c)
}

// result stores what an operator gave, and gives it on.
func (x *frame) result(v any) (any, error) {
	t, err := x.target()
	if err != nil {
		return nil, err
	}
	return v, x.m.store(t, v, false)
}

func (x *frame) invoke(n *node) (any, error) {
	o := n.obj.(*method)
	args := make([]any, o.args)
	for i := range args {
		v, err := x.term()
		if err != nil {
			return nil, err
		}
		// Values go in; devices and references as they are.
		if r, ok := v.(*ref); !ok || r.node != nil && !r.made() {
			if v, err = x.m.value(v); err != nil {
				return nil, err
			}
		}
		args[i] = v
		if s, ok := v.(*node); ok {
			args[i] = &ref{node: s, i: madeRef}
		}
	}
	return x.m.call(n, args)
}

func (x *frame) term() (any, error) {
	if x.m.nest++; x.m.nest > maxNesting {
		return nil, errDeep
	}
	defer func() { x.m.nest-- }()
	return x.operator()
}

func flag(b bool, m *Machine) uint64 {
	if b {
		return m.ones()
	}
	return 0
}

// encode is a name that was written as text.
func encode(s string) string {
	rest := strings.TrimLeft(s, `\^`)
	out := s[:len(s)-len(rest)]
	for _, p := range strings.Split(rest, ".") {
		if rest != "" {
			out += (p + "____")[:4]
		}
	}
	return out
}

func bcd(v uint64, digits int, to bool) (uint64, error) {
	from, by := uint64(16), uint64(10)
	if to {
		from, by = 10, 16
	}
	r, k := uint64(0), uint64(1)
	for range digits {
		if v%from > 9 {
			return 0, errors.New("aml: no decimal digit")
		}
		r += v % from * k
		v, k = v/from, k*by
	}
	if v != 0 {
		return 0, errors.New("aml: too large for decimal digits")
	}
	return r, nil
}

// operator runs one term that gives something: a value, or a *ref.
func (x *frame) operator() (any, error) {
	m := x.m
	if isLead(x.peek(0)) {
		name, err := x.name()
		if err != nil {
			return nil, err
		}
		n := x.scope.find(name)
		if n == nil {
			return nil, badName(name)
		}
		switch o := n.obj.(type) {
		case *method:
			return x.invoke(n)
		case builtin:
			v, err := x.value()
			if err != nil {
				return nil, err
			}
			return o(m, []any{v})
		}
		return &ref{node: n}, nil
	}
	c, err := x.byte()
	if err != nil {
		return nil, err
	}
	switch c {
	case 0x00:
		return uint64(0), nil
	case 0x01:
		return uint64(1), nil
	case 0xff:
		return m.ones(), nil
	case 0x0a:
		return x.constant(1)
	case 0x0b:
		return x.constant(2)
	case 0x0c:
		return x.constant(4)
	case 0x0e:
		return x.constant(8)
	case 0x0d:
		i := slices.Index(x.b[x.p:], 0)
		if i < 0 {
			return nil, errEnd
		}
		s := string(x.b[x.p : x.p+i])
		x.p += i + 1
		return s, nil
	case 0x11: // Buffer
		end, err := x.length()
		if err != nil {
			return nil, err
		}
		n, err := x.integer()
		if err != nil {
			return nil, err
		}
		if x.p > end || n > maxBuffer {
			return nil, errEnd
		}
		b := make([]byte, max(int(n), end-x.p))
		copy(b, x.b[x.p:end])
		x.p = end
		return &buffer{b}, nil
	case 0x12, 0x13: // Package, VarPackage
		return x.pkg(c == 0x13)
	case 0x60, 0x61, 0x62, 0x63, 0x64, 0x65, 0x66, 0x67:
		v := x.locals[c-0x60]
		if v == nil {
			return nil, fmt.Errorf("aml: Local%d was not set", c-0x60)
		}
		return v, nil
	case 0x68, 0x69, 0x6a, 0x6b, 0x6c, 0x6d, 0x6e:
		v := x.args[c-0x68]
		if v == nil {
			return nil, fmt.Errorf("aml: Arg%d was not set", c-0x68)
		}
		return v, nil
	case 0x70, 0x9d: // Store, CopyObject
		v, err := x.term()
		if err != nil {
			return nil, err
		}
		if r, ok := v.(*ref); !ok || r.node != nil && !r.made() {
			if v, err = m.value(v); err != nil {
				return nil, err
			}
		}
		if v == nil {
			return nil, errors.New("aml: a store of nothing")
		}
		t, err := x.target()
		if err != nil {
			return nil, err
		}
		return v, m.store(t, v, c == 0x9d)
	case 0x71: // RefOf
		t, err := x.target()
		if err != nil {
			return nil, err
		}
		if r, ok := t.(*ref); ok && r.node != nil {
			return &ref{node: r.node, i: madeRef}, nil
		}
		return t, nil
	case 0x72, 0x74, 0x77, 0x79, 0x7a, 0x7b, 0x7c, 0x7d, 0x7e, 0x7f, 0x85:
		a, err := x.integer()
		if err != nil {
			return nil, err
		}
		b, err := x.integer()
		if err != nil {
			return nil, err
		}
		var v uint64
		switch c {
		case 0x72:
			v = a + b
		case 0x74:
			v = a - b
		case 0x77:
			v = a * b
		case 0x79:
			v = a << b
		case 0x7a:
			v = a >> b
		case 0x7b:
			v = a & b
		case 0x7c:
			v = ^(a & b)
		case 0x7d:
			v = a | b
		case 0x7e:
			v = ^(a | b)
		case 0x7f:
			v = a ^ b
		case 0x85:
			if b == 0 {
				return nil, errors.New("aml: divided by zero")
			}
			v = a % b
		}
		return x.result(v & m.ones())
	case 0x75, 0x76: // Increment, Decrement
		t, err := x.target()
		if err != nil {
			return nil, err
		}
		v, err := m.integer(t)
		if err != nil {
			return nil, err
		}
		if v++; c == 0x76 {
			v -= 2
		}
		return v & m.ones(), m.store(t, v&m.ones(), false)
	case 0x78: // Divide: the rest, then the result
		a, err := x.integer()
		if err != nil {
			return nil, err
		}
		b, err := x.integer()
		if err != nil {
			return nil, err
		}
		if b == 0 {
			return nil, errors.New("aml: divided by zero")
		}
		if _, err = x.result(a % b); err != nil {
			return nil, err
		}
		return x.result(a / b)
	case 0x80, 0x81, 0x82: // Not, FindSetLeftBit, FindSetRightBit
		a, err := x.integer()
		if err != nil {
			return nil, err
		}
		switch {
		case c == 0x80:
			a = ^a & m.ones()
		case c == 0x81:
			a = uint64(bits.Len64(a))
		case a != 0:
			a = uint64(bits.TrailingZeros64(a)) + 1
		}
		return x.result(a)
	case 0x73: // Concatenate
		a, err := x.value()
		if err != nil {
			return nil, err
		}
		b, err := x.value()
		if err != nil {
			return nil, err
		}
		v, err := m.concat(a, b)
		if err != nil {
			return nil, err
		}
		return x.result(v)
	case 0x84: // ConcatenateResTemplate
		var l [2][]byte
		for i := range l {
			v, err := x.value()
			if err != nil {
				return nil, err
			}
			b, ok := v.(*buffer)
			if !ok {
				return nil, wrong("the resources", v)
			}
			l[i] = resources(b.b)
		}
		return x.result(&buffer{append(slices.Concat(l[0], l[1]), 0x79, 0)})
	case 0x83: // DerefOf
		v, err := x.term()
		if err != nil {
			return nil, err
		}
		if r, ok := v.(*ref); ok && r.node != nil && !r.made() { // a name that holds one
			if v = r.node.obj; r.node.obj == nil {
				return nil, wrong("DerefOf", r.node)
			}
		}
		switch v := v.(type) {
		case *ref:
			w, err := v.get()
			if err != nil {
				return nil, err
			}
			if w == nil {
				return nil, errors.New("aml: DerefOf of an empty element")
			}
			if _, ok := w.(*ref); ok {
				return w, nil
			}
			return m.value(w)
		case string:
			n := x.scope.find(encode(v))
			if n == nil {
				return nil, badName(v)
			}
			return m.value(&ref{node: n})
		case *late:
			return m.value(v)
		}
		return nil, wrong("DerefOf", v)
	case 0x86: // Notify
		t, err := x.target()
		if err != nil {
			return nil, err
		}
		n, err := x.integer()
		if err != nil {
			return nil, err
		}
		r, ok := t.(*ref)
		if ok && r.node == nil {
			v, _ := r.get()
			r, ok = v.(*ref)
		}
		if !ok || r.node == nil {
			return nil, wrong("Notify", t)
		}
		m.h.Notify(r.node.path(), n)
		return nil, nil
	case 0x87: // SizeOf
		t, err := x.sized()
		if err != nil {
			return nil, err
		}
		switch v := t.(type) {
		case uint64:
			return uint64(m.bits() / 8), nil
		case string:
			return uint64(len(v)), nil
		case *buffer:
			return uint64(len(v.b)), nil
		case *pkg:
			return uint64(len(v.e)), nil
		}
		return nil, wrong("the size", t)
	case 0x88:
		return x.index()
	case 0x89:
		return x.match()
	case 0x8a, 0x8b, 0x8c, 0x8d, 0x8f:
		x.p--
		_, err := x.declaration()
		return nil, err
	case 0x8e: // ObjectType
		return x.kind()
	case 0x90, 0x91: // LAnd, LOr
		a, err := x.integer()
		if err != nil {
			return nil, err
		}
		b, err := x.integer()
		if err != nil {
			return nil, err
		}
		if c == 0x90 {
			return flag(a != 0 && b != 0, m), nil
		}
		return flag(a != 0 || b != 0, m), nil
	case 0x92:
		a, err := x.integer()
		return flag(a == 0, m), err
	case 0x93, 0x94, 0x95: // LEqual, LGreater, LLess
		a, err := x.value()
		if err != nil {
			return nil, err
		}
		b, err := x.value()
		if err != nil {
			return nil, err
		}
		n, err := m.compare(a, b)
		return flag(c == 0x93 && n == 0 || c == 0x94 && n > 0 || c == 0x95 && n < 0, m), err
	case 0x96: // ToBuffer
		v, err := x.value()
		if err != nil {
			return nil, err
		}
		b, err := m.bytes(v)
		if err != nil {
			return nil, err
		}
		return x.result(&buffer{slices.Clone(b)})
	case 0x97, 0x98: // ToDecimalString, ToHexString
		v, err := x.value()
		if err != nil {
			return nil, err
		}
		s := ""
		switch v := v.(type) {
		case string:
			s = v
		case uint64:
			if s = fmt.Sprint(v); c == 0x98 {
				s = fmt.Sprintf("0x%X", v)
			}
		case *buffer:
			if s = list(v.b, ",", decimal); c == 0x98 {
				s = list(v.b, ",", hex)
			}
		default:
			return nil, wrong("the text", v)
		}
		return x.result(s)
	case 0x99: // ToInteger
		v, err := x.value()
		if err != nil {
			return nil, err
		}
		if s, ok := v.(string); ok {
			return x.result(m.number(s, false))
		}
		i, err := m.integer(v)
		if err != nil {
			return nil, err
		}
		return x.result(i)
	case 0x9c: // ToString
		v, err := x.value()
		if err != nil {
			return nil, err
		}
		b, err := m.bytes(v)
		if err != nil {
			return nil, err
		}
		n, err := x.integer()
		if err != nil {
			return nil, err
		}
		if n < uint64(len(b)) {
			b = b[:n]
		}
		if i := slices.Index(b, 0); i >= 0 {
			b = b[:i]
		}
		return x.result(string(b))
	case 0x9e: // Mid
		v, err := x.value()
		if err != nil {
			return nil, err
		}
		from, err := x.integer()
		if err != nil {
			return nil, err
		}
		n, err := x.integer()
		if err != nil {
			return nil, err
		}
		if s, ok := v.(string); ok {
			from = min(from, uint64(len(s)))
			return x.result(s[from:][:min(n, uint64(len(s))-from)])
		}
		b, err := m.bytes(v)
		if err != nil {
			return nil, err
		}
		from = min(from, uint64(len(b)))
		return x.result(&buffer{slices.Clone(b[from:][:min(n, uint64(len(b))-from)])})
	case 0x5b:
		return x.extended()
	}
	return nil, fmt.Errorf("aml: unknown opcode %#x", c)
}

func (x *frame) constant(n int) (any, error) {
	v, err := x.number(n)
	return v & x.m.ones(), err
}

func (x *frame) extended() (any, error) {
	m := x.m
	c, err := x.byte()
	if err != nil {
		return nil, err
	}
	switch c {
	case 0x30:
		return uint64(2), nil
	case 0x31: // Debug, read
		return uint64(0), nil
	case 0x33:
		return uint64(time.Since(m.since) / 100), nil
	case 0x12: // CondRefOf
		var t any
		if isLead(x.peek(0)) {
			name, err := x.name()
			if err != nil {
				return nil, err
			}
			if n := x.scope.find(name); n != nil {
				if _, ok := n.obj.(*noted); !ok {
					t = &ref{node: n, i: madeRef}
				}
			}
		} else if t, err = x.target(); err != nil {
			return nil, err
		}
		to, err := x.target()
		if err != nil {
			return nil, err
		}
		if t == nil {
			return uint64(0), nil
		}
		return m.ones(), m.store(to, t, false)
	case 0x21, 0x22: // Stall (us), Sleep (ms)
		n, err := x.integer()
		if err != nil {
			return nil, err
		}
		d := time.Duration(min(n, 5000)) * time.Millisecond
		if c == 0x21 {
			d = time.Duration(min(n, 1000)) * time.Microsecond
		}
		m.Sleep(d)
		m.end = m.end.Add(min(d, 100*time.Millisecond)) // (sleep is not work, within bounds)
		return nil, nil
	case 0x23: // Acquire: one thing runs at a time, so it is always free
		t, err := x.target()
		if err != nil {
			return nil, err
		}
		if _, err = x.number(2); err != nil {
			return nil, err
		}
		if r, ok := t.(*ref); !ok || r.node == nil {
			return nil, wrong("Acquire", t)
		} else if r.node.parent == m.root && r.node.name == "_GL_" {
			m.h.Lock(true)
		}
		return uint64(0), nil
	case 0x27: // Release
		t, err := x.target()
		if err != nil {
			return nil, err
		}
		if r, ok := t.(*ref); ok && r.node != nil && r.node.parent == m.root && r.node.name == "_GL_" {
			m.h.Lock(false)
		}
		return nil, nil
	case 0x24, 0x26, 0x25: // Signal, Reset, Wait
		t, err := x.target()
		if err != nil {
			return nil, err
		}
		r, ok := t.(*ref)
		if !ok || r.node == nil {
			return nil, wrong("an event", t)
		}
		e, ok := r.node.obj.(*event)
		if !ok {
			return nil, wrong("an event", r.node)
		}
		switch c {
		case 0x24:
			e.n++
		case 0x26:
			e.n = 0
		default: // nobody else could signal while we wait
			if _, err := x.integer(); err != nil {
				return nil, err
			}
			if e.n == 0 {
				return m.ones(), nil
			}
			e.n--
			return uint64(0), nil
		}
		return nil, nil
	case 0x28, 0x29: // FromBCD, ToBCD
		v, err := x.integer()
		if err != nil {
			return nil, err
		}
		if v, err = bcd(v, m.bits()/4, c == 0x29); err != nil {
			return nil, err
		}
		return x.result(v)
	case 0x32: // Fatal
		if _, err = x.number(5); err == nil {
			_, err = x.integer()
		}
		if err == nil {
			err = errors.New("aml: the firmware reports a fatal error")
		}
		return nil, err
	case 0x1f, 0x20: // LoadTable, Load
		return nil, errors.New("aml: loading tables is not supported")
	}
	return nil, fmt.Errorf("aml: unknown opcode 0x5b %#x", c)
}
