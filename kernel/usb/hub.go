package usb

import (
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"time"
)

const (
	classHub = 9

	hubPower, hubReset, hubWarmReset = 8, 4, 28 // port features
	hubConnectChange, hubResetChange = 16, 20
	hubConnected, hubEnabled         = 1 << 0, 1 << 1
	hubLow, hubHigh                  = 1 << 9, 1 << 10
	maxDepth                         = 5
)

type hub struct {
	d     *Device
	ports int
	kids  []*Device // by port
	bad   []bool    // did not work; until it is unplugged
	moved chan struct{}
}

func startHub(d *Device, f *Interface) error {
	if d.depth >= maxDepth {
		return errors.New("usb: too many hubs in a row")
	}
	typ := uint16(0x29)
	if d.speed >= speedSuper {
		typ = 0x2a
		if _, err := d.Control(0x20, 12, uint16(d.depth), 0, nil); err != nil { // Set Hub Depth
			return err
		}
	}
	b := make([]byte, 16)
	n, err := d.Control(0xa0, reqDescriptor, typ<<8, 0, b)
	if err != nil || n < 7 {
		return fmt.Errorf("no hub descriptor: %d bytes, %v", n, err)
	}
	u := &hub{d: d, ports: min(int(b[2]), 15), moved: make(chan struct{}, 1)}
	u.kids, u.bad = make([]*Device, u.ports+1), make([]bool, u.ports+1)
	last := 1
	for i, ep := range d.eps {
		if ep != nil {
			last = i
		}
	}
	d.slotContext(last)
	s := d.in(1)
	put32(s, d.route|uint32(d.speed)<<20|1<<26|uint32(last)<<27)
	put32(s+4, uint32(d.rootPort)<<16|uint32(u.ports)<<24)
	if d.speed == speedHigh {
		put32(s+8, uint32(b[3]>>5&3)<<16) // how long its translator thinks
	}
	if err := d.inputCommand(cmdConfigure, 1); err != nil {
		return err
	}
	for p := 1; p <= u.ports; p++ {
		if _, err := d.Control(0x23, reqSet, hubPower, uint16(p), nil); err != nil {
			return err
		}
	}
	time.Sleep(max(time.Duration(b[5])*2*time.Millisecond, 100*time.Millisecond))
	for _, e := range f.Endpoints {
		if e.Kind == epInt && e.Address&dirIn != 0 {
			d.Listen(e.Address, e.MaxPacket&0x7ff, 2, func([]byte) {
				select {
				case u.moved <- struct{}{}:
				default:
				}
			})
		}
	}
	d.h.busy.Add(1)
	go u.watch()
	return nil
}

func (u *hub) status(p int) (status, change uint16, err error) {
	b := make([]byte, 4)
	if n, err := u.d.Control(0xa3, reqStatus, 0, uint16(p), b); err != nil || n < 4 {
		return 0, 0, errors.Join(err, errors.New("usb: no port status"))
	}
	return binary.LittleEndian.Uint16(b), binary.LittleEndian.Uint16(b[2:]), nil
}

func (u *hub) clear(p int, change uint16) {
	for i := uint16(0); i < 16; i++ {
		if change>>i&1 != 0 {
			u.d.Control(0x23, reqClear, hubConnectChange+i, uint16(p), nil)
		}
	}
}

func (u *hub) watch() {
	var first sync.Once
	defer first.Do(func() { u.d.h.busy.Add(-1) })
	defer func() {
		for _, k := range u.kids {
			if k != nil {
				k.remove()
			}
		}
	}()
	for {
		for p := 1; p <= u.ports; p++ {
			st, ch, err := u.status(p)
			if u.d.isGone() {
				return
			}
			if err != nil {
				continue
			}
			u.clear(p, ch)
			connected := st&hubConnected != 0
			if k := u.kids[p]; k != nil && (!connected || st&hubEnabled == 0 || ch&1 != 0) {
				k.remove()
				u.kids[p] = nil
			}
			if !connected {
				u.bad[p] = false
			}
			if connected && u.kids[p] == nil && !u.bad[p] {
				u.plugged(p)
			}
		}
		first.Do(func() { u.d.h.busy.Add(-1) })
		select {
		case <-u.moved:
		case <-u.d.gone:
			return
		case <-time.After(5 * time.Second):
		}
	}
}

func (u *hub) plugged(p int) {
	time.Sleep(100 * time.Millisecond) // until the contacts are quiet
	var err error
	for try := 0; try < 3; try++ {
		d := &Device{h: u.d.h, rootPort: u.d.rootPort, parent: u.d, port: p, depth: u.d.depth + 1,
			route: u.d.route | uint32(p)<<(4*u.d.depth), path: fmt.Sprintf("%s.%d", u.d.path, p)}
		if d, err = u.d.h.attach(d, func() (int, error) { return u.reset(p, try > 0) }); err == nil {
			u.kids[p] = d
			return
		}
		if errors.Is(err, errUnplugged) || u.d.isGone() {
			return
		}
	}
	u.bad[p] = true
	u.d.h.logf("%s.%d: %v", u.d.path, p, err)
}

func (u *hub) reset(p int, again bool) (int, error) {
	f := uint16(hubReset)
	if again && u.d.speed >= speedSuper {
		f = hubWarmReset
	}
	if _, err := u.d.Control(0x23, reqSet, f, uint16(p), nil); err != nil {
		return 0, err
	}
	for t := time.Now(); time.Since(t) < time.Second; {
		time.Sleep(10 * time.Millisecond)
		st, ch, err := u.status(p)
		if err != nil {
			return 0, err
		}
		if st&hubConnected == 0 {
			return 0, errUnplugged
		}
		if ch&(1<<(hubResetChange-hubConnectChange)) == 0 {
			continue
		}
		u.clear(p, ch)
		time.Sleep(20 * time.Millisecond)
		switch {
		case st&hubEnabled == 0:
			return 0, errors.New("usb: the port does not come up")
		case u.d.speed >= speedSuper:
			return u.d.speed, nil
		case st&hubLow != 0:
			return speedLow, nil
		case st&hubHigh != 0:
			return speedHigh, nil
		}
		return speedFull, nil
	}
	return 0, errors.New("usb: the port's reset does not end")
}
