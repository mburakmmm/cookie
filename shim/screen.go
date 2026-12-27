package shim

// The console on a linear framebuffer of 32-bit pixels (M14): what goes to
// the serial port is drawn as well. Output only, ASCII; escape sequences are
// skipped. All of it runs in trap context, under the lock (or on the last
// CPU): nosplit, no allocation.

import (
	"unsafe"

	"cookie/arch"
)

const (
	screenCols  = 320
	screenRows  = 160
	screenInk   = 0x00c8c8c8 // grey: the same in both byte orders
	screenPaper = 0
)

// screenHold: after an abnormal end the machine stays on, its last lines on
// the screen, if no serial port has taken them.
//
//go:nosplit
func screenHold() {
	if screenVA == 0 || uartPresent() || finalCode == 0 || resetRequested {
		return
	}
	screenRedraw() // (another CPU may have been copying a picture)
	puts("[shim] stopped; the machine can be switched off\n")
	arch.Halt()
}

var (
	screenVA     uintptr // 0: no screen
	screenStride uintptr // bytes per line
	screenShift  uintptr // log2 of the pixels per font pixel, both ways
	screenW      int     // columns, rows
	screenH      int
	screenX      int // the cursor
	screenY      int
	screenPixW   uintptr // pixels
	screenPixH   uintptr
	screenRGB    bool
	screenTaken  bool                         // a picture is shown: the text is only kept
	screenEsc    uint8                        // 1: after ESC, 2: in ESC [ ...
	screenText   [screenRows][screenCols]byte // what is drawn (0 as ' '): reading the framebuffer is slow
)

// screenFits: a geometry the console can use, all of it inside size bytes.
//
//go:nosplit
func screenFits(size uintptr, w, h, stride uint32) bool {
	return w >= 320 && h >= 200 && w <= 16384 && h <= 16384 && stride >= w && stride <= 32768 &&
		uintptr(stride)*uintptr(h)*4 <= size && size <= 1<<30
}

// screenOn clears the framebuffer at va and starts the console on it.
//
//go:nosplit
func screenOn(va uintptr, w, h, stride uint32) {
	screenStride, screenShift = uintptr(stride)*4, 0
	if w >= 2560 {
		screenShift = 1
	}
	screenW = min(int(w)>>3>>(screenShift&1), screenCols)
	screenH = min(int(h)>>4>>(screenShift&1), screenRows)
	screenX, screenY, screenEsc = 0, 0, 0
	screenPixW, screenPixH, screenTaken = uintptr(w), uintptr(h), false
	for i := uintptr(0); i < screenRows*screenCols; i++ {
		*(*byte)(unsafe.Pointer(uintptr(unsafe.Pointer(&screenText)) + i)) = ' '
	}
	screenVA = va
	screenRedraw()
}

// screenRedraw draws everything again.
//
//go:nosplit
func screenRedraw() {
	for y := uintptr(0); y < screenPixH; y++ {
		for x := uintptr(0); x < screenPixW; x++ {
			*(*uint32)(unsafe.Pointer(screenVA + y*screenStride + x*4)) = screenPaper
		}
	}
	for y := 0; y < screenH; y++ {
		for x := 0; x < screenW; x++ {
			if c := *screenCell(x, y); c != ' ' {
				screenDraw(x, y, c)
			}
		}
	}
}

// screenLast gives the screen back to the console for the last words of a
// kernel that ends abnormally.
//
//go:nosplit
func screenLast() {
	if screenVA != 0 && screenTaken {
		screenTaken = false
		screenRedraw()
	}
}

// ScreenInfo is the framebuffer the firmware left: 32-bit pixels, blue in
// the lowest byte, or red (RGB).
type ScreenInfo struct {
	VA           uintptr
	W, H, Stride int // Stride: bytes
	RGB          bool
}

// Screen returns the framebuffer the console is on; false: none.
func Screen() (ScreenInfo, bool) {
	return ScreenInfo{VA: screenVA, W: int(screenPixW), H: int(screenPixH), Stride: int(screenStride), RGB: screenRGB}, screenVA != 0
}

// ScreenTake stops the console's drawing (true), or lets it draw all of its
// text again.
func ScreenTake(on bool) {
	d := apiLock()
	if screenVA != 0 && on != screenTaken {
		screenTaken = on
		if !on {
			screenRedraw()
		}
	}
	apiUnlock(d)
}

// screenCell is where the character of a cell is kept.
//
//go:nosplit
func screenCell(x, y int) *byte {
	return (*byte)(unsafe.Pointer(uintptr(unsafe.Pointer(&screenText)) + uintptr(y)*screenCols + uintptr(x)))
}

// screenSet puts c in a cell unless it is there already.
//
//go:nosplit
func screenSet(x, y int, c byte) {
	if x < 0 || y < 0 || x >= screenW || y >= screenH {
		return
	}
	cell := screenCell(x, y)
	if *cell == c {
		return
	}
	*cell = c
	if !screenTaken {
		screenDraw(x, y, c)
	}
}

//go:nosplit
func screenDraw(x, y int, c byte) {
	if c < ' ' || c > '~' {
		c = '?'
	}
	glyph := uintptr(unsafe.Pointer(unsafe.StringData(screenFont))) + uintptr(c-' ')*16
	line := screenVA + uintptr(y)*(16<<(screenShift&1))*screenStride + uintptr(x)*(8*4<<(screenShift&1))
	for r := uintptr(0); r < 16<<(screenShift&1); r++ {
		bits := uint32(*(*byte)(unsafe.Pointer(glyph + r>>(screenShift&1))))
		for p := uintptr(0); p < 8<<(screenShift&1); p++ {
			v := uint32(screenPaper)
			if bits<<(p>>(screenShift&1)&7)&0x80 != 0 {
				v = screenInk
			}
			*(*uint32)(unsafe.Pointer(line + p*4)) = v
		}
		line += screenStride
	}
}

// screenLine moves the cursor to the next line. At the bottom the text moves
// up by an eighth of the screen, so that not every line costs a redraw.
//
//go:nosplit
func screenLine() {
	screenX = 0
	if screenY++; screenY < screenH {
		return
	}
	n := max(screenH/8, 1)
	for y := 0; y < screenH; y++ {
		for x := 0; x < screenW; x++ {
			c := byte(' ')
			if y+n < screenH {
				c = *screenCell(x, y+n)
			}
			screenSet(x, y, c)
		}
	}
	screenY = screenH - n
}

//go:nosplit
func screenPutc(c byte) {
	if screenVA == 0 {
		return
	}
	switch {
	case screenEsc == 1:
		screenEsc = 0
		if c == '[' {
			screenEsc = 2
		}
	case screenEsc == 2:
		if c >= '@' && c <= '~' {
			screenEsc = 0
		}
	case c == 0x1b:
		screenEsc = 1
	case c == '\n':
		screenLine()
	case c == '\r':
		screenX = 0
	case c == '\b':
		screenX = max(screenX-1, 0)
	case c == '\t':
		if screenX = screenX&^7 + 8; screenX >= screenW {
			screenLine()
		}
	case c < ' ' || c == 0x7f || c&0xc0 == 0x80: // (the rest of a UTF-8 character)
	default:
		if screenX >= screenW {
			screenLine()
		}
		screenSet(screenX, screenY, c)
		screenX++
	}
}
