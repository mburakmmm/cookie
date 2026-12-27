package shim

import (
	"unsafe"
)

// ---------------------------------------------------------------------------
// Runtime-domain file descriptor table. Objects: the PL011 console (fds 0-2
// at boot), eventfd and epoll — exactly what the observed Go runtime contract
// needs (stdio + netpoll). There is no VFS in the runtime domain.
// ---------------------------------------------------------------------------

const (
	maxFD = 64

	fdNone    = 0
	fdConsole = 1
	fdEpoll   = 2
	fdEventfd = 3

	oRDWR     = 2
	oNONBLOCK = 0x800
	oCLOEXEC  = 0x80000
	fdCloexec = 1

	epollIn      = 0x001
	epollOut     = 0x004
	epollErr     = 0x008
	epollHup     = 0x010
	epollRdnorm  = 0x040
	epollWrnorm  = 0x100
	epollRdhup   = 0x2000
	epollExcl    = 1 << 28
	epollWakeup  = 1 << 29
	epollOneshot = 1 << 30
	epollET      = 1 << 31
	epollValid   = 0x3ff | epollRdhup | epollExcl | epollWakeup | epollOneshot | epollET

	maxEventfd   = 16
	maxEpoll     = 8
	maxEpollItem = 32

	tsEventfdRead = 6
	tsEpollWait   = 7
)

type fdEntry struct {
	kind    uint32
	cloexec uint32
	flags   uint64 // O_* status flags
	obj     int
}

type eventfdObj struct {
	used  bool
	sem   bool
	count uint64
}

type epItem struct {
	fd      int32
	events  uint32
	data    uint64
	pending bool // edge not yet reported (EPOLLET) / re-armed
}

type epollObj struct {
	used  bool
	n     int
	items [maxEpollItem]epItem
}

var (
	fds      [maxFD]fdEntry
	eventfds [maxEventfd]eventfdObj
	epolls   [maxEpoll]epollObj
	bytesOut uint64
)

//go:nosplit
func fdAt(fd int) *fdEntry { return &fds[fd&(maxFD-1)] }

//go:nosplit
func evAt(i int) *eventfdObj { return &eventfds[i&(maxEventfd-1)] }

//go:nosplit
func epAt(i int) *epollObj { return &epolls[i&(maxEpoll-1)] }

//go:nosplit
func (e *epollObj) item(i int) *epItem { return &e.items[i&(maxEpollItem-1)] }

//go:nosplit
func initFDs() {
	for i := 0; i < 3; i++ {
		f := fdAt(i)
		f.kind, f.flags, f.cloexec = fdConsole, oRDWR, 0
	}
}

// lookupFD returns the entry for an open fd or nil.
//
//go:nosplit
func lookupFD(fd uint64) *fdEntry {
	if fd >= maxFD {
		return nil
	}
	f := fdAt(int(fd))
	if f.kind == fdNone {
		return nil
	}
	return f
}

//go:nosplit
func fdValid(fd uint64) bool { return lookupFD(fd) != nil }

// allocFD returns the lowest free descriptor (POSIX rule) or -1.
//
//go:nosplit
func allocFD(kind uint32, obj int, cloexec bool, flags uint64) int {
	for i := 0; i < maxFD; i++ {
		f := fdAt(i)
		if f.kind == fdNone {
			f.kind, f.obj, f.flags = kind, obj, flags
			f.cloexec = 0
			if cloexec {
				f.cloexec = fdCloexec
			}
			return i
		}
	}
	return -1
}

// readiness of an fd for epoll.
//
//go:nosplit
func readiness(fd int) uint32 {
	f := fdAt(fd)
	switch f.kind {
	case fdConsole:
		r := uint32(epollOut | epollWrnorm)
		if consoleRxReady() {
			r |= epollIn | epollRdnorm
		}
		return r
	case fdEventfd:
		e := evAt(f.obj)
		var r uint32
		if e.count > 0 {
			r |= epollIn | epollRdnorm
		}
		if e.count < 0xfffffffffffffffe {
			r |= epollOut | epollWrnorm
		}
		return r
	}
	return 0
}

// Console RX: one byte of lookahead so readiness can be probed without loss.
var (
	rxHave bool
	rxByte byte
	// rxAsk: the UART may hold a byte: its interrupt came, or a system call
	// wants to know. Otherwise it is not asked: a waiter has its interrupt on,
	// and under a hypervisor each look at a port leaves the guest (M13).
	rxAsk bool
)

//go:nosplit
func consoleRxReady() bool {
	if !rxHave && (rxAsk || !uartHasIRQ()) {
		c, ok := uartGetc()
		if ok {
			rxHave, rxByte = true, c
		} else {
			rxAsk = false
		}
	}
	return rxHave
}

//go:nosplit
func consoleGetc() (byte, bool) {
	if consoleRxReady() {
		rxHave = false
		return rxByte, true
	}
	return 0, false
}

// notifyFD marks fd's epoll items as having a new edge and completes any
// waiters (eventfd readers, epoll_pwait callers) that can now make progress.
//
//go:nosplit
func notifyFD(fd int) {
	for i := 0; i < maxEpoll; i++ {
		ep := epAt(i)
		if !ep.used {
			continue
		}
		for k := 0; k < ep.n; k++ {
			if it := ep.item(k); int(it.fd) == fd {
				it.pending = true
			}
		}
	}
	wakePending = true // completed by trapDispatch at top level
}

var wakePending bool

// wakeWaiters retries every blocked eventfd read / epoll wait.
//
//go:nosplit
func wakeWaiters() bool {
	woke := false
	for i := nextIn(tsEventfdRead, 0); i >= 0; i = nextIn(tsEventfdRead, i+1) {
		if t := th(i); eventfdTryRead(uintptr(unsafe.Pointer(t)), t.waitFD, t.readBuf) {
			setState(t, tsRunnable)
			t.deadline = 0
			woke = true
		}
	}
	for i := nextIn(tsEpollWait, 0); i >= 0; i = nextIn(tsEpollWait, i+1) {
		t := th(i)
		if n := epollCollect(t.waitFD, t.readBuf, int(t.readLen)); n > 0 {
			setRet(uintptr(unsafe.Pointer(t)), uint64(n))
			setState(t, tsRunnable)
			t.deadline = 0
			woke = true
		}
	}
	for i := nextIn(tsRead, 0); i >= 0 && consoleRxReady(); i = nextIn(tsRead, i+1) {
		completeConsoleRead(th(i))
		woke = true
	}
	return woke
}

// anyConsoleWaiter reports whether a blocked thread depends on console input.
//
//go:nosplit
func anyConsoleWaiter() bool {
	if anyState(tsRead) {
		return true
	}
	for i := nextIn(tsEpollWait, 0); i >= 0; i = nextIn(tsEpollWait, i+1) {
		ep := epAt(fdAt(th(i).waitFD).obj)
		for k := 0; k < ep.n; k++ {
			if fdAt(int(ep.item(k).fd)).kind == fdConsole {
				return true
			}
		}
	}
	return false
}

//go:nosplit
func completeConsoleRead(t *thread) {
	var n uintptr
	for n < t.readLen {
		c, ok := consoleGetc()
		if !ok {
			break
		}
		*(*byte)(unsafe.Pointer(t.readBuf + n)) = c
		n++
	}
	setRet(uintptr(unsafe.Pointer(t)), uint64(n))
	setState(t, tsRunnable)
}

// ---------------------------------------------------------------------------
// read / write / close / fcntl
// ---------------------------------------------------------------------------

//go:nosplit
func sysWriteImpl(ctx uintptr) {
	fd, buf, n := arg(ctx, 0), uintptr(arg(ctx, 1)), uintptr(arg(ctx, 2))
	f := lookupFD(fd)
	if f == nil {
		setRet(ctx, negErrno(EBADF))
		return
	}
	if n > 0x7ffff000 {
		n = 0x7ffff000 // MAX_RW_COUNT
	}
	if !accessOK(buf, n, false) {
		setRet(ctx, negErrno(EFAULT))
		return
	}
	switch f.kind {
	case fdConsole:
		for i := uintptr(0); i < n; i++ {
			putc(*(*byte)(unsafe.Pointer(buf + i)))
		}
		bytesOut += uint64(n)
		setRet(ctx, uint64(n))
	case fdEventfd:
		if n < 8 {
			setRet(ctx, negErrno(EINVAL))
			return
		}
		v := *(*uint64)(unsafe.Pointer(buf))
		if v == 0xffffffffffffffff {
			setRet(ctx, negErrno(EINVAL))
			return
		}
		e := evAt(f.obj)
		if e.count+v < e.count || e.count+v > 0xfffffffffffffffe {
			// A blocking writer would have to sleep until a read; the
			// runtime only uses nonblocking eventfds, so blocking-overflow
			// writes are reported rather than emulated.
			setRet(ctx, negErrno(EAGAIN))
			if f.flags&oNONBLOCK == 0 {
				noteUnsupported(sysWrite, v)
			}
			return
		}
		e.count += v
		setRet(ctx, 8)
		notifyFD(int(fd))
	default:
		setRet(ctx, negErrno(EINVAL)) // epoll fds are not writable
	}
}

//go:nosplit
func sysReadImpl(ctx uintptr) {
	fd, buf, n := arg(ctx, 0), uintptr(arg(ctx, 1)), uintptr(arg(ctx, 2))
	f := lookupFD(fd)
	if f == nil {
		setRet(ctx, negErrno(EBADF))
		return
	}
	switch f.kind {
	case fdConsole:
		if n == 0 {
			setRet(ctx, 0)
			return
		}
		if !accessOK(buf, n, true) {
			setRet(ctx, negErrno(EFAULT))
			return
		}
		t := th(cur)
		t.readBuf, t.readLen = buf, n
		rxAsk = true
		if consoleRxReady() {
			completeConsoleRead(t)
			setState(t, tsRunning)
			return
		}
		if f.flags&oNONBLOCK != 0 {
			setRet(ctx, negErrno(EAGAIN))
			return
		}
		block(tsRead)
	case fdEventfd:
		if n < 8 {
			setRet(ctx, negErrno(EINVAL))
			return
		}
		if !accessOK(buf, 8, true) {
			setRet(ctx, negErrno(EFAULT))
			return
		}
		if eventfdTryRead(ctx, int(fd), buf) {
			return
		}
		if f.flags&oNONBLOCK != 0 {
			setRet(ctx, negErrno(EAGAIN))
			return
		}
		t := th(cur)
		t.waitFD, t.readBuf = int(fd), buf
		block(tsEventfdRead)
	default:
		setRet(ctx, negErrno(EINVAL))
	}
}

// eventfdTryRead consumes the counter (or 1 in semaphore mode) into buf and
// sets the result in ctx. Returns false if the counter is zero.
//
//go:nosplit
func eventfdTryRead(ctx uintptr, fd int, buf uintptr) bool {
	f := fdAt(fd)
	if f.kind != fdEventfd {
		setRet(ctx, negErrno(EBADF))
		return true
	}
	e := evAt(f.obj)
	if e.count == 0 {
		return false
	}
	v := e.count
	if e.sem {
		v = 1
	}
	e.count -= v
	*(*uint64)(unsafe.Pointer(buf)) = v
	setRet(ctx, 8)
	return true
}

//go:nosplit
func sysCloseImpl(ctx uintptr) {
	fd := arg(ctx, 0)
	f := lookupFD(fd)
	if f == nil {
		setRet(ctx, negErrno(EBADF))
		return
	}
	switch f.kind {
	case fdEventfd:
		evAt(f.obj).used = false
	case fdEpoll:
		epAt(f.obj).used = false
	}
	// Closing the last reference removes the fd from every epoll set.
	for i := 0; i < maxEpoll; i++ {
		ep := epAt(i)
		if ep.used {
			epollRemove(ep, int32(fd))
		}
	}
	f.kind, f.obj, f.flags, f.cloexec = fdNone, 0, 0, 0
	setRet(ctx, 0)
}

//go:nosplit
func sysFcntlImpl(ctx uintptr) {
	fd, cmd, arg := arg(ctx, 0), arg(ctx, 1), arg(ctx, 2)
	f := lookupFD(fd)
	if f == nil {
		setRet(ctx, negErrno(EBADF))
		return
	}
	switch cmd {
	case 1: // F_GETFD
		setRet(ctx, uint64(f.cloexec))
	case 2: // F_SETFD
		f.cloexec = uint32(arg & fdCloexec)
		setRet(ctx, 0)
	case 3: // F_GETFL
		setRet(ctx, f.flags)
	case 4: // F_SETFL: O_NONBLOCK is the only settable status flag here
		f.flags = (f.flags &^ oNONBLOCK) | (arg & oNONBLOCK)
		setRet(ctx, 0)
	default:
		setRet(ctx, negErrno(EINVAL))
		noteUnsupported(sysFcntl, cmd)
	}
}

// ---------------------------------------------------------------------------
// eventfd2 / epoll
// ---------------------------------------------------------------------------

//go:nosplit
func sysEventfd2Impl(ctx uintptr) {
	initval := uint32(arg(ctx, 0))
	flags := arg(ctx, 1)
	const efdSemaphore = 1
	if flags&^(oCLOEXEC|oNONBLOCK|efdSemaphore) != 0 {
		setRet(ctx, negErrno(EINVAL))
		return
	}
	slot := -1
	for i := 0; i < maxEventfd; i++ {
		if !evAt(i).used {
			slot = i
			break
		}
	}
	if slot < 0 {
		setRet(ctx, negErrno(ENOMEM))
		return
	}
	fd := allocFD(fdEventfd, slot, flags&oCLOEXEC != 0, oRDWR|flags&oNONBLOCK)
	if fd < 0 {
		setRet(ctx, negErrno(24)) // EMFILE
		return
	}
	e := evAt(slot)
	e.used, e.sem, e.count = true, flags&efdSemaphore != 0, uint64(initval)
	setRet(ctx, uint64(fd))
}

//go:nosplit
func sysEpollCreate1Impl(ctx uintptr) {
	flags := arg(ctx, 0)
	if flags&^oCLOEXEC != 0 {
		setRet(ctx, negErrno(EINVAL))
		return
	}
	slot := -1
	for i := 0; i < maxEpoll; i++ {
		if !epAt(i).used {
			slot = i
			break
		}
	}
	if slot < 0 {
		setRet(ctx, negErrno(ENOMEM))
		return
	}
	fd := allocFD(fdEpoll, slot, flags&oCLOEXEC != 0, oRDWR)
	if fd < 0 {
		setRet(ctx, negErrno(24))
		return
	}
	ep := epAt(slot)
	ep.used, ep.n = true, 0
	setRet(ctx, uint64(fd))
}

//go:nosplit
func epollFind(ep *epollObj, fd int32) int {
	for k := 0; k < ep.n; k++ {
		if ep.item(k).fd == fd {
			return k
		}
	}
	return -1
}

//go:nosplit
func epollRemove(ep *epollObj, fd int32) bool {
	k := epollFind(ep, fd)
	if k < 0 {
		return false
	}
	for j := k; j < ep.n-1; j++ {
		*ep.item(j) = *ep.item(j + 1)
	}
	ep.n--
	return true
}

//go:nosplit
func sysEpollCtlImpl(ctx uintptr) {
	epfd, op, fd := arg(ctx, 0), arg(ctx, 1), arg(ctx, 2)
	evp := uintptr(arg(ctx, 3))
	ef, tf := lookupFD(epfd), lookupFD(fd)
	if ef == nil || tf == nil {
		setRet(ctx, negErrno(EBADF))
		return
	}
	if ef.kind != fdEpoll || epfd == fd {
		setRet(ctx, negErrno(EINVAL))
		return
	}
	if tf.kind == fdEpoll {
		setRet(ctx, negErrno(EINVAL)) // nested epoll not implemented
		noteUnsupported(sysEpollCtl, fd)
		return
	}
	ep := epAt(ef.obj)
	var events uint32
	var data uint64
	if op == 1 || op == 3 {
		if !accessOK(evp, epollEventSize, false) {
			setRet(ctx, negErrno(EFAULT))
			return
		}
		events = *(*uint32)(unsafe.Pointer(evp))
		data = *(*uint64)(unsafe.Pointer(evp + epollEventData))
		if events&^epollValid != 0 {
			setRet(ctx, negErrno(EINVAL))
			return
		}
	}
	k := epollFind(ep, int32(fd))
	switch op {
	case 1: // EPOLL_CTL_ADD
		if k >= 0 {
			setRet(ctx, negErrno(17)) // EEXIST
			return
		}
		if ep.n >= maxEpollItem {
			setRet(ctx, negErrno(28)) // ENOSPC (max_user_watches)
			return
		}
		it := ep.item(ep.n)
		ep.n++
		it.fd, it.events, it.data, it.pending = int32(fd), events, data, true
	case 3: // EPOLL_CTL_MOD
		if k < 0 {
			setRet(ctx, negErrno(ENOENT))
			return
		}
		if events&epollExcl != 0 {
			setRet(ctx, negErrno(EINVAL))
			return
		}
		it := ep.item(k)
		it.events, it.data, it.pending = events, data, true
	case 2: // EPOLL_CTL_DEL
		if k < 0 {
			setRet(ctx, negErrno(ENOENT))
			return
		}
		epollRemove(ep, int32(fd))
	default:
		setRet(ctx, negErrno(EINVAL))
		return
	}
	setRet(ctx, 0)
	if op != 2 {
		wakePending = true
	}
}

// epollCollect fills up to max events for epoll fd epfd into out.
//
//go:nosplit
func epollCollect(epfd int, out uintptr, max int) int {
	f := fdAt(epfd)
	if f.kind != fdEpoll {
		return 0
	}
	ep := epAt(f.obj)
	n := 0
	for k := 0; k < ep.n && n < max; k++ {
		it := ep.item(k)
		mask := it.events & 0x3ff
		if mask == 0 && it.events&(epollRdhup) == 0 {
			continue // disabled (EPOLLONESHOT fired) or nothing requested
		}
		ready := readiness(int(it.fd)) & (it.events | epollErr | epollHup)
		if ready == 0 {
			continue
		}
		if it.events&epollET != 0 {
			if !it.pending {
				continue
			}
			it.pending = false
		}
		ev := out + uintptr(n)*epollEventSize
		if !accessOK(ev, epollEventSize, true) {
			return n
		}
		if epollEventData == 8 {
			*(*uint32)(unsafe.Pointer(ev + 4)) = 0 // padding
		}
		*(*uint32)(unsafe.Pointer(ev)) = ready
		*(*uint64)(unsafe.Pointer(ev + epollEventData)) = it.data
		if it.events&epollOneshot != 0 {
			it.events &= epollET | epollOneshot // disarm until EPOLL_CTL_MOD
		}
		n++
	}
	return n
}

var epollWaits uint64

//go:nosplit
func sysEpollPwaitImpl(ctx uintptr) {
	epfd := arg(ctx, 0)
	out := uintptr(arg(ctx, 1))
	maxev := int64(int32(arg(ctx, 2)))
	timeout := int64(int32(arg(ctx, 3)))
	sigmask := uintptr(arg(ctx, 4))
	f := lookupFD(epfd)
	if f == nil {
		setRet(ctx, negErrno(EBADF))
		return
	}
	if f.kind != fdEpoll || maxev <= 0 || maxev > 0x7fffffff/epollEventSize {
		setRet(ctx, negErrno(EINVAL))
		return
	}
	if sigmask != 0 && arg(ctx, 5) != 8 {
		setRet(ctx, negErrno(EINVAL))
		return
	}
	if !accessOK(out, uintptr(maxev)*epollEventSize, true) || sigmask != 0 && !accessOK(sigmask, 8, false) {
		setRet(ctx, negErrno(EFAULT))
		return
	}
	if sigmask != 0 {
		// The temporary mask holds for the wait; the original one is
		// restored on return, or after the handler of a signal it let
		// through (uc_sigmask carries it; signal.go).
		t := th(cur)
		if !t.hasSavedMask {
			t.savedMask, t.hasSavedMask = t.sigmask, true
		}
		t.sigmask = *(*uint64)(unsafe.Pointer(sigmask)) &^ unblockable
	}
	epollWaits++
	rxAsk = true
	if n := epollCollect(int(epfd), out, int(maxev)); n > 0 || timeout == 0 {
		setRet(ctx, uint64(n))
		return
	}
	t := th(cur)
	t.waitFD, t.readBuf, t.readLen = int(epfd), out, uintptr(maxev)
	t.deadline = 0
	if timeout > 0 {
		t.deadline = monoTicks() + nsToTicks(uint64(timeout)*1000000)
		if t.deadline == 0 {
			t.deadline = 1
		}
	}
	setRet(ctx, 0) // result on timeout
	block(tsEpollWait)
}
