//go:build !nopayload

package main

import "embed"

const payloadDir = "payload/arm64"

//go:embed payload/arm64/userbin/*.elf
var userbin embed.FS

//go:embed payload/arm64/initramfs/initramfs.cpio
var initramfs []byte

// The dynamic userland with BusyBox init as PID 1 (M05).
//
//go:embed payload/arm64/initramfs/m05.cpio
var initramfsM05 []byte

//go:embed payload/arm64/initramfs/m06.cpio
var initramfsM06 []byte

//go:embed payload/arm64/initramfs/m07.cpio
var initramfsM07 []byte
