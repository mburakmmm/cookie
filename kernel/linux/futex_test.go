package linux

import (
	"slices"
	"testing"
)

func futexTestQueue(k *Kernel, key futexKey, bits ...uint32) (ws []*futexWaiter) {
	for _, b := range bits {
		w := &futexWaiter{wake: make(chan struct{}), key: key, bitset: b, queued: true}
		ws = append(ws, w)
		k.futex[key] = append(k.futex[key], w)
	}
	return ws
}

func awake(ws []*futexWaiter) (out []int) {
	for i, w := range ws {
		select {
		case <-w.wake:
			out = append(out, i)
			if w.queued {
				panic("woken but queued")
			}
		default:
		}
	}
	return out
}

func TestFutexQueues(t *testing.T) {
	a, b := futexKey{mm: 1, addr: 4}, futexKey{mm: 1, addr: 8}
	k := &Kernel{futex: map[futexKey][]*futexWaiter{}}
	ws := futexTestQueue(k, a, 1, 2, 3, 4, futexMatchAny)
	if n := k.futexWakeKeyLocked(a, 2, 2); n != 2 || !slices.Equal(awake(ws), []int{1, 2}) {
		t.Fatalf("bitset wake: %d %v", n, awake(ws))
	}
	// One is woken, one moves, one stays; the moved one is found at b only.
	if n := k.futexRequeueLocked(a, b, 1, 1); n != 2 || !slices.Equal(awake(ws), []int{0, 1, 2}) {
		t.Fatalf("requeue: %d %v", n, awake(ws))
	}
	if len(k.futex[a]) != 1 || len(k.futex[b]) != 1 || ws[3].key != b {
		t.Fatalf("queues after requeue: %v", k.futex)
	}
	if n := k.futexWakeKeyLocked(b, 9, futexMatchAny); n != 1 || !slices.Equal(awake(ws), []int{0, 1, 2, 3}) {
		t.Fatalf("wake of the moved one: %d %v", n, awake(ws))
	}
	k.futexRemoveLocked(ws[4])
	if len(k.futex) != 0 {
		t.Fatalf("queues left: %v", k.futex)
	}
	// A moved waiter that times out leaves the queue it was moved to.
	ws = futexTestQueue(k, a, 1, 1)
	k.futexRequeueLocked(a, b, 0, 1)
	k.futexRemoveLocked(ws[0])
	if len(k.futex[b]) != 0 || len(k.futex[a]) != 1 {
		t.Fatalf("removal after a move: %v", k.futex)
	}
	if n := k.futexRequeueLocked(a, a, 0, 5); n != 1 || len(k.futex[a]) != 1 {
		t.Fatalf("requeue onto itself: %d", n)
	}
	// Setting the clock wakes a realtime waiter without taking it off.
	ws[1].realtime = true
	k.futexClockSetLocked()
	k.futexClockSetLocked()
	if !ws[1].queued || !ws[1].clockSet {
		t.Fatal("clock set")
	}
	if n := k.futexWakeKeyLocked(a, 0, futexMatchAny); n != 1 || ws[1].queued {
		t.Fatal("wake after a clock change")
	}
}
