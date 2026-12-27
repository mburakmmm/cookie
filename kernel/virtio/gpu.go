package virtio

import (
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"time"
	"unsafe"

	"cookie/shim"
)

// virtio-gpu, 2D only (virtio 1.2 §5.7): host resources backed by guest
// frames, transferred and flushed by rectangle. Commands go one at a time
// over the control queue.

const (
	gpuGetDisplayInfo = 0x100
	gpuCreate2D       = 0x101
	gpuUnref          = 0x102
	gpuSetScanout     = 0x103
	gpuFlush          = 0x104
	gpuTransfer       = 0x105
	gpuAttach         = 0x106
	gpuDetach         = 0x107
	gpuOKNoData       = 0x1100
	gpuOKDisplayInfo  = 0x1101

	gpuHdr     = 24
	gpuTimeout = 5 * time.Second
	// GPUMaxPages is the largest buffer: its page list fills the entry pages.
	gpuEntryPages = 40
	GPUMaxPages   = gpuEntryPages * shim.PageSize / 16

	FormatBGRA, FormatBGRX = 1, 2

	// Commands of Post: each has its own piece of a page for the request
	// and the response.
	gpuPosts    = 16
	gpuPostSize = 128
)

// GPU is a virtio display device.
type GPU struct {
	mu     sync.Mutex
	d      *Device
	ctrl   *Queue
	pa, va [2]uintptr // request, response
	epa    []uintptr  // page lists
	eva    []uintptr

	posted   chan Completion // of Post, in the order they ended
	ppa, pva uintptr         // their requests, then their responses
	slots    []int           // free ones

	Commands, Errors uint64
}

func OpenGPU(info shim.Dev) (*GPU, error) {
	d, err := Open(info, 0)
	if err != nil {
		return nil, err
	}
	g := &GPU{d: d}
	if g.ctrl, err = d.Queue(0, 64); err != nil {
		return nil, err
	}
	frame := func() (uintptr, uintptr, error) {
		pa, va := shim.DMAAlloc()
		if pa == 0 {
			return 0, 0, errors.New("virtio-gpu: out of DMA memory")
		}
		return pa, va, nil
	}
	for i := range g.pa {
		if g.pa[i], g.va[i], err = frame(); err != nil {
			return nil, err
		}
	}
	for i := 0; i < gpuEntryPages; i++ {
		pa, va, err := frame()
		if err != nil {
			return nil, err
		}
		g.epa, g.eva = append(g.epa, pa), append(g.eva, va)
	}
	if g.ppa, g.pva, err = frame(); err != nil {
		return nil, err
	}
	g.posted = make(chan Completion, gpuPosts)
	for i := range gpuPosts {
		g.slots = append(g.slots, i)
	}
	d.Ready()
	return g, nil
}

func gpuPage(va uintptr) []byte { return unsafe.Slice((*byte)(unsafe.Pointer(va)), shim.PageSize) }

// cmd sends one command of 32-bit words after the header; extra are the
// page-list buffers of Attach. The response's payload stays in g.va[1].
func (g *GPU) cmd(typ uint32, want uint32, respLen uint32, extra []Buf, words ...uint32) error {
	if err := g.settle(gpuPosts); err != nil {
		return err
	}
	req := gpuPage(g.va[0])
	clear(req[:gpuHdr])
	binary.LittleEndian.PutUint32(req, typ)
	for i, w := range words {
		binary.LittleEndian.PutUint32(req[gpuHdr+4*i:], w)
	}
	resp := gpuPage(g.va[1])
	clear(resp[:gpuHdr])
	bufs := append([]Buf{{PA: g.pa[0], Len: uint32(gpuHdr + 4*len(words))}}, extra...)
	bufs = append(bufs, Buf{PA: g.pa[1], Len: gpuHdr + respLen, Write: true})
	g.Commands++
	n, err := g.ctrl.Do(bufs, gpuTimeout)
	if err == nil && (n < gpuHdr+respLen || binary.LittleEndian.Uint32(resp) != want) {
		err = fmt.Errorf("virtio-gpu: command %#x: answer %#x (%d bytes)", typ, binary.LittleEndian.Uint32(resp), n)
	}
	if err != nil {
		g.Errors++
	}
	return err
}

// Display returns the size of the first enabled scanout and its number.
func (g *GPU) Display() (w, h, scanout int, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err = g.cmd(gpuGetDisplayInfo, gpuOKDisplayInfo, 16*24, nil); err != nil {
		return
	}
	r := gpuPage(g.va[1])[gpuHdr:]
	for i := 0; i < 16; i++ {
		m := r[i*24:]
		w, h = int(binary.LittleEndian.Uint32(m[8:])), int(binary.LittleEndian.Uint32(m[12:]))
		if binary.LittleEndian.Uint32(m[16:]) != 0 && w > 0 && h > 0 && w <= 16384 && h <= 16384 {
			return w, h, i, nil
		}
	}
	return 0, 0, 0, errors.New("virtio-gpu: no display is enabled")
}

// Create makes host resource id of w x h pixels over the given frames.
func (g *GPU) Create(id uint32, format, w, h int, frames []uintptr) error {
	if len(frames) == 0 || len(frames) > GPUMaxPages {
		return errors.New("virtio-gpu: buffer too large")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.cmd(gpuCreate2D, gpuOKNoData, 0, nil, id, uint32(format), uint32(w), uint32(h)); err != nil {
		return err
	}
	n := 0
	for i := 0; i < len(frames); n++ { // physically contiguous runs
		j := i + 1
		for j < len(frames) && frames[j] == frames[j-1]+shim.PageSize {
			j++
		}
		e := gpuPage(g.eva[n*16/shim.PageSize])[n*16%shim.PageSize:]
		binary.LittleEndian.PutUint64(e, uint64(frames[i]))
		binary.LittleEndian.PutUint32(e[8:], uint32((j-i)*shim.PageSize))
		binary.LittleEndian.PutUint32(e[12:], 0)
		i = j
	}
	var extra []Buf
	for off := 0; off < n*16; off += shim.PageSize {
		extra = append(extra, Buf{PA: g.epa[off/shim.PageSize], Len: uint32(min(n*16-off, shim.PageSize))})
	}
	if err := g.cmd(gpuAttach, gpuOKNoData, 0, extra, id, uint32(n)); err != nil {
		g.cmd(gpuUnref, gpuOKNoData, 0, nil, id, 0)
		return err
	}
	return nil
}

// Destroy drops resource id; afterwards the device no longer reads its frames.
func (g *GPU) Destroy(id uint32) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return errors.Join(g.cmd(gpuDetach, gpuOKNoData, 0, nil, id, 0), g.cmd(gpuUnref, gpuOKNoData, 0, nil, id, 0))
}

// Scanout shows w x h pixels of resource id from (x, y); id 0 blanks it.
func (g *GPU) Scanout(scanout int, id uint32, x, y, w, h int) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.cmd(gpuSetScanout, gpuOKNoData, 0, nil, uint32(x), uint32(y), uint32(w), uint32(h), uint32(scanout), id)
}

// Update copies a rectangle of the frames to the host resource and shows it.
func (g *GPU) Update(id uint32, x, y, w, h, stride int) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	r := []uint32{uint32(x), uint32(y), uint32(w), uint32(h)}
	off := uint64(y)*uint64(stride) + uint64(x)*4
	if err := g.cmd(gpuTransfer, gpuOKNoData, 0, nil, append(r[:4:4], uint32(off), uint32(off>>32), id, 0)...); err != nil {
		return err
	}
	return g.cmd(gpuFlush, gpuOKNoData, 0, nil, append(r[:4:4], id, 0)...)
}

// settle takes note of the posted commands that ended, and waits until at
// least free of them can be posted again.
func (g *GPU) settle(free int) error {
	for {
		var c Completion
		if len(g.slots) < free {
			select {
			case c = <-g.posted:
			case <-time.After(gpuTimeout):
				return fmt.Errorf("virtio-gpu: %d commands do not end", gpuPosts-len(g.slots))
			}
		} else {
			select {
			case c = <-g.posted:
			default:
				return nil
			}
		}
		g.slots = append(g.slots, c.Token)
		resp := gpuPage(g.pva)[gpuPosts*gpuPostSize+c.Token*gpuHdr:]
		if got := binary.LittleEndian.Uint32(resp); c.Err != nil || c.N < gpuHdr || got != gpuOKNoData {
			g.Errors++
			if g.Errors <= 10 {
				fmt.Printf("[virtio] gpu: a posted command failed: answer %#x (%d bytes) %v\n", got, c.N, c.Err)
			}
		}
	}
}

func (g *GPU) post(typ uint32, words ...uint32) error {
	i := g.slots[len(g.slots)-1]
	at, rat := i*gpuPostSize, gpuPosts*gpuPostSize+i*gpuHdr
	req := gpuPage(g.pva)[at:][:gpuPostSize]
	clear(req)
	binary.LittleEndian.PutUint32(req, typ)
	for j, w := range words {
		binary.LittleEndian.PutUint32(req[gpuHdr+4*j:], w)
	}
	clear(gpuPage(g.pva)[rat:][:gpuHdr])
	err := g.ctrl.SubmitOrdered([]Buf{{PA: g.ppa + uintptr(at), Len: uint32(gpuHdr + 4*len(words))}, {PA: g.ppa + uintptr(rat), Len: gpuHdr, Write: true}}, g.posted, i)
	if err == nil {
		g.slots = g.slots[:len(g.slots)-1]
		g.Commands++
	}
	return err
}

// Post is Update without waiting for the device, which copies the picture
// a little later, as Linux's driver has it. False if the driver is busy or
// has too much on its way: then nothing was sent. Every other command waits
// for the posted ones to end, so none reads the frames after Destroy.
func (g *GPU) Post(id uint32, x, y, w, h, stride int) bool {
	if !g.mu.TryLock() {
		return false
	}
	defer g.mu.Unlock()
	if g.settle(0) != nil || len(g.slots) < gpuPosts/2+2 {
		return false
	}
	r := [4]uint32{uint32(x), uint32(y), uint32(w), uint32(h)}
	off := uint64(y)*uint64(stride) + uint64(x)*4
	return g.post(gpuTransfer, r[0], r[1], r[2], r[3], uint32(off), uint32(off>>32), id, 0) == nil &&
		g.post(gpuFlush, r[0], r[1], r[2], r[3], id, 0) == nil
}
