package iwx

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
)

// The firmware's file: a header, then records of a type, a length and data.
const (
	fileMagic  = 0x0a4c5749 // "IWL\n"
	fileHeader = 88

	tlvFlags, tlvSection, tlvPhy     = 18, 19, 23
	tlvAPI, tlvCapabilities          = 29, 30
	tlvPaging, tlvVersions, tlvScans = 32, 48, 31

	cpuSeparator, pagingSeparator = 0xffffcccc, 0xaaaabbbb
	maxSection                    = 32 << 10
	maxImages                     = 64
)

type section struct {
	at   uint32
	data []byte
}

// firmware is the file, taken apart.
type firmware struct {
	name                string
	lmac, umac, paging  []section
	phy                 uint32
	flags               uint32
	api, caps           [8]uint32
	scanChannels        uint32
	commands, notifiers map[[2]uint8]uint8 // group and code: the version of the structure
}

func (f *firmware) hasCap(n uint) bool { return n < 256 && f.caps[n/32]>>(n%32)&1 != 0 }
func (f *firmware) hasAPI(n uint) bool { return n < 256 && f.api[n/32]>>(n%32)&1 != 0 }

func parseFirmware(b []byte) (*firmware, error) {
	le := binary.LittleEndian
	if len(b) < fileHeader || le.Uint32(b) != 0 || le.Uint32(b[4:]) != fileMagic {
		return nil, errors.New("not a firmware file")
	}
	f := &firmware{name: strings.TrimRight(string(b[8:72]), "\x00"), commands: map[[2]uint8]uint8{}, notifiers: map[[2]uint8]uint8{}}
	part, parts := 0, [3]*[]section{&f.lmac, &f.umac, &f.paging}
	for b = b[fileHeader:]; len(b) >= 8; {
		typ, n := le.Uint32(b), uint64(le.Uint32(b[4:]))
		if b = b[8:]; n > uint64(len(b)) {
			return nil, errors.New("the firmware file is cut off")
		}
		d := b[:n]
		b = b[min((n+3)&^3, uint64(len(b))):]
		word := func(i int) uint32 { return le.Uint32(d[i*4:]) }
		switch need := map[uint32]uint64{tlvFlags: 4, tlvSection: 4, tlvPhy: 4, tlvAPI: 8, tlvCapabilities: 8, tlvScans: 4}[typ]; {
		case n < need:
			return nil, fmt.Errorf("the firmware file has a record %d of %d bytes", typ, n)
		case typ == tlvFlags:
			f.flags = word(0)
		case typ == tlvPhy:
			f.phy = word(0)
		case typ == tlvScans:
			f.scanChannels = word(0)
		case typ == tlvAPI && word(0) < 8:
			f.api[word(0)] = word(1)
		case typ == tlvCapabilities && word(0) < 8:
			f.caps[word(0)] = word(1)
		case typ == tlvVersions:
			for ; len(d) >= 4; d = d[4:] {
				k := [2]uint8{d[1], d[0]}
				f.commands[k], f.notifiers[k] = d[2], d[3]
			}
		case typ == tlvSection:
			if at := word(0); at == cpuSeparator || at == pagingSeparator {
				if part++; part == len(parts) {
					return nil, errors.New("the firmware has too many parts")
				}
				continue
			}
			p := parts[part]
			if n-4 > maxSection || len(*p) == maxImages {
				return nil, errors.New("the firmware has a section that is too large")
			}
			*p = append(*p, section{word(0), d[4:]})
		}
	}
	if len(f.lmac) == 0 || len(f.umac) == 0 {
		return nil, errors.New("the firmware file lacks a part")
	}
	return f, nil
}
