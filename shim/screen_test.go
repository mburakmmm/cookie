package shim

import (
	"strings"
	"testing"
	"unsafe"
)

// The console draws what was written, wraps, scrolls, and never leaves the
// framebuffer.
func TestScreen(t *testing.T) {
	for _, g := range []struct{ w, h, stride uint32 }{{800, 600, 800}, {1920, 1080, 2048}, {1366, 768, 1376}, {2560, 1440, 2560}} {
		const guard = 0x5a5a5a5a
		fb := make([]uint32, g.stride*g.h+1024)
		for i := range fb {
			fb[i] = guard
		}
		size := uintptr(g.stride*g.h) * 4
		if !screenFits(size, g.w, g.h, g.stride) || screenFits(size-1, g.w, g.h, g.stride) {
			t.Fatalf("%v: screenFits", g)
		}
		screenOn(uintptr(unsafe.Pointer(&fb[512])), g.w, g.h, g.stride)
		put := func(s string) {
			for i := range len(s) {
				screenPutc(s[i])
			}
		}
		row := func(y int) string { return strings.TrimRight(string(screenText[y][:screenW]), " ") }
		put("ab\tc\b\x1b[1;31mD\x1b[0m\r\nx" + strings.Repeat("y", screenW))
		if row(0) != "ab      D" || row(1) != "x"+strings.Repeat("y", screenW-1) || row(2) != "y" {
			t.Fatalf("%v: %q %q %q", g, row(0), row(1), row(2))
		}
		for range 3 * screenH {
			put("line of text ~!\n")
		}
		put("last é")
		if row(screenY) != "last \xc3" || row(screenY-1) != "line of text ~!" {
			t.Fatalf("%v: after scrolling %q %q", g, row(screenY-1), row(screenY))
		}
		// Every cell's pixels are its character's.
		s := 1 << screenShift
		for y := range screenH * 16 * s {
			for x := range screenW * 8 * s {
				c := screenText[y/(16*s)][x/(8*s)]
				if c > '~' {
					c = '?'
				}
				want := uint32(screenPaper)
				if screenFont[int(c-' ')*16+y/s%16]&(0x80>>(x/s%8)) != 0 {
					want = screenInk
				}
				if got := fb[512+y*int(g.stride)+x]; got != want {
					t.Fatalf("%v: pixel %d,%d of %q is %#x", g, x, y, c, got)
				}
			}
		}
		for i := range fb {
			at := i - 512
			if (at < 0 || at >= int(g.stride*g.h) || at%int(g.stride) >= int(g.w)) && fb[i] != guard {
				t.Fatalf("%v: wrote outside the screen, at %d", g, at)
			}
		}
	}
	screenVA = 0
}
