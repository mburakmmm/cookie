//go:build !hosttest

package event

import (
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"cookie/shim"
)

// short is how long a wait keeps its P: longer than the pauses of a busy
// system, shorter than what a late timer matters.
const short = 200 * time.Microsecond

// Waiter waits for one word; it belongs to one goroutine.
type Waiter struct {
	word *uint32
	seen uint32
	ch   chan struct{}
	tm   *time.Timer
}

var (
	once  sync.Once
	ready bool // parking works
	mu    sync.Mutex
	queue []*Waiter // parked
)

func New(word *uint32) *Waiter {
	once.Do(start)
	return &Waiter{word: word, ch: make(chan struct{}, 1)}
}

func start() {
	fd, _, e := syscall.Syscall(syscall.SYS_EVENTFD2, 0, syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if e != 0 || !shim.ParkOn(int(fd)) {
		fmt.Println("[event] no eventfd: waits keep their P")
		return
	}
	ready = true
	go listen(os.NewFile(fd, "events"))
}

// listen wakes the waiters whose word has moved.
func listen(f *os.File) {
	var b [8]byte
	for {
		if _, err := f.Read(b[:]); err != nil {
			panic(fmt.Sprintf("event: %v", err)) // the kernel would wait forever
		}
		mu.Lock()
		for i := 0; i < len(queue); {
			w := queue[i]
			if atomic.LoadUint32(w.word) == w.seen {
				i++
				continue
			}
			queue[i] = queue[len(queue)-1]
			queue = queue[:len(queue)-1]
			w.ch <- struct{}{} // (room for one, and one per entry in queue)
		}
		mu.Unlock()
	}
}

// Wait returns once the word is not seen any more, or after timeout (0:
// never). It may return Woken early.
func (w *Waiter) Wait(seen uint32, timeout time.Duration) Result {
	d := short
	if !ready {
		d = timeout
	}
	var ts *syscall.Timespec
	if d > 0 {
		t := syscall.NsecToTimespec(int64(d))
		ts = &t
	}
	_, _, e := syscall.Syscall6(syscall.SYS_FUTEX, uintptr(unsafe.Pointer(w.word)), 0|128, uintptr(seen), uintptr(unsafe.Pointer(ts)), 0, 0) // FUTEX_WAIT_PRIVATE
	if e == syscall.EAGAIN {
		return Moved
	}
	if e != syscall.ETIMEDOUT {
		return Woken
	}
	if !ready {
		return TimedOut
	}
	w.seen = seen
	mu.Lock()
	queue = append(queue, w)
	mu.Unlock()
	if !shim.Park(w.word, seen) {
		w.leave()
		return Moved
	}
	var late <-chan time.Time
	if timeout > 0 {
		if w.tm == nil {
			w.tm = time.NewTimer(timeout)
		} else {
			w.tm.Reset(timeout)
		}
		defer w.tm.Stop()
		late = w.tm.C
	}
	select {
	case <-w.ch:
		return Woken
	case <-late:
		shim.Unpark(w.word)
		w.leave()
		return TimedOut
	}
}

// leave takes w out of the queue, or takes the wake-up that came meanwhile.
func (w *Waiter) leave() {
	mu.Lock()
	defer mu.Unlock()
	for i := range queue {
		if queue[i] == w {
			queue[i] = queue[len(queue)-1]
			queue = queue[:len(queue)-1]
			return
		}
	}
	<-w.ch
}
