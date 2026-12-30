package shim

// Not inlined: a caller with many of them would take their frames and
// variables many times over, and stacks are short here.

// uartVA is the physmap address of the PL011 (from the FDT via the stub).
var uartVA uintptr

//go:nosplit
func putc(c byte) {
	crashPutc(c)
	uartPutc(c)
}

//go:nosplit
//go:noinline
func puts(s string) {
	for i := 0; i < len(s); i++ {
		putc(s[i])
	}
}

//go:nosplit
//go:noinline
func putHex(v uint64) {
	puts("0x")
	for shift := 60; shift >= 0; shift -= 4 {
		d := byte(v>>uint(shift)) & 0xf
		if d < 10 {
			putc('0' + d)
		} else {
			putc('a' + d - 10)
		}
	}
}

//go:nosplit
//go:noinline
func putDec(v uint64) {
	var buf [32]byte
	i := 32
	for {
		i--
		buf[i&31] = byte('0' + v%10)
		v /= 10
		if v == 0 || i <= 12 {
			break
		}
	}
	for ; i < 32; i++ {
		putc(buf[i&31])
	}
}

//go:nosplit
func putInt(v int64) {
	if v < 0 {
		putc('-')
		putDec(uint64(-v))
		return
	}
	putDec(uint64(v))
}

// logs prints "[shim] " + s + "\n".
//
//go:nosplit
func logs(s string) {
	puts("[shim] ")
	puts(s)
	putc('\n')
}

//go:nosplit
func logHex(s string, v uint64) {
	puts("[shim] ")
	puts(s)
	putHex(v)
	putc('\n')
}

//go:nosplit
func logDec(s string, v uint64) {
	puts("[shim] ")
	puts(s)
	putDec(v)
	putc('\n')
}
