package virtio

import (
	"encoding/binary"
	"errors"
	"sync"
	"time"
	"unsafe"

	"cookie/shim"
)

// virtio-input (virtio 1.2 §5.8): the device describes itself in config
// space in terms of Linux's evdev and sends its events as (type, code,
// value) on the event queue; LEDs go back on the status queue.

const (
	inCfgName, inCfgSerial, inCfgDevids  = 0x01, 0x02, 0x03
	inCfgProps, inCfgEvBits, inCfgAbs    = 0x10, 0x11, 0x12
	inSelect, inSubsel, inSize, inUnion  = 0, 1, 2, 8
	inputBufs, inputQueue, inputEventLen = 64, 64, 8
	inputMaxEv                           = 0x20
)

// AbsInfo is the range of an absolute axis.
type AbsInfo struct{ Min, Max, Fuzz, Flat, Res int32 }

// Input is a virtio keyboard, mouse, tablet...
type Input struct {
	d      *Device
	ev, st *Queue
	mu     sync.Mutex // status queue and its frame
	stPA   uintptr
	stVA   uintptr

	Name, Serial string
	ID           [4]uint16       // bustype, vendor, product, version
	Props        []byte          // bitmap
	Bits         map[int][]byte  // event type -> bitmap of codes
	Abs          map[int]AbsInfo // axis -> range

	Events uint64
}

func (in *Input) cfg(sel, sub byte) []byte {
	shim.MMIOWrite8(in.d.Info.VA+regConfig+inSelect, sel)
	shim.MMIOWrite8(in.d.Info.VA+regConfig+inSubsel, sub)
	n := min(int(in.d.Config8(inSize)), 128)
	b := make([]byte, n)
	for i := range b {
		b[i] = in.d.Config8(uintptr(inUnion + i))
	}
	return b
}

func cstr(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}

// OpenInput initialises an input device; its events go to handle, in
// order, from one goroutine, once Start is called.
func OpenInput(info shim.Dev) (*Input, error) {
	d, err := Open(info, 0)
	if err != nil {
		return nil, err
	}
	in := &Input{d: d, Bits: map[int][]byte{}, Abs: map[int]AbsInfo{}}
	in.Name, in.Serial = cstr(in.cfg(inCfgName, 0)), cstr(in.cfg(inCfgSerial, 0))
	if b := in.cfg(inCfgDevids, 0); len(b) >= 8 {
		for i := range in.ID {
			in.ID[i] = binary.LittleEndian.Uint16(b[2*i:])
		}
	}
	in.Props = in.cfg(inCfgProps, 0)
	for t := 1; t < inputMaxEv; t++ {
		if b := in.cfg(inCfgEvBits, byte(t)); len(b) > 0 {
			in.Bits[t] = b
		}
	}
	for i, b := range in.Bits[3] { // EV_ABS
		for j := 0; j < 8; j++ {
			if b>>j&1 == 0 || i*8+j > 0x3f {
				continue
			}
			if a := in.cfg(inCfgAbs, byte(i*8+j)); len(a) >= 20 {
				v := func(k int) int32 { return int32(binary.LittleEndian.Uint32(a[4*k:])) }
				in.Abs[i*8+j] = AbsInfo{v(0), v(1), v(2), v(3), v(4)}
			}
		}
	}
	if in.ev, err = d.Queue(0, inputQueue); err != nil {
		return nil, err
	}
	if in.st, err = d.Queue(1, inputQueue); err != nil {
		return nil, err
	}
	if in.stPA, in.stVA = shim.DMAAlloc(); in.stPA == 0 {
		return nil, errors.New("virtio-input: out of DMA memory")
	}
	return in, nil
}

func (in *Input) Start(handle func(typ, code uint16, value int32)) error {
	pa, va := shim.DMAAlloc()
	if pa == 0 {
		return errors.New("virtio-input: out of DMA memory")
	}
	in.d.Ready()
	done := make(chan Completion, inputBufs)
	post := func(i int) error {
		return in.ev.SubmitOrdered([]Buf{{PA: pa + uintptr(i)*inputEventLen, Len: inputEventLen, Write: true}}, done, i)
	}
	for i := 0; i < inputBufs; i++ {
		if err := post(i); err != nil {
			return err
		}
	}
	go func() {
		for c := range done {
			if c.Err != nil {
				return
			}
			b := unsafe.Slice((*byte)(unsafe.Pointer(va+uintptr(c.Token)*inputEventLen)), inputEventLen)
			t, code, v := binary.LittleEndian.Uint16(b), binary.LittleEndian.Uint16(b[2:]), int32(binary.LittleEndian.Uint32(b[4:]))
			if post(c.Token) != nil {
				return
			}
			if c.N == inputEventLen {
				in.Events++
				handle(t, code, v)
			}
		}
	}()
	return nil
}

// Status sends an event to the device (LEDs).
func (in *Input) Status(typ, code uint16, value int32) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	b := unsafe.Slice((*byte)(unsafe.Pointer(in.stVA)), inputEventLen)
	binary.LittleEndian.PutUint16(b, typ)
	binary.LittleEndian.PutUint16(b[2:], code)
	binary.LittleEndian.PutUint32(b[4:], uint32(value))
	_, err := in.st.Do([]Buf{{PA: in.stPA, Len: inputEventLen}}, 5*time.Second)
	return err
}
