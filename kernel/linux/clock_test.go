package linux

import (
	"testing"
	"time"
)

func resetWall() {
	wall.off, wall.last, wall.freq, wall.slew, wall.pll = 0, time.Time{}, 0, 0, false
	wall.status, wall.maxerror, wall.esterror = staUnsync, ntpPhaseLim, ntpPhaseLim
}

// The slew moves the clock by at most 500 us per second and stops at the
// requested offset; a frequency correction scales elapsed time.
func TestWallSlewAndFrequency(t *testing.T) {
	resetWall()
	t0 := time.Now()
	advanceLocked(t0)
	wall.slew = 3 * time.Millisecond
	advanceLocked(t0.Add(2 * time.Second))
	if wall.off != time.Millisecond || wall.slew != 2*time.Millisecond {
		t.Fatalf("after 2 s: off %v, left %v (want 1ms, 2ms)", wall.off, wall.slew)
	}
	advanceLocked(t0.Add(100 * time.Second))
	if wall.off != 3*time.Millisecond || wall.slew != 0 {
		t.Fatalf("slew overshoots: off %v, left %v", wall.off, wall.slew)
	}
	wall.slew = -time.Millisecond
	advanceLocked(t0.Add(110 * time.Second))
	if wall.off != 2*time.Millisecond {
		t.Fatalf("negative slew: off %v", wall.off)
	}
	resetWall()
	advanceLocked(t0)
	wall.freq = 100 << 16 // +100 ppm
	advanceLocked(t0.Add(10 * time.Second))
	if wall.off != time.Millisecond {
		t.Fatalf("100 ppm over 10 s: %v (want 1ms)", wall.off)
	}
	// maxerror grows 500 us/s and marks the clock unsynchronised at the limit.
	resetWall()
	wall.status, wall.maxerror = 0, 0
	advanceLocked(t0)
	wall.maxerrAt = t0
	advanceLocked(t0.Add(4 * time.Second))
	if wall.maxerror != 2000 || wall.status&staUnsync != 0 {
		t.Fatalf("maxerror %d status %#x", wall.maxerror, wall.status)
	}
	advanceLocked(t0.Add(33000 * time.Second)) // 16 s of maxerror at 500 us/s
	if wall.maxerror != ntpPhaseLim || wall.status&staUnsync == 0 {
		t.Fatalf("not unsynchronised: maxerror %d status %#x", wall.maxerror, wall.status)
	}
	resetWall()
}

func TestWallStep(t *testing.T) {
	resetWall()
	k := &Kernel{fdChange: make(chan struct{}), realtimeSet: make(chan struct{})}
	set := k.realtimeSet
	target := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	wall.status, wall.slew = 0, time.Second
	k.setWallLocked(target)
	if d := wallNow().Sub(target); d < 0 || d > time.Second {
		t.Fatalf("stepped clock reads %v from the target", d)
	}
	if wall.slew != 0 || wall.status&staUnsync == 0 {
		t.Fatal("a step must clear the NTP state")
	}
	select {
	case <-set:
	default:
		t.Fatal("absolute realtime waits not woken")
	}
	if validSettod(0, 0) || validSettod(1, 1_000_000_000) || validSettod(-1, 0) || !validSettod(target.Unix(), 0) {
		t.Fatal("validSettod")
	}
	resetWall()
}
