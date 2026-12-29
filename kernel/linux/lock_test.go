package linux

import "testing"

// Range bookkeeping of POSIX locks: splitting, merging, conflicts.
func TestRangeLocks(t *testing.T) {
	var l fileLocks
	a, b := new(fdTable), new(fdTable)
	l.set(a, rangeLock{owner: a, write: true, start: 0, end: 99}, false)
	l.set(a, rangeLock{owner: a, write: false, start: 50, end: 149}, false)
	l.set(a, rangeLock{owner: a, start: 20, end: 29}, true)
	want := map[[2]int64]bool{{0, 19}: true, {30, 49}: true, {50, 149}: false}
	if len(l.ranges) != len(want) {
		t.Fatalf("ranges %+v", l.ranges)
	}
	for _, r := range l.ranges {
		if w, ok := want[[2]int64{r.start, r.end}]; !ok || w != r.write {
			t.Fatalf("unexpected %+v in %+v", r, l.ranges)
		}
	}
	if c := l.conflict(rangeLock{owner: b, write: true, start: 25, end: 25}); c != nil {
		t.Fatalf("unlocked hole conflicts: %+v", c)
	}
	if c := l.conflict(rangeLock{owner: b, write: false, start: 60, end: 60}); c != nil {
		t.Fatal("two readers conflict")
	}
	if c := l.conflict(rangeLock{owner: b, write: true, start: 60, end: 60}); c == nil || c.start != 50 {
		t.Fatalf("writer vs reader: %+v", c)
	}
	if c := l.conflict(rangeLock{owner: a, write: true, start: 0, end: offMax}); c != nil {
		t.Fatal("an owner conflicts with itself")
	}
	// adjacent same-type locks merge
	l.set(b, rangeLock{owner: b, write: true, start: 200, end: 209}, false)
	l.set(b, rangeLock{owner: b, write: true, start: 210, end: offMax}, false)
	n := 0
	for _, r := range l.ranges {
		if r.owner == b {
			n++
			if r.start != 200 || r.end != offMax {
				t.Fatalf("merge: %+v", r)
			}
		}
	}
	if n != 1 {
		t.Fatalf("merge left %d locks", n)
	}
}

// setfsuid: returns the old id; unprivileged callers may only pick among
// their own ids; the fs id follows the effective id on setresuid.
func TestSetfs(t *testing.T) {
	k, c := &Kernel{}, &Thread{p: &Process{}, cred: Cred{UID: 1000, EUID: 1000, SUID: 1000, FSUID: 1000}}
	if old := k.setfs(c, 0, false); old != 1000 || c.cred.FSUID != 1000 {
		t.Fatalf("unprivileged setfsuid(0): old=%d fsuid=%d", old, c.cred.FSUID)
	}
	r := &Thread{p: &Process{}}
	if old := k.setfs(r, 1000, false); old != 0 || r.cred.FSUID != 1000 {
		t.Fatalf("root setfsuid(1000): old=%d fsuid=%d", old, r.cred.FSUID)
	}
	if permitted(r.cred, &inode{mode: sIFREG | 0600, uid: 0}, mayRead, false) {
		t.Fatal("fsuid 1000 reads a root 0600 file")
	}
	if k.setres(r, noChange, 0, noChange, false); r.cred.FSUID != 0 {
		t.Fatal("setresuid did not reset the fs id")
	}
	if old := k.setfs(r, noChange, false); old != 0 {
		t.Fatalf("query: %d", old)
	}
}
