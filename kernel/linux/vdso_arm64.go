package linux

const (
	vdsoVersion = "LINUX_2.6.39"
	vdsoStep    = 4 // the end mark is looked for at these steps
)

// vdsoMark ends each function of uvdsoText: brk #0x1234.
var vdsoMark = [vdsoStep]byte{0x80, 0x46, 0x22, 0xd4}

var vdsoNames = []string{"__kernel_clock_gettime", "__kernel_gettimeofday", "__kernel_clock_getres", "__kernel_rt_sigreturn"}
