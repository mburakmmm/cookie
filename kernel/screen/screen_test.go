package screen

import (
	"encoding/binary"
	"testing"
	"unsafe"

	"cookie/shim"
)

// Pictures arrive whole over frames in any order, only what is asked for and
// only from the buffer that is shown; the console gets the screen back.
func TestScreen(t *testing.T) {
	const w, h = 100, 60
	const stride, pitch = 4*w + 16, 4*w + 40
	for _, swap := range []bool{false, true} {
		pages := (pitch*h + shim.PageSize - 1) / shim.PageSize
		mem := make([]byte, pages*shim.PageSize)
		frames := make([]uintptr, pages)
		for i := range frames { // backwards
			frames[i] = uintptr(unsafe.Pointer(&mem[(pages-1-i)*shim.PageSize]))
		}
		pix := func(x, y int) []byte {
			o := y*pitch + x*4
			return mem[(pages-1-o/shim.PageSize)*shim.PageSize+o%shim.PageSize:][:4]
		}
		color := func(x, y int) uint32 { return uint32(x)<<16 | uint32(y)<<8 | 0x55 }
		for y := range h {
			for x := range pitch / 4 {
				binary.LittleEndian.PutUint32(pix(x, y), color(x, y))
			}
		}
		taken := false
		s := &Screen{fb: make([]byte, stride*h), w: w, h: h, line: stride, swap: swap, take: func(on bool) { taken = on },
			at: func(pa uintptr) uintptr { return pa }, bufs: map[uint32][]uintptr{}}
		ok := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		expect := func(x1, y1, x2, y2 int) {
			t.Helper()
			for y := range h {
				for x := range stride / 4 {
					want := uint32(0)
					if x >= x1 && x < x2 && y >= y1 && y < y2 {
						want = color(x, y)
						if swap {
							want = want>>16&0xff | want&0xff00 | want&0xff<<16
						}
					}
					if got := binary.LittleEndian.Uint32(s.fb[y*stride+x*4:]); got != want {
						t.Fatalf("pixel %d,%d is %#x, not %#x", x, y, got, want)
					}
				}
			}
		}
		if s.Create(7, 2, pitch/4, h, frames[:pages-1]) == nil {
			t.Fatal("a buffer without memory")
		}
		ok(s.Create(7, 2, pitch/4, h, frames))
		ok(s.Update(7, 0, 0, w, h, pitch))
		expect(0, 0, 0, 0)
		if s.Scanout(0, 8, 0, 0, w, h) == nil || s.Scanout(0, 7, 0, 0, w-1, h) == nil || taken {
			t.Fatal("scanout of nothing, or of another size")
		}
		ok(s.Scanout(0, 7, 0, 0, w, h))
		if !taken {
			t.Fatal("the console still draws")
		}
		ok(s.Update(7, 10, 5, 30, 20, pitch))
		expect(10, 5, 40, 25)
		ok(s.Update(7, 0, 0, w+9, h+9, pitch))
		expect(0, 0, w, h)
		s.Console(false)
		ok(s.Destroy(7))
		if !taken {
			t.Fatal("the console draws though it is hidden")
		}
		if s.Console(true); taken {
			t.Fatal("the console did not get the screen back")
		}
		ok(s.Update(7, 0, 0, w, h, pitch))
	}
}
