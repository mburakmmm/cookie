package virtio

import (
	"errors"
	"sync"
	"time"
	"unsafe"

	"cookie/shim"
)

// virtio-net (virtio 1.2 §5.1): one receive and one transmit queue, the
// MAC from config space, no offloads (the stack computes checksums), no
// mergeable buffers. Every frame is preceded by the 12-byte virtio_net_hdr.

const (
	netFeatMAC   = 1 << 5
	netHdrLen    = 12
	rxBufs       = 64
	maxFrame     = 1514
	txTimeout    = 5 * time.Second
	netQueueSize = 128
)

var ErrFrame = errors.New("virtio-net: frame too large")

// Net is a virtio network device.
type Net struct {
	d      *Device
	rx, tx *Queue
	MAC    [6]byte
	txMu   sync.Mutex
	txPA   uintptr
	txVA   uintptr
	handle func(frame []byte)

	RxFrames, TxFrames, RxDropped uint64
}

// OpenNet initialises a virtio-net device; handle receives every frame
// (from a driver goroutine; the slice is only valid during the call).
func OpenNet(info shim.Dev, handle func(frame []byte)) (*Net, error) {
	d, err := Open(info, netFeatMAC)
	if err != nil {
		return nil, err
	}
	n := &Net{d: d, handle: handle}
	if d.Features&netFeatMAC != 0 {
		for i := range n.MAC {
			n.MAC[i] = d.Config8(uintptr(i))
		}
	} else {
		n.MAC = [6]byte{0x52, 0x54, 0x00, 0xc0, 0x0c, 0x1e} // locally administered
	}
	if n.rx, err = d.Queue(0, netQueueSize); err != nil {
		return nil, err
	}
	if n.tx, err = d.Queue(1, netQueueSize); err != nil {
		return nil, err
	}
	if n.txPA, n.txVA = shim.DMAAlloc(); n.txPA == 0 {
		return nil, errors.New("virtio-net: out of DMA memory")
	}
	d.Ready()
	// One receive goroutine, fed in used-ring order: frames must reach the
	// stack in the order the device delivered them (TCP drops reordered
	// segments; separate goroutines per buffer reordered them).
	pas, vas := make([]uintptr, rxBufs), make([]uintptr, rxBufs)
	done := make(chan Completion, rxBufs)
	for i := range pas {
		if pas[i], vas[i] = shim.DMAAlloc(); pas[i] == 0 {
			return nil, errors.New("virtio-net: out of DMA memory")
		}
		if err := n.rx.SubmitOrdered([]Buf{{PA: pas[i], Len: shim.PageSize, Write: true}}, done, i); err != nil {
			return nil, err
		}
	}
	go n.receive(pas, vas, done)
	return n, nil
}

// receive hands frames up in arrival order and reposts their buffers.
func (n *Net) receive(pas, vas []uintptr, done chan Completion) {
	for c := range done {
		if c.Err != nil {
			return
		}
		if c.N <= netHdrLen || c.N > netHdrLen+maxFrame+4 {
			n.RxDropped++
		} else {
			n.RxFrames++
			n.handle(unsafe.Slice((*byte)(unsafe.Pointer(vas[c.Token]+netHdrLen)), c.N-netHdrLen))
		}
		if err := n.rx.SubmitOrdered([]Buf{{PA: pas[c.Token], Len: shim.PageSize, Write: true}}, done, c.Token); err != nil {
			return
		}
	}
}

// Send transmits one Ethernet frame (without FCS).
func (n *Net) Send(frame []byte) error {
	if len(frame) > maxFrame {
		return ErrFrame
	}
	n.txMu.Lock()
	defer n.txMu.Unlock()
	buf := unsafe.Slice((*byte)(unsafe.Pointer(n.txVA)), shim.PageSize)
	clear(buf[:netHdrLen])
	copy(buf[netHdrLen:], frame)
	l := len(frame)
	if l < 60 {
		clear(buf[netHdrLen+l : netHdrLen+60])
		l = 60 // minimum Ethernet payload
	}
	if _, err := n.tx.Do([]Buf{{PA: n.txPA, Len: uint32(netHdrLen + l)}}, txTimeout); err != nil {
		return err
	}
	n.TxFrames++
	return nil
}
