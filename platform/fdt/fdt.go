// Package fdt is a read-only, allocation-free Flattened Device Tree reader
// (devicetree specification v0.4, structure block version 17).
//
// It operates on raw memory (a base address) so it can run in trap/boot
// context of the Cookie shim: every function is nosplit, performs explicit
// bounds checks against the blob's totalsize, and never allocates.
package fdt

import "unsafe"

const (
	magic        = 0xd00dfeed
	tokBeginNode = 1
	tokEndNode   = 2
	tokProp      = 3
	tokNop       = 4
	tokEnd       = 9
)

// Blob is a validated FDT located at Base.
type Blob struct {
	Base       uintptr
	Size       uint32
	structOff  uint32
	structSize uint32
	stringsOff uint32
	stringsSz  uint32
}

//go:nosplit
func be32(p uintptr) uint32 {
	b := (*[4]byte)(unsafe.Pointer(p))
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

// BE32 reads a big-endian cell.
//
//go:nosplit
func BE32(p uintptr) uint32 { return be32(p) }

// BE64 reads two big-endian cells as one 64-bit value.
//
//go:nosplit
func BE64(p uintptr) uint64 { return uint64(be32(p))<<32 | uint64(be32(p+4)) }

// Open validates the header at base. maxSize bounds totalsize.
//
//go:nosplit
func Open(base uintptr, maxSize uint32) (Blob, bool) {
	var b Blob
	if base == 0 || be32(base) != magic {
		return b, false
	}
	b.Base = base
	b.Size = be32(base + 4)
	b.structOff = be32(base + 8)
	b.stringsOff = be32(base + 12)
	version := be32(base + 20)
	b.stringsSz = be32(base + 32)
	b.structSize = be32(base + 36)
	if b.Size < 40 || b.Size > maxSize || version < 17 {
		return b, false
	}
	if b.structOff > b.Size || b.structSize > b.Size-b.structOff || b.structOff&3 != 0 {
		return b, false
	}
	if b.stringsOff > b.Size || b.stringsSz > b.Size-b.stringsOff {
		return b, false
	}
	return b, true
}

// Prop is a property value inside the blob.
type Prop struct {
	Ptr uintptr
	Len uint32
}

// cstrEq compares the NUL-terminated string at p (bounded by end) with s.
//
//go:nosplit
func cstrEq(p, end uintptr, s string) bool {
	for i := 0; i < len(s); i++ {
		if p+uintptr(i) >= end || *(*byte)(unsafe.Pointer(p + uintptr(i))) != s[i] {
			return false
		}
	}
	return p+uintptr(len(s)) < end && *(*byte)(unsafe.Pointer(p + uintptr(len(s)))) == 0
}

// nodeNameEq matches a node name against want, ignoring a unit address ("@...")
// when want has none.
//
//go:nosplit
func nodeNameEq(p, end uintptr, path string, from, to int) bool {
	n := 0
	for i := from; i < to && i < len(path); i++ {
		if p+uintptr(n) >= end || *(*byte)(unsafe.Pointer(p + uintptr(n))) != strAt(path, i) {
			return false
		}
		n++
	}
	q := p + uintptr(n)
	if q >= end {
		return false
	}
	c := *(*byte)(unsafe.Pointer(q))
	return c == 0 || c == '@'
}

// walker iterates tokens with strict bounds.
type walker struct {
	p, end      uintptr
	strs, strsE uintptr
	depth       int
}

//go:nosplit
func (b Blob) walker() walker {
	return walker{
		p:     b.Base + uintptr(b.structOff),
		end:   b.Base + uintptr(b.structOff) + uintptr(b.structSize),
		strs:  b.Base + uintptr(b.stringsOff),
		strsE: b.Base + uintptr(b.stringsOff) + uintptr(b.stringsSz),
	}
}

// next returns the token kind and, for BEGIN_NODE the name pointer, for PROP
// the name pointer/value. ok=false on malformed data or END.
//
//go:nosplit
func (w *walker) next() (tok uint32, name uintptr, val Prop, ok bool) {
	for {
		if w.p+4 > w.end {
			return 0, 0, val, false
		}
		tok = be32(w.p)
		w.p += 4
		switch tok {
		case tokNop:
			continue
		case tokBeginNode:
			name = w.p
			for {
				if w.p >= w.end {
					return 0, 0, val, false
				}
				c := *(*byte)(unsafe.Pointer(w.p))
				w.p++
				if c == 0 {
					break
				}
			}
			w.p = (w.p + 3) &^ 3
			w.depth++
			return tok, name, val, true
		case tokEndNode:
			if w.depth == 0 {
				return 0, 0, val, false
			}
			w.depth--
			return tok, 0, val, true
		case tokProp:
			if w.p+8 > w.end {
				return 0, 0, val, false
			}
			l := be32(w.p)
			no := be32(w.p + 4)
			w.p += 8
			if uintptr(l) > w.end-w.p || w.strs+uintptr(no) >= w.strsE {
				return 0, 0, val, false
			}
			val = Prop{Ptr: w.p, Len: l}
			w.p = (w.p + uintptr(l) + 3) &^ 3
			return tok, w.strs + uintptr(no), val, true
		default:
			return tok, 0, val, false
		}
	}
}

// Node identifies a node by the struct offset of its BEGIN_NODE token payload.
type Node struct {
	off   uintptr // walker position just after the node's BEGIN_NODE name
	depth int
}

// FindNode finds a node by absolute path of plain names, e.g. "/chosen" or
// "/psci". Unit addresses are ignored when the path element has none.
//
//go:nosplit
func (b Blob) FindNode(path string) (Node, bool) {
	w := b.walker()
	if len(path) == 0 || strAt(path, 0) != '/' {
		return Node{}, false
	}
	// root
	tok, _, _, ok := w.next()
	if !ok || tok != tokBeginNode {
		return Node{}, false
	}
	start := 1
	for start <= len(path) {
		if start == len(path) {
			return Node{off: w.p, depth: w.depth}, true
		}
		end := start
		for end < len(path) && strAt(path, end) != '/' {
			end++
		}
		target := w.depth + 1
		found := false
		for !found {
			tok, name, _, ok := w.next()
			if !ok {
				return Node{}, false
			}
			if tok == tokEndNode && w.depth < target-1 {
				return Node{}, false
			}
			if tok == tokBeginNode && w.depth == target && nodeNameEq(name, w.end, path, start, end) {
				found = true
			}
		}
		start = end + 1
		if end == len(path) {
			return Node{off: w.p, depth: w.depth}, true
		}
	}
	return Node{}, false
}

// Prop returns the named property of node n.
//
//go:nosplit
func (b Blob) Prop(n Node, name string) (Prop, bool) {
	w := b.walker()
	w.p = n.off
	w.depth = n.depth
	for {
		tok, pname, val, ok := w.next()
		if !ok {
			return Prop{}, false
		}
		if tok == tokBeginNode || (tok == tokEndNode && w.depth < n.depth) {
			// Properties precede subnodes; reaching either ends the search.
			return Prop{}, false
		}
		if tok == tokProp && w.depth == n.depth && cstrEq(pname, w.strsE, name) {
			return val, true
		}
	}
}

// FindCompatible returns the first node (any depth) whose "compatible"
// string list contains compat.
//
//go:nosplit
func (b Blob) FindCompatible(compat string) (Node, bool) {
	w := b.walker()
	var cur Node
	for {
		tok, name, val, ok := w.next()
		if !ok {
			return Node{}, false
		}
		if tok == tokBeginNode {
			cur = Node{off: w.p, depth: w.depth}
			continue
		}
		if tok == tokProp && cstrEq(name, w.strsE, "compatible") && StringListContains(val, compat) {
			return cur, true
		}
	}
}

// CountCompatibleUnder counts subnodes at depth parentDepth+1 of the node at
// path whose device_type equals devType (e.g. "/cpus", "cpu").
//
//go:nosplit
func (b Blob) CountDeviceType(path, devType string) int {
	n, ok := b.FindNode(path)
	if !ok {
		return 0
	}
	w := b.walker()
	w.p = n.off
	w.depth = n.depth
	count := 0
	for {
		tok, name, val, ok := w.next()
		if !ok || (tok == tokEndNode && w.depth < n.depth) {
			return count
		}
		if tok == tokProp && w.depth == n.depth+1 && cstrEq(name, w.strsE, "device_type") && PropStringEq(val, devType) {
			count++
		}
	}
}

// StringListContains reports whether a NUL-separated string list holds s.
//
//go:nosplit
func StringListContains(p Prop, s string) bool {
	end := p.Ptr + uintptr(p.Len)
	q := p.Ptr
	for q < end {
		if cstrEq(q, end, s) {
			return true
		}
		for q < end && *(*byte)(unsafe.Pointer(q)) != 0 {
			q++
		}
		q++
	}
	return false
}

// PropStringEq reports whether the property is exactly the string s.
//
//go:nosplit
func PropStringEq(p Prop, s string) bool {
	return uintptr(p.Len) == uintptr(len(s))+1 && cstrEq(p.Ptr, p.Ptr+uintptr(p.Len), s)
}

// Reg reads the idx-th (addr,size) pair of a reg property assuming 2/2 cells.
//
//go:nosplit
func Reg(p Prop, idx int) (addr, size uint64, ok bool) {
	off := uintptr(idx) * 16
	if uintptr(p.Len) < off+16 {
		return 0, 0, false
	}
	return BE64(p.Ptr + off), BE64(p.Ptr + off + 8), true
}

// strAt returns s[i] for 0 <= i < len(s) (callers guarantee the range);
// unchecked so trap-context code cannot reach runtime.panicBounds.
//
//go:nosplit
func strAt(s string, i int) byte {
	return *(*byte)(unsafe.Add(unsafe.Pointer(unsafe.StringData(s)), i))
}

// Cell reads the idx-th 32-bit big-endian cell of a property.
//
//go:nosplit
func Cell(p Prop, idx int) (uint32, bool) {
	off := uintptr(idx) * 4
	if uintptr(p.Len) < off+4 {
		return 0, false
	}
	return BE32(p.Ptr + off), true
}

// NthDeviceType returns the idx-th direct child of the node at path whose
// device_type equals devType (e.g. the idx-th "/cpus" "cpu" node).
//
//go:nosplit
func (b Blob) NthDeviceType(path, devType string, idx int) (Node, bool) {
	n, ok := b.FindNode(path)
	if !ok {
		return Node{}, false
	}
	w := b.walker()
	w.p = n.off
	w.depth = n.depth
	var child Node
	count := 0
	for {
		tok, name, val, ok := w.next()
		if !ok || (tok == tokEndNode && w.depth < n.depth) {
			return Node{}, false
		}
		if tok == tokBeginNode && w.depth == n.depth+1 {
			child = Node{off: w.p, depth: w.depth}
			continue
		}
		if tok == tokProp && w.depth == n.depth+1 && cstrEq(name, w.strsE, "device_type") && PropStringEq(val, devType) {
			if count == idx {
				return child, true
			}
			count++
		}
	}
}

// NthCompatible returns the idx-th node (document order, any depth) whose
// "compatible" list contains compat.
//
//go:nosplit
func (b Blob) NthCompatible(compat string, idx int) (Node, bool) {
	w := b.walker()
	var cur Node
	count := 0
	for {
		tok, name, val, ok := w.next()
		if !ok {
			return Node{}, false
		}
		if tok == tokBeginNode {
			cur = Node{off: w.p, depth: w.depth}
			continue
		}
		if tok == tokProp && cstrEq(name, w.strsE, "compatible") && StringListContains(val, compat) {
			if count == idx {
				return cur, true
			}
			count++
		}
	}
}

// MemReserve returns the idx-th /memreserve/ entry of the header's memory
// reservation block (ok = false at the terminating zero entry or the end).
//
//go:nosplit
func (b Blob) MemReserve(idx int) (addr, size uint64, ok bool) {
	off := be32(b.Base + 16)
	p := uintptr(off) + uintptr(idx)*16
	if p+16 > uintptr(b.Size) || p+16 > uintptr(b.structOff) {
		return 0, 0, false
	}
	addr, size = BE64(b.Base+p), BE64(b.Base+p+8)
	if addr == 0 && size == 0 {
		return 0, 0, false
	}
	return addr, size, true
}

// NthChild returns the idx-th direct child node of the node at path.
//
//go:nosplit
func (b Blob) NthChild(path string, idx int) (Node, bool) {
	n, ok := b.FindNode(path)
	if !ok {
		return Node{}, false
	}
	w := b.walker()
	w.p = n.off
	w.depth = n.depth
	count := 0
	for {
		tok, _, _, ok := w.next()
		if !ok || (tok == tokEndNode && w.depth < n.depth) {
			return Node{}, false
		}
		if tok == tokBeginNode && w.depth == n.depth+1 {
			if count == idx {
				return Node{off: w.p, depth: w.depth}, true
			}
			count++
		}
	}
}
