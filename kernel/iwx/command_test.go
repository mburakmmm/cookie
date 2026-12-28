package iwx

import (
	"bytes"
	"encoding/binary"
	"io"
	"testing"

	"cookie/kernel/wlan"
)

func testCard() *Card {
	return &Card{log: io.Discard, fw: &firmware{api: [8]uint32{0, 1 << (apiScanChannels - 32)}}, alive: make(chan error, 1), replies: make(chan reply, 4),
		ready: make(chan struct{}, 1), scanned: make(chan bool, 1), networks: map[[6]byte]wlan.Network{}}
}

// packet is a message as the card writes it, filled up to 64 bytes.
func packet(group, code, at, queue byte, d []byte) []byte {
	b := append(binary.LittleEndian.AppendUint32(nil, uint32(len(d)+4)), code, group, at, queue)
	b = append(b, d...)
	return append(b, make([]byte, -len(b)&63)...)
}

func heard(status uint32, channel byte, frame []byte) []byte {
	d := make([]byte, 48)
	binary.LittleEndian.PutUint16(d, uint16(len(frame)))
	binary.LittleEndian.PutUint32(d[12:], status)
	d[32], d[33], d[34] = 70, 52, channel
	return append(d, frame...)
}

func beacon(last byte) []byte {
	b := make([]byte, 36)
	b[0], b[21] = 0x80, last
	return append(b, "\x00\x04home"...)
}

func TestPackets(t *testing.T) {
	c := testCard()
	c.packets(bytes.Join([][]byte{
		packet(12, 2, 7, 0, []byte("answer")),
		packet(1|failed, 13, 8, 0, nil),
		packet(0, msgFrame, 0, 0x80, heard(3, 11, beacon(1))),
		packet(0, msgFrame, 0, 0x80, heard(1, 11, beacon(2))),      // damaged
		packet(0, msgFrame, 0, 0x80, heard(3, 11, beacon(3))[:60]), // cut off
		packet(0, msgFrame, 0, 0x80, []byte{1}),                    // cut off
		packet(0, msgInitComplete, 0, 0x80, nil),
		packet(5, msgScanDone, 0, 0x80, make([]byte, 16)), // another group's
		packet(0, msgScanDone, 0, 0x80, []byte{0, 0, 0, 0, 0, 0, 1, 0}),
		{0, 0, 0x55, 0x55, 1, 1, 1, 1},
		packet(12, 2, 9, 0, nil), // old rubbish after the end
	}, nil))
	if r := <-c.replies; r.at != 7 || string(r.data) != "answer" || r.err != nil {
		t.Error(r)
	}
	if r := <-c.replies; r.at != 8 || r.err == nil {
		t.Error(r)
	}
	if n := c.networks[[6]byte{5: 1}]; len(c.networks) != 1 || n.SSID != "home" || n.Channel != 11 || n.Signal != -52 {
		t.Errorf("%+v", c.networks)
	}
	if len(c.replies) != 0 || len(c.ready) != 1 || len(c.scanned) != 1 || !<-c.scanned {
		t.Error("messages")
	}
}

func TestScanCommand(t *testing.T) {
	c := testCard()
	c.allowed = []uint8{1, 36}
	b := c.scanCommand()
	if len(b) != 1940 || len(b) > maxCommand {
		t.Fatal(len(b))
	}
	if h := b[44:]; h[1] != 2 || !bytes.Equal(h[4:20], []byte{0, 0, 0, 0, 1, 1, 1, 0, 0, 0, 0, 0, 36, 0, 1, 0}) {
		t.Errorf("% x", h[:20])
	}
	// The parts of the question lie where it says.
	q := b[44+4+8*maxScanChannels+12:]
	le := binary.LittleEndian
	for i, id := range map[int]byte{0: 0x40, 1: 1, 2: 1} {
		at, n := le.Uint16(q[4*i:]), le.Uint16(q[4*i+2:])
		if n == 0 || q[20+at] != id {
			t.Errorf("part %d: %d+%d", i, at, n)
		}
	}
}

func TestChannels(t *testing.T) {
	c := testCard()
	l := make([]uint32, 110)
	l[0], l[13], l[14], l[50] = 1, 0xfffe, 1, 1
	if c.setChannels(words(l...)); !bytes.Equal(c.allowed, []byte{1}) {
		t.Error(c.allowed)
	}
	c.has5GHz = true
	if c.setChannels(words(l...)); !bytes.Equal(c.allowed, []byte{1, 36, 181}) {
		t.Error(c.allowed)
	}
	if c.setChannels(words(l[:15]...)[:58]); !bytes.Equal(c.allowed, []byte{1}) {
		t.Error(c.allowed)
	}
}

func FuzzPackets(f *testing.F) {
	f.Add(packet(0, msgFrame, 0, 0x80, heard(3, 11, beacon(1))))
	f.Fuzz(func(t *testing.T, b []byte) { testCard().packets(b) })
}
