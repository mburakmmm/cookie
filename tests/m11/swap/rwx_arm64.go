package main

// DC CVAU, DSB ISH, IC IVAU, DSB ISH, ISB, RET
var flushCode = ints(0xd50b7b20, 0xd5033b9f, 0xd50b7520, 0xd5033b9f, 0xd5033fdf, 0xd65f03c0)

// STR W1,[X0], the same as flushCode, then MOVZ X0,#n: that is what it stores.
var patchSelf = ints(0xb9000001, 0xd50b7b20, 0xd5033b9f, 0xd50b7520, 0xd5033b9f, 0xd5033fdf, 0xd2800000, 0xd65f03c0)

const patchAt = 24

func patch(n uint32) uint32 { return 0xd2800000 | n<<5 }

func gives(n uint32) []byte { return ints(patch(n), 0xd65f03c0) }
