"""The empty UEFI variable store of the 4 MB OVMF firmware (x86-64):
ovmf-vars.py OUT. Homebrew's QEMU ships the firmware without one. The
layout is that of the UEFI PI specification (firmware volume header, volume
3) and EDK2's variable store and fault tolerant write headers: 256 KiB of
variables, 4 KiB event log, 4 KiB write journal, 264 KiB spare."""
import struct, sys, uuid

BLOCK, BLOCKS = 4096, 0x84
VARS, WORK = 0x40000, 0x41000
guid = lambda s: uuid.UUID(s).bytes_le
fv = struct.pack("<16x16sQ4sIHHHBBIIII", guid("fff12b8d-7696-4c8b-a985-2747075b4f50"), BLOCK * BLOCKS, b"_FVH",
                 0x0004FEFF, 72, 0, 0, 0, 2, BLOCKS, BLOCK, 0, 0)
sum16 = -sum(struct.unpack("<36H", fv)) & 0xFFFF
fv = fv[:50] + struct.pack("<H", sum16) + fv[52:]
store = struct.pack("<16sIBBHI", guid("aaf32c78-947b-439a-a180-2e144ec37792"), VARS - len(fv), 0x5A, 0xFE, 0, 0)
work = guid("9e58292b-7c68-497d-a0ce-6500fd9f1b95")
import zlib  # the header's CRC is taken with its own field and state erased
size = struct.pack("<Q", BLOCK - 32)
crc = zlib.crc32(work + b"\xff" * 8 + size)
out = bytearray(b"\xff" * (BLOCK * BLOCKS))
out[: len(fv + store)] = fv + store
out[WORK : WORK + 32] = work + struct.pack("<I", crc) + b"\xfe\xff\xff\xff" + size
open(sys.argv[1], "wb").write(out)
