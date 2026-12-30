// Command sound uses /dev/snd without the C library: what a program meets
// that does not wait in time, that polls, drains, pauses and closes. One
// line for each result; scripts/m14sound.py compares them with Linux 6.12.
package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	info, tstamp, refine, params = 0x81204101, 0x40044103, 0xc2604110, 0xc2604111
	hwFree, swParams, status     = 0x4112, 0xc0884113, 0x80984120
	delay, hwsync, syncPtr       = 0x80084121, 0x4122, 0xc0884123
	channelInfo                  = 0x80184132
	prepare, reset, start, drop  = 0x4140, 0x4141, 0x4142, 0x4143
	drain, pause, rewind         = 0x4144, 0x40044145, 0x40084146
	resume, xrun, forward        = 0x4147, 0x4148, 0x40084149
	writei, readi                = 0x40184150, 0x80184151

	period, buffer = 1024, 4096
)

var (
	le     = binary.LittleEndian
	states = []string{"open", "setup", "prepared", "running", "xrun", "draining", "paused", "suspended", "gone"}
)

func ioctl(fd int, cmd uint32, p unsafe.Pointer) error {
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), uintptr(cmd), uintptr(p)); e != 0 {
		return e
	}
	return nil
}

func word(e error) string {
	if e == nil {
		return "ok"
	}
	var n syscall.Errno
	if errors.As(e, &n) {
		return fmt.Sprintf("errno %d", int(n))
	}
	return e.Error()
}

type pcm struct {
	fd   int
	hw   [608]byte
	sync [136]byte
}

func open(name string, flags int) *pcm {
	fd, err := syscall.Open("/dev/snd/"+name, flags, 0)
	if err != nil {
		fmt.Println("open", name, word(err))
		return nil
	}
	return &pcm{fd: fd}
}

func (p *pcm) do(cmd uint32) error             { return ioctl(p.fd, cmd, nil) }
func (p *pcm) with(cmd uint32, b []byte) error { return ioctl(p.fd, cmd, unsafe.Pointer(&b[0])) }
func (p *pcm) set(par int, lo, hi uint32) {
	le.PutUint32(p.hw[260+(par-8)*12:], lo)
	le.PutUint32(p.hw[264+(par-8)*12:], hi)
}
func (p *pcm) get(par int) (uint32, uint32, uint32) {
	b := p.hw[260+(par-8)*12:]
	return le.Uint32(b), le.Uint32(b[4:]), le.Uint32(b[8:])
}

// any is the set of all configurations.
func (p *pcm) any() {
	p.hw = [608]byte{}
	for i := 0; i < 96; i++ {
		p.hw[4+i] = 0xff
	}
	for i := 8; i < 20; i++ {
		p.set(i, 0, ^uint32(0))
	}
	le.PutUint32(p.hw[512:], ^uint32(0))
}

func (p *pcm) mask(n int, bit uint32) {
	clear(p.hw[4+n*32 : 36+n*32])
	le.PutUint32(p.hw[4+n*32:], 1<<bit)
}

func (p *pcm) form() {
	p.any()
	p.mask(0, 3)
	p.mask(1, 2)
	p.set(10, 2, 2)
	p.set(11, 48000, 48000)
	p.set(13, period, period)
	p.set(17, buffer, buffer)
}

func (p *pcm) software(startAt, stopAt, availMin uint64) error {
	var b [136]byte
	le.PutUint32(b[4:], 1)
	le.PutUint64(b[16:], availMin)
	le.PutUint64(b[32:], startAt)
	le.PutUint64(b[40:], stopAt)
	le.PutUint32(b[72:], 2<<16|18)
	return p.with(swParams, b[:])
}

// ptr gives the state and the positions.
func (p *pcm) ptr() (state string, hw, appl uint64, err error) {
	p.sync = [136]byte{}
	le.PutUint32(p.sync[:], 1|2|4)
	err = p.with(syncPtr, p.sync[:])
	return states[le.Uint32(p.sync[8:])], le.Uint64(p.sync[16:]), le.Uint64(p.sync[72:]), err
}

func (p *pcm) state() string { s, _, _, _ := p.ptrNoSync(); return s }

func (p *pcm) ptrNoSync() (string, uint64, uint64, error) {
	p.sync = [136]byte{}
	le.PutUint32(p.sync[:], 2|4)
	err := p.with(syncPtr, p.sync[:])
	return states[le.Uint32(p.sync[8:])], le.Uint64(p.sync[16:]), le.Uint64(p.sync[72:]), err
}

func (p *pcm) xfer(cmd uint32, b []byte, frames int) (int64, error) {
	var x [24]byte
	if len(b) > 0 {
		*(*unsafe.Pointer)(unsafe.Pointer(&x[8])) = unsafe.Pointer(&b[0])
	}
	le.PutUint64(x[16:], uint64(frames))
	err := p.with(cmd, x[:])
	return int64(le.Uint64(x[:])), err
}

func (p *pcm) poll(events int16, ms int) (int16, error) {
	x := struct {
		fd      int32
		ev, rev int16
	}{int32(p.fd), events, 0}
	ts := syscall.NsecToTimespec(int64(ms) * 1e6)
	e := syscall.EINTR // (a signal of Go's runtime: with the time that is left)
	for e == syscall.EINTR {
		_, _, e = syscall.Syscall6(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(&x)), 1, uintptr(unsafe.Pointer(&ts)), 0, 0, 0)
	}
	if e != 0 {
		return 0, e
	}
	return x.rev, nil
}

func say(what string, v ...any) {
	fmt.Print("S ", what)
	for _, x := range v {
		if e, ok := x.(error); ok || x == nil {
			x = word(e)
		}
		fmt.Print(" ", x)
	}
	fmt.Println()
}

func near(v, want, by int64) string {
	if v >= want-by && v <= want+by {
		return "about right"
	}
	return fmt.Sprintf("WRONG: %d, not %d", v, want)
}

func main() {
	if len(os.Args) > 1 {
		capture()
		return
	}
	playback()
	control()
}

func playback() {
	play := open("pcmC0D0p", syscall.O_RDWR)
	if play == nil {
		os.Exit(1)
	}
	b := make([]byte, 4*buffer*2)
	// before anything is set
	for _, c := range []struct {
		n string
		v uint32
	}{{"hw_free", hwFree}, {"prepare", prepare}, {"start", start}, {"drop", drop}, {"drain", drain}, {"hwsync", hwsync}, {"reset", reset}, {"resume", resume}, {"xrun", xrun}} {
		say("open: "+c.n, play.do(c.v))
	}
	say("open: pause", ioctl(play.fd, pause, unsafe.Pointer(uintptr(1))))
	s, hw, appl, err := play.ptr()
	say("open: sync_ptr", s, hw, appl, err)
	_, err = play.xfer(writei, b, period)
	say("open: writei", err)
	_, err = syscall.Write(play.fd, b[:4096])
	say("open: write", err)
	var x [152]byte
	say("open: status", play.with(status, x[:]), states[le.Uint32(x[:])])
	say("open: delay", play.with(delay, x[:8]))
	say("open: software", play.software(1, buffer, period))
	say("open: a wrong ioctl", play.do(0x41ff))
	say("open: another kind", play.do(0x5401))
	_, err = syscall.Mmap(play.fd, 0, 4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	say("open: mmap", err)

	// parameters
	play.form()
	say("refine", play.with(refine, play.hw[:]))
	for i, n := range []string{"sample bits", "frame bits", "channels", "rate", "period time", "period size", "period bytes", "periods", "buffer time", "buffer size", "buffer bytes"} {
		lo, hi, fl := play.get(8 + i)
		say("refined "+n, lo, hi, fl)
	}
	play.form()
	play.mask(1, 20) // (IMA ADPCM or so)
	say("refine a form that it has not", play.with(refine, play.hw[:]))
	play.form()
	play.set(17, 5000, 5000) // not a multiple of the period
	say("refine 5000/1024", play.with(refine, play.hw[:]))
	play.form()
	say("params", play.with(params, play.hw[:]))
	say("state", play.state())
	say("start in setup", play.do(start))
	_, err = play.xfer(writei, b, period)
	say("writei in setup", err)
	say("params again", play.with(params, play.hw[:]))
	var ci [24]byte
	le.PutUint32(ci[:], 1)
	say("channel 1", play.with(channelInfo, ci[:]), le.Uint64(ci[8:]), le.Uint32(ci[16:]), le.Uint32(ci[20:]))
	le.PutUint32(ci[:], 2)
	say("channel 2", play.with(channelInfo, ci[:]))
	say("software: avail_min 0", play.software(1, buffer, 0))
	say("software", play.software(buffer, buffer, period))
	say("prepare", play.do(prepare), play.state())
	say("start without data", play.do(start))
	say("pause", ioctl(play.fd, pause, unsafe.Pointer(uintptr(1))))
	r, err := play.poll(4|1, 0)
	say("poll", r, err)

	// writing
	n, err := play.xfer(writei, b, period)
	say("writei", n, err, play.state())
	n, err = play.xfer(writei, nil, 10)
	say("writei from nowhere", n, err)
	k, err := syscall.Write(play.fd, b[:4*period+2])
	say("write half a frame", k, err)
	k, err = syscall.Write(play.fd, b[:4*period])
	say("write", k, err, play.state())
	k, err = syscall.Read(play.fd, b[:4])
	say("read", k, err)
	say("status", play.with(status, x[:]), states[le.Uint32(x[:])], le.Uint64(x[40:]), le.Uint64(x[48:]), le.Uint64(x[56:]), le.Uint64(x[64:]))
	var f [8]byte
	le.PutUint64(f[:], 100)
	say("rewind", play.with(rewind, f[:]), le.Uint64(f[:]))
	_, _, appl, _ = play.ptr()
	say("then", appl)
	le.PutUint64(f[:], 100)
	say("forward", play.with(forward, f[:]), le.Uint64(f[:]))
	n, err = play.xfer(writei, b, 2*period-10)
	say("writei until it starts", n, err, play.state())
	at := time.Now()
	r, err = play.poll(4, 1000)
	say("poll for a period", r, err, near(time.Since(at).Milliseconds(), 21, 25))
	say("prepare while it runs", play.do(prepare))
	say("params while it runs", play.with(params, play.hw[:]))
	say("hw_free while it runs", play.do(hwFree))
	say("pause", ioctl(play.fd, pause, unsafe.Pointer(uintptr(1))), play.state())
	_, h1, _, _ := play.ptr()
	time.Sleep(60 * time.Millisecond)
	_, h2, _, _ := play.ptr()
	say("while paused it moves", h2-h1)
	say("on", ioctl(play.fd, pause, unsafe.Pointer(uintptr(0))), play.state())
	time.Sleep(200 * time.Millisecond)
	s, _, _, err = play.ptr()
	say("nothing written for 200 ms", s, err)
	n, err = play.xfer(writei, b, period)
	say("writei then", n, err)
	r, err = play.poll(4, 0)
	say("poll then", r, err)
	say("delay then", play.with(delay, f[:]))
	say("start then", play.do(start))
	say("prepare then", play.do(prepare), play.state())

	// a second of silence, by waiting for room
	at = time.Now()
	total := int64(0)
	for total < 48000 {
		n, err = play.xfer(writei, b, buffer*2)
		if err != nil {
			break
		}
		total += n
	}
	say("writing 49152 frames", total, err, near(time.Since(at).Milliseconds(), (49152-4096)/48, 80))
	at = time.Now()
	say("drain", play.do(drain), play.state(), near(time.Since(at).Milliseconds(), 85, 60))
	say("drain again", play.do(drain), play.state())
	say("drop", play.do(drop), play.state())

	// short sounds: less than starts it
	play.do(prepare)
	play.xfer(writei, b, 100)
	say("100 frames", play.state())
	say("drain", play.do(drain), play.state())

	// without waiting
	syscall.SetNonblock(play.fd, true)
	play.do(prepare)
	n, err = play.xfer(writei, b, buffer*2)
	say("writei without waiting", n, err, play.state())
	n, err = play.xfer(writei, b, buffer)
	say("again: at most a few", n < 1000)
	say("drain without waiting", play.do(drain), play.state())
	say("hwsync, delay, write, start, pause while it drains", play.do(hwsync), play.with(delay, f[:]), play.do(start), ioctl(play.fd, pause, unsafe.Pointer(uintptr(1))))
	n, err = play.xfer(writei, b, period)
	say("writei while it drains", n, err)
	say("prepare, reset, drop while it drains", play.do(prepare), play.do(reset))
	r, err = play.poll(4, 1000)
	say("poll until drained", r, err, play.state())
	syscall.SetNonblock(play.fd, false)

	// it goes on without data
	say("software: never stops", play.software(1, 1<<62, period))
	play.do(prepare)
	play.xfer(writei, b, period)
	time.Sleep(300 * time.Millisecond)
	s, hw, appl, err = play.ptr()
	say("300 ms after 21 ms of sound", s, hw > appl, err)
	say("drop", play.do(drop), play.state())

	// through the buffer itself
	_, err = syscall.Mmap(play.fd, 0, 4*buffer, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	say("mmap with the wrong access", err)
	play.do(hwFree)
	play.form()
	play.mask(0, 0)
	say("params for mmap", play.with(params, play.hw[:]))
	mem, err := syscall.Mmap(play.fd, 0, 4*buffer, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	say("mmap", err)
	_, err = syscall.Mmap(play.fd, 0, 8*buffer, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	say("mmap of more", err)
	if mem != nil {
		say("hw_free while mapped", play.do(hwFree))
		play.form()
		play.mask(0, 0)
		say("params while mapped", play.with(params, play.hw[:]))
		play.software(1, buffer, period)
		play.do(prepare)
		play.sync = [136]byte{}
		le.PutUint64(play.sync[72:], period)
		le.PutUint64(play.sync[80:], period)
		say("sync_ptr with a new position", play.with(syncPtr, play.sync[:]), states[le.Uint32(play.sync[8:])], le.Uint64(play.sync[72:]))
		say("start", play.do(start), play.state())
		time.Sleep(100 * time.Millisecond)
		s, hw, appl, err = play.ptr()
		say("played", s, err, hw >= appl)
		play.do(drop)
		syscall.Munmap(mem)
	}
	say("hw_free", play.do(hwFree), play.state())

	syscall.Close(play.fd)
}

func capture() {
	b := make([]byte, 4*buffer*2)
	var n, total int64
	var r int16
	var err error
	var at time.Time
	rec := open("pcmC0D0c", syscall.O_RDONLY)
	if rec != nil {
		rec.form()
		say("capture: params", rec.with(params, rec.hw[:]))
		say("capture: software", rec.software(1, buffer, period))
		say("capture: prepare", rec.do(prepare), rec.state())
		n, err = rec.xfer(readi, nil, period)
		say("capture: to nowhere", n, err)
		say("capture: drop, prepare", rec.do(drop), rec.do(prepare), rec.state())
		at = time.Now()
		total = 0
		for total < 24000 {
			if n, err = rec.xfer(readi, b, period); err != nil {
				break
			}
			total += n
		}
		say("capture: half a second", total >= 24000, err, near(time.Since(at).Milliseconds(), 512, 80), rec.state())
		time.Sleep(200 * time.Millisecond)
		n, err = rec.xfer(readi, b, period)
		say("capture: too late", n, err, rec.state())
		say("capture: prepare, start", rec.do(prepare), rec.do(start), rec.state())
		r, err = rec.poll(1, 1000)
		say("capture: poll", r, err)
		say("capture: drain", rec.do(drain), rec.state())
		say("capture: hwsync, delay then", rec.do(hwsync), rec.with(delay, b[:8]))
		r, err = rec.poll(1, 100)
		say("capture: poll then", r, err)
		n, err = rec.xfer(readi, b, buffer)
		say("capture: the rest", n >= period, err, rec.state())
		say("capture: drop", rec.do(drop), rec.state())
		syscall.Close(rec.fd)
	}
}

func control() {
	fd, err := syscall.Open("/dev/snd/controlC0", syscall.O_RDWR|syscall.O_NONBLOCK, 0)
	say("control", err)
	b := make([]byte, 144)
	_, err = syscall.Read(fd, b)
	say("read without subscribing", err)
	one := uint32(1)
	say("subscribe", ioctl(fd, 0xc0045516, unsafe.Pointer(&one)))
	_, err = syscall.Read(fd, b)
	say("read", err)
	amixer := func(arg ...string) {
		out, err := exec.Command("amixer", append([]string{"-c0"}, arg...)...).Output()
		var l []string
		for _, s := range strings.Split(string(out), "\n") {
			if s = strings.TrimSpace(s); strings.HasPrefix(s, "Front") || strings.HasPrefix(s, "Simple") {
				l = append(l, strings.Join(strings.Fields(strings.Split(s, " [")[0]), " "))
			}
		}
		say("amixer "+strings.Join(arg, " "), err == nil, strings.Join(l, "; "))
	}
	amixer("sset", "Master", "30,40")
	n, err := syscall.Read(fd, b[:72])
	name, _, _ := bytes.Cut(b[24:68], []byte{0})
	say("event", n, err, le.Uint32(b), le.Uint32(b[4:]), string(name))
	amixer("sset", "Master", "74")
	amixer("sset", "Master", "50%")
	amixer("sset", "Master", "100%")
	amixer("sget", "Capture")
	wrong := make([]byte, 1224)
	le.PutUint32(wrong, 1)
	le.PutUint64(wrong[72:], 5000)
	say("a volume out of range", ioctl(fd, 0xc4c85513, unsafe.Pointer(&wrong[0])))
	le.PutUint32(wrong, 999)
	say("an element that is not there", ioctl(fd, 0xc4c85512, unsafe.Pointer(&wrong[0])))
}
