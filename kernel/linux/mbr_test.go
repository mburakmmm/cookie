package linux

import (
	"encoding/binary"
	"testing"
)

type memDisk []byte

func (d memDisk) ReadAt(p []byte, off int64) error  { copy(p, d[off:]); return nil }
func (d memDisk) WriteAt(p []byte, off int64) error { copy(d[off:], p); return nil }
func (d memDisk) Flush() error                      { return nil }
func (d memDisk) Size() int64                       { return int64(len(d)) }

func TestMBR(t *testing.T) {
	d := make(memDisk, 1<<20)
	put := func(i int, flag, typ byte, start, n uint32) {
		e := d[446+16*i:]
		e[0], e[4] = flag, typ
		binary.LittleEndian.PutUint32(e[8:], start)
		binary.LittleEndian.PutUint32(e[12:], n)
	}
	if p, _ := readPartitions(d); p != nil {
		t.Error("an empty disk", p)
	}
	d[510], d[511] = 0x55, 0xaa
	binary.LittleEndian.PutUint32(d[440:], 0xabcd)
	put(0, 0x80, 0x0c, 64, 100)
	put(1, 0, 5, 200, 100) // extended
	put(3, 0, 0x83, 1000, 1048)
	p, err := readPartitions(d)
	if err != nil || len(p) != 2 || p[0].uuid != "0000abcd-01" || p[0].off != 64*512 || p[1].index != 4 || p[1].size != 1048*512 {
		t.Errorf("%v %+v", err, p)
	}
	put(3, 0, 0x83, 1000, 1049) // beyond the end
	if p, _ := readPartitions(d); p != nil {
		t.Error("beyond the end", p)
	}
	put(3, 0x20, 0x83, 1000, 10) // a boot sector's code
	if p, _ := readPartitions(d); p != nil {
		t.Error("no table", p)
	}
}
