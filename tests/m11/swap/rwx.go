package main

import (
	"encoding/binary"
	"sync"
	"syscall"
	"unsafe"
)

// Memory that is writable and executable, as programs that compile while
// they run ask for (the JavaScript of browsers).

func code(at uintptr) func(a, b uintptr) uintptr {
	p := &struct{ pc uintptr }{at}
	return *(*func(a, b uintptr) uintptr)(unsafe.Pointer(&p))
}

func ints(v ...uint32) (b []byte) {
	for _, x := range v {
		b = binary.LittleEndian.AppendUint32(b, x)
	}
	return
}

func rwx() {
	const all = syscall.PROT_READ | syscall.PROT_WRITE | syscall.PROT_EXEC
	m, e := syscall.Mmap(-1, 0, 4*page, all, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	if say("mmap rwx", no(e)); e != nil {
		return
	}
	at := uintptr(unsafe.Pointer(&m[0]))
	sync1 := func(uintptr) {}
	if len(flushCode) > 0 {
		x, _ := syscall.Mmap(-1, 0, page, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
		copy(x, flushCode)
		say("mprotect rx", no(syscall.Mprotect(x, syscall.PROT_READ|syscall.PROT_EXEC)))
		f := code(uintptr(unsafe.Pointer(&x[0])))
		sync1 = func(a uintptr) { f(a, 0) }
	}
	good := 0
	for i := range 2000 { // written and run in turn, in one place
		copy(m, gives(uint32(i)))
		if sync1(at); code(at)(0, 0) == uintptr(i) {
			good++
		}
	}
	say("rewritten and run", good)
	// The code changes itself: the store and what it stores are in one page.
	copy(m[page:], patchSelf)
	for i := range 8 {
		sync1(at + page + uintptr(i*64))
	}
	good = 0
	for i := range 2000 {
		if code(at+page)(at+page+patchAt, uintptr(patch(uint32(i)))) == uintptr(i) {
			good++
		}
	}
	say("code that changes itself", good)
	// Two threads: one writes in the page that the other one runs.
	copy(m[2*page:], gives(7))
	sync1(at + 2*page)
	var g sync.WaitGroup
	g.Add(2)
	bad := 0
	go func() {
		defer g.Done()
		for i := range 200000 {
			m[2*page+1024+i%1024] = byte(i)
		}
	}()
	go func() {
		defer g.Done()
		for range 200000 {
			if code(at+2*page)(0, 0) != 7 {
				bad++
			}
		}
	}()
	g.Wait()
	say("two threads", bad)
	// A fork: both may still run the code, and each has its own from the first
	// write on.
	copy(m, gives(11))
	sync1(at)
	own := gives(12)
	pid := fork()
	if pid == 0 {
		r := code(at)(0, 0)
		copy(m, own)
		sync1(at)
		r = r<<8 | code(at)(0, 0)
		ok := uintptr(1)
		if r == 11<<8|12 {
			ok = 0
		}
		syscall.RawSyscall(syscall.SYS_EXIT_GROUP, ok, 0, 0)
	}
	before := code(at)(0, 0)
	var ws syscall.WaitStatus
	syscall.Wait4(pid, &ws, 0, nil)
	after := code(at)(0, 0)
	copy(m, gives(13))
	sync1(at)
	say("forked", before, after, code(at)(0, 0), "child", ws)
	// Taken away and given again.
	say("to r", no(syscall.Mprotect(m, syscall.PROT_READ)), "to rwx", no(syscall.Mprotect(m, all)))
	copy(m, gives(12345))
	sync1(at)
	say("again", code(at)(0, 0))
}
