//go:build !nopayload

package main

import "embed"

// The programs and root file systems of the modes m03 to m07: test inputs
// of scripts/build.sh, among them BusyBox (GPL-2.0). An image that is
// given to others is built with the tag nopayload and has none of them.
const hasPayload = true

//go:embed userbin/*.elf
var userbin embed.FS

//go:embed initramfs/initramfs.cpio
var initramfs []byte

// The dynamic userland with BusyBox init as PID 1 (M05).
//
//go:embed initramfs/m05.cpio
var initramfsM05 []byte

//go:embed initramfs/m06.cpio
var initramfsM06 []byte

//go:embed initramfs/m07.cpio
var initramfsM07 []byte
