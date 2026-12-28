package wlan

import "time"

// A network sends its data in bundles, and says parts that were not heard
// again: so they come out of order. order brings them back into it.
type order struct {
	size  uint16 // so many may be on their way, up to window; 0: no bundles
	head  uint16 // the number of the next one
	kept  int
	slots [window]Heard
	since time.Time // nothing has moved since
}

const (
	numbers  = 1 << 12
	patience = 100 * time.Millisecond // for one that is missing
)

// before says whether message a was sent before b.
func before(a, b uint16) bool { return (a-b)&(numbers-1) >= numbers/2 }

// put takes a message; next is the first that may still come, as far as the
// card knows.
func (o *order) put(h Heard, sn, next uint16, pass func(Heard)) {
	if before(sn, o.head) { // heard before, or given up
		return
	}
	if first := (sn - o.size + 1) & (numbers - 1); before(o.head, first) {
		o.release(first, pass)
	}
	if o.kept == 0 {
		o.since = time.Now()
	}
	if at := &o.slots[sn%window]; sn == o.head {
		pass(h)
		o.head = (sn + 1) & (numbers - 1)
		o.since = time.Now()
	} else if at.Frame == nil {
		h.Frame = append([]byte{}, h.Frame...)
		*at = h
		o.kept++
	}
	if before(o.head, next) {
		o.release(next, pass)
	}
	o.follow(pass)
}

// release passes on all before next, whether some are missing or not.
func (o *order) release(next uint16, pass func(Heard)) {
	for ; o.kept > 0 && before(o.head, next); o.head = (o.head + 1) & (numbers - 1) {
		o.pop(pass)
	}
	if before(o.head, next) {
		o.head = next
	}
	o.since = time.Now()
}

func (o *order) pop(pass func(Heard)) bool {
	at := &o.slots[o.head%window]
	if at.Frame == nil {
		return false
	}
	h := *at
	*at = Heard{}
	o.kept--
	pass(h)
	return true
}

// follow passes on what is in order now.
func (o *order) follow(pass func(Heard)) {
	for o.kept > 0 && o.pop(pass) {
		o.head = (o.head + 1) & (numbers - 1)
		o.since = time.Now()
	}
}

// giveUp stops waiting for those that are missing, if that takes too long.
func (o *order) giveUp(now time.Time, pass func(Heard)) {
	if o.kept == 0 || now.Sub(o.since) < patience {
		return
	}
	for o.slots[o.head%window].Frame == nil {
		o.head = (o.head + 1) & (numbers - 1)
	}
	o.follow(pass)
}
