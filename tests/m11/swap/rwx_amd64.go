package main

import "encoding/binary"

var flushCode []byte // the CPU sees to it

// MOV [RAX],EBX; JMP to the next line; MOV EAX,n: that is what it stores; RET
var patchSelf = []byte{0x89, 0x18, 0xeb, 0x00, 0xb8, 0, 0, 0, 0, 0xc3}

const patchAt = 5

func patch(n uint32) uint32 { return n }

func gives(n uint32) []byte {
	return append(binary.LittleEndian.AppendUint32([]byte{0xb8}, n), 0xc3)
}
