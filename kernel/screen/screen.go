// Package screen drives the framebuffer the firmware left (UEFI GOP, M14) as
// a display of the DRM layer: one size, no hardware but memory, pictures
// copied by the CPU. What Linux's simpledrm is. While a picture is shown the
// kernel's console keeps its text to itself; it returns when nothing is.
package screen

import (
	"errors"
	"sync"
	"unsafe"

	"cookie/kernel/linux"
	"cookie/shim"
)

// Version is this driver's own: a change to it needs a new one
// (scripts/driver-versions.sh, CHANGELOG.md).
const Version = "0.1.1"

// Screen implements linux.Display.
type Screen struct {
	fb   []byte
	w, h int
	line int  // bytes from one line to the next
	swap bool // red and blue change places
	take func(bool)
	at   func(pa uintptr) uintptr

	mu   sync.Mutex
	bufs map[uint32][]uintptr // the frames of each buffer
	cur  uint32               // the one shown (0: none), from (x, y) of it on
	x, y int
	hide bool // the console does not get the screen back (KD_GRAPHICS)
}

// Open returns the firmware's screen, false if there is none.
func Open() (*Screen, bool) {
	i, ok := shim.Screen()
	if !ok {
		return nil, false
	}
	return &Screen{fb: unsafe.Slice((*byte)(unsafe.Pointer(i.VA)), i.Stride*i.H), w: i.W, h: i.H, line: i.Stride, swap: i.RGB,
		take: shim.ScreenTake, at: shim.PhysToVirt, bufs: map[uint32][]uintptr{}}, true
}

// Info: Linux's name for such a display, which has the one mode only.
func (s *Screen) Info() linux.DisplayInfo {
	return linux.DisplayInfo{Name: "simpledrm", Major: 1, Date: "20200625", Desc: "DRM driver for simple-framebuffer platform devices", Fixed: true}
}

func (s *Screen) Display() (w, h, scanout int, err error) { return s.w, s.h, 0, nil }

func (s *Screen) Create(id uint32, format, w, h int, frames []uintptr) error {
	if id == 0 || w <= 0 || h <= 0 || w*h*4 > len(frames)*shim.PageSize {
		return errors.New("screen: buffer too small")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bufs[id] = frames
	return nil
}

func (s *Screen) Destroy(id uint32) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.bufs, id)
	if s.cur == id {
		s.cur = 0
		s.take(s.hide)
	}
	return nil
}

// Scanout chooses what is shown; the contents come with the next Update.
func (s *Screen) Scanout(_ int, id uint32, x, y, w, h int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id != 0 && (s.bufs[id] == nil || w != s.w || h != s.h) {
		return errors.New("screen: no such buffer or size")
	}
	if (id != 0) != (s.cur != 0) {
		s.take(id != 0 || s.hide)
	}
	s.cur, s.x, s.y = id, x, y
	return nil
}

// Console lets the console draw while there is no picture, or not: the last
// picture stays then.
func (s *Screen) Console(text bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hide = !text
	s.take(s.cur != 0 || s.hide)
}

// Post: a copy takes as long now as later.
func (s *Screen) Post(id uint32, x, y, w, h, stride int) bool { return false }

// Update copies a rectangle of the buffer to the screen, if it is shown.
func (s *Screen) Update(id uint32, x, y, w, h, stride int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id != s.cur || id == 0 {
		return nil
	}
	frames := s.bufs[id]
	x1, y1, x2, y2 := max(x, s.x), max(y, s.y), min(x+w, s.x+s.w), min(y+h, s.y+s.h)
	if x2 <= x1 || y2 <= y1 {
		return nil
	}
	if (y2-1)*stride+x2*4 > len(frames)*shim.PageSize {
		return errors.New("screen: outside the buffer")
	}
	for ; y1 < y2; y1++ {
		dst := s.fb[(y1-s.y)*s.line+(x1-s.x)*4:][:(x2-x1)*4]
		for off := y1*stride + x1*4; len(dst) > 0; {
			in := off % shim.PageSize
			n := min(shim.PageSize-in, len(dst))
			src := unsafe.Slice((*byte)(unsafe.Pointer(s.at(frames[off/shim.PageSize])+uintptr(in))), n)
			if s.swap {
				for i := 0; i < n; i += 4 {
					v := *(*uint32)(unsafe.Pointer(&src[i]))
					*(*uint32)(unsafe.Pointer(&dst[i])) = v&0xff00ff00 | v>>16&0xff | v&0xff<<16
				}
			} else {
				copy(dst, src)
			}
			dst, off = dst[n:], off+n
		}
	}
	return nil
}
