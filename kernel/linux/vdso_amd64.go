package linux

const (
	vdsoVersion = "LINUX_2.6"
	vdsoStep    = 1 // the end mark is looked for at these steps
)

// vdsoMark ends each function of uvdsoText: ud2 and six more bytes.
var vdsoMark = [8]byte{0x0f, 0x0b, 0x00, 0x1c, 0xc0, 0xd1, 0xc0, 0x51}

var vdsoNames = []string{"__vdso_clock_gettime", "__vdso_gettimeofday", "__vdso_clock_getres", "__vdso_time", "__vdso_getcpu"}
