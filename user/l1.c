#include "sys.h"
/* L1 syscall semantics (LINUX_ABI.md L1 memory & entry + identity/time/fd).
 * Output lines are deterministic so they can be diffed against Linux. */
static char data_page[8192] __attribute__((aligned(4096)));

int main(int argc, char **argv, char **envp, u64 *auxv) {
	(void)argc; (void)argv; (void)envp; (void)auxv;
	/* fds and user pointers */
	check("write-zero", sys3(SYS_write, 1, "", 0) == 0, 0, 0);
	check("write-ebadf", sys3(SYS_write, 99, "x", 1) == -EBADF, 0, 0);
	check("write-null-efault", sys3(SYS_write, 1, 0x10, 4) == -EFAULT, 0, 0);
	check("write-kernel-efault", sys3(SYS_write, 1, KERNEL_VA, 4) == -EFAULT, 0, 0);
	check("write-physmap-efault", sys3(SYS_write, 1, PHYSMAP_VA, 4) == -EFAULT, 0, 0);
	check("write-wrap-efault", sys3(SYS_write, 1, 0x7ffffffffff0UL, 64) == -EFAULT, 0, 0);
	check("getrandom-into-text-efault", sys3(SYS_getrandom, (void *)main, 4, 0) == -EFAULT, 0, 0);
	check("close-ebadf", sys1(SYS_close, 99) == -EBADF, 0, 0);
	i64 d = sys1(SYS_dup, 1);
	check("dup-lowest", d == 3, "fd", d);
	check("fcntl-cloexec", sys3(SYS_fcntl, d, 2, 1) == 0 && sys2(SYS_fcntl, d, 1) == 1, 0, 0);
	check("dup3-same-einval", sys3(SYS_dup3, d, d, 0) == -EINVAL, 0, 0);
	check("dup3", sys3(SYS_dup3, d, 9, 0) == 9 && sys1(SYS_close, 9) == 0 && sys1(SYS_close, d) == 0, 0, 0);
	struct { const char *b; u64 l; } iov[2] = { { "T writev", 8 }, { " PASS\n", 6 } };
	i64 wv = sys3(SYS_writev, 1, iov, 2);
	check("writev-count", wv == 14, "n", wv);
	check("openat-enoent", sys4(SYS_openat, -100, "/cookie-no-such-file", 0, 0) == -ENOENT, 0, 0);
	check("openat-path-efault", sys4(SYS_openat, -100, KERNEL_VA, 0, 0) == -EFAULT, 0, 0);
	check("execve-enoent", sys3(SYS_execve, "/cookie-no-such-file", 0, 0) == -ENOENT, 0, 0);
	/* identity */
	check("getpid-is-tid", getpid() == gettid(), 0, 0);
	check("getppid-positive", sys0(SYS_getppid) > 0, 0, 0);
	check("set-tid-address", sys1(SYS_set_tid_address, 0) == gettid(), 0, 0);
	struct { char s[65], n[65], r[65], v[65], m[65], d[65]; } u;
	check("uname", sys1(SYS_uname, &u) == 0 && streq(u.s, "Linux") && streq(u.m, MACHINE), 0, 0);
	check("uname-efault", sys1(SYS_uname, KERNEL_VA) == -EFAULT, 0, 0);
	check("enosys", sys0(999) == -ENOSYS, 0, 0);
	/* time */
	struct kts a, b;
	check("clock-monotonic", sys2(SYS_clock_gettime, 1, &a) == 0 && sys2(SYS_clock_gettime, 1, &b) == 0 &&
	      (b.sec > a.sec || (b.sec == a.sec && b.nsec >= a.nsec)), 0, 0);
	check("clock-einval", sys2(SYS_clock_gettime, 99, &a) == -EINVAL, 0, 0);
	check("clock-efault", sys2(SYS_clock_gettime, 1, KERNEL_VA) == -EFAULT, 0, 0);
	struct kts bad = { 0, 1000000000 };
	check("nanosleep-einval", sys2(SYS_nanosleep, &bad, 0) == -EINVAL, 0, 0);
	struct kts ten = { 0, 10000000 };
	sys2(SYS_clock_gettime, 1, &a);
	i64 ns = sys2(SYS_nanosleep, &ten, 0);
	sys2(SYS_clock_gettime, 1, &b);
	i64 el = (b.sec - a.sec) * 1000000000L + (b.nsec - a.nsec);
	check("nanosleep-10ms", ns == 0 && el >= 10000000L, 0, 0);
	u8 rnd[32];
	check("getrandom", sys3(SYS_getrandom, rnd, 32, 0) == 32, 0, 0);
	check("getrandom-flags-einval", sys3(SYS_getrandom, rnd, 32, 6) == -EINVAL, 0, 0);
	u64 cpus[2];
	check("affinity-small-einval", sys3(SYS_sched_getaffinity, 0, 4, cpus) == -EINVAL, 0, 0);
	check("affinity", sys3(SYS_sched_getaffinity, 0, 16, cpus) == 8 && cpus[0] != 0, 0, 0);
	/* memory: mmap / munmap / mprotect / madvise / brk */
	i64 m = anon(8192);
	u8 *p = (u8 *)m;
	int zero = m > 0 && p[0] == 0 && p[8191] == 0;
	if (m > 0) { p[0] = 0xa5; p[8191] = 0x5a; }
	check("mmap-anon-zero-rw", zero && p[0] == 0xa5 && p[8191] == 0x5a, 0, 0);
	check("mmap-len0-einval", mmap_(0, 0, PROT_READ, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0) == -EINVAL, 0, 0);
	check("mmap-noflags-einval", mmap_(0, 4096, PROT_READ, MAP_ANONYMOUS, -1, 0) == -EINVAL, 0, 0);
	check("mmap-fixed-unaligned-einval", mmap_(m + 1, 4096, PROT_READ, MAP_PRIVATE | MAP_ANONYMOUS | MAP_FIXED, -1, 0) == -EINVAL, 0, 0);
	check("mmap-badfd-ebadf", mmap_(0, 4096, PROT_READ, MAP_PRIVATE, 99, 0) == -EBADF, 0, 0);
	check("mmap-noreplace-eexist", mmap_(m, 4096, PROT_READ, MAP_PRIVATE | MAP_ANONYMOUS | MAP_FIXED_NOREPLACE, -1, 0) == -EEXIST, 0, 0);
	i64 f = mmap_(m + 4096, 4096, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS | MAP_FIXED, -1, 0);
	check("mmap-fixed-replace-zero", f == m + 4096 && p[8191] == 0 && p[0] == 0xa5, 0, 0);
	u64 hint = 0x100000000UL;
	check("mmap-hint-honoured", mmap_(hint, 4096, PROT_READ, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0) == (i64)hint, 0, 0);
	check("munmap-unaligned-einval", sys2(SYS_munmap, m + 1, 4096) == -EINVAL, 0, 0);
	check("munmap-len0-einval", sys2(SYS_munmap, m, 0) == -EINVAL, 0, 0);
	check("mprotect-unmapped-enomem", sys3(SYS_mprotect, 0x200000000UL, 4096, PROT_READ) == -ENOMEM, 0, 0);
	check("mprotect-unaligned-einval", sys3(SYS_mprotect, m + 1, 4096, PROT_READ) == -EINVAL, 0, 0);
	p[0] = 7;
	check("madvise-dontneed-zeroes", sys3(SYS_madvise, m, 4096, 4) == 0 && p[0] == 0, 0, 0);
	check("munmap", sys2(SYS_munmap, m, 8192) == 0 && sys2(SYS_munmap, hint, 4096) == 0, 0, 0);
	i64 b0 = sys1(SYS_brk, 0);
	i64 b1 = sys1(SYS_brk, b0 + 65536);
	int brk_rw = 0;
	if (b1 == b0 + 65536) { ((u8 *)b0)[65535] = 1; brk_rw = ((u8 *)b0)[0] == 0; }
	check("brk-grow", b0 > 0 && b1 == b0 + 65536 && brk_rw, 0, 0);
	check("brk-shrink", sys1(SYS_brk, b0) == b0, 0, 0);
	check("brk-below-start-ignored", sys1(SYS_brk, 4096) == b0, 0, 0);
	data_page[0] = 1;
	check("data-bss-rw", data_page[0] == 1 && data_page[8191] == 0, 0, 0);
	/* signals: argument checking */
	check("sigaction-sigkill-einval", sigact(SIGKILL, (void *)1, 0, 0, 0) == -EINVAL, 0, 0);
	check("sigaction-65-einval", sigact(65, 0, 0, 0, 0) == -EINVAL, 0, 0);
	check("sigaction-efault", sys4(SYS_rt_sigaction, SIGUSR1, KERNEL_VA, 0, 8) == -EFAULT, 0, 0);
	check("sigprocmask-how-einval", sys4(SYS_rt_sigprocmask, 7, &hint, 0, 8) == -EINVAL, 0, 0);
	check("sigprocmask-size-einval", sys4(SYS_rt_sigprocmask, 0, &hint, 0, 4) == -EINVAL, 0, 0);
	check("kill-probe-self", sys2(SYS_kill, getpid(), 0) == 0, 0, 0);
	check("kill-esrch", sys2(SYS_kill, 999999, 0) == -ESRCH, 0, 0);
	check("tgkill-esrch", tgkill(getpid(), 999999, 0) == -ESRCH, 0, 0);
	check("sched-yield", sys0(SYS_sched_yield) == 0, 0, 0);
	struct { u64 cur, max; } rl;
	check("prlimit-stack-8m", sys4(SYS_prlimit64, 0, 3, 0, &rl) == 0 && rl.cur == 8 << 20, 0, 0);
	os("L1 DONE fails="); od(fails); oc('\n');
	return fails ? 1 : 0;
}
