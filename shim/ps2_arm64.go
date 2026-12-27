package shim

// No arm64 machine has the PC's keyboard controller.

func PS2Present() bool         { return false }
func PS2Open() (*uint32, bool) { return nil, false }
func PS2Read() (byte, bool)    { return 0, false }
func PS2Write(bool, byte) bool { return false }
