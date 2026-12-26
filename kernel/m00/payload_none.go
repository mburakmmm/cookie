//go:build nopayload

package main

import "embed"

const (
	hasPayload = false
	payloadDir = ""
)

var userbin embed.FS
var initramfs, initramfsM05, initramfsM06, initramfsM07 []byte
