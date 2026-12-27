package shim

import "unsafe"

// Parked words: how a goroutine waits for an upcall or a device without its
// thread (and so without a P of the runtime, which a thread that blocks in a
// system call keeps for up to 20 ms: a timer that ends meanwhile may find no P
// to run on). Whoever waits parks its event word here; when the word moves,
// the shim makes an eventfd readable that the runtime's network poller
// watches (kernel/event). Shim lock.

const maxParked = 32

var (
	parkFD  = -1 // the eventfd
	nParked int
	parked  [maxParked]uintptr
)

//go:nosplit
func parkedAt(i int) *uintptr { return &parked[i&(maxParked-1)] }

// ParkOn names the eventfd that is written when a parked word moves.
func ParkOn(fd int) bool {
	d := apiLock()
	f := lookupFD(uint64(fd))
	ok := f != nil && f.kind == fdEventfd
	if ok {
		parkFD = fd
	}
	apiUnlock(d)
	return ok
}

// Park enters word unless it has moved on from seen. False: it has (or
// there is no eventfd or no room), nothing will be told.
func Park(word *uint32, seen uint32) bool {
	_ = *word // (mapped before the lock is taken)
	d := apiLock()
	ok := parkFD >= 0 && nParked < maxParked && *word == seen
	if ok {
		*parkedAt(nParked) = uintptr(unsafe.Pointer(word))
		nParked++
	}
	apiUnlock(d)
	return ok
}

// Unpark takes word out again (the wait ended otherwise).
func Unpark(word *uint32) {
	d := apiLock()
	unpark(uintptr(unsafe.Pointer(word)))
	apiUnlock(d)
}

//go:nosplit
func unpark(w uintptr) bool {
	for i := 0; i < nParked; i++ {
		if *parkedAt(i) == w {
			nParked--
			*parkedAt(i) = *parkedAt(nParked)
			return true
		}
	}
	return false
}

// wordMoved wakes who waits for the event word w, which was just changed.
//
//go:nosplit
func wordMoved(w uintptr) {
	for i := nextIn(tsFutex, 0); i >= 0; i = nextIn(tsFutex, i+1) {
		if t := th(i); t.futex == w {
			if w == uintptr(unsafe.Pointer(&upcallSeq)) {
				t.upAt = monoTicks() // dispatcher wake latency (switchTo)
			}
			setState(t, tsRunnable)
			t.deadline, t.futex = 0, 0
		}
	}
	if nParked != 0 && unpark(w) {
		if f := lookupFD(uint64(parkFD)); f != nil && f.kind == fdEventfd {
			evAt(f.obj).count++
			notifyFD(parkFD)
		}
	}
}
