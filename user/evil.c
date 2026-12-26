#include "sys.h"
/* Hostile EL0 programs (one per argv[1] mode). Each either dies by the
 * expected signal or reports EFAULT for every hostile pointer; none may
 * affect the kernel or another process. */
static i64 cnt;
static void t_fault(const char *n, i64 r) { check(n, r == -EFAULT, "ret", r); cnt++; }

int main(int argc, char **argv, char **envp, u64 *auxv) {
	(void)envp; (void)auxv;
	const char *m = argc > 1 ? argv[1] : "";
	if (streq(m, "rdkern")) { os("evil rdkern\n"); return (int)*(volatile u64 *)KERNEL_VA; }
	if (streq(m, "wrkern")) { os("evil wrkern\n"); *(volatile u64 *)(KERNEL_VA + 0x210000) = 0xdead; return 0; }
	if (streq(m, "physmap")) { os("evil physmap\n"); return (int)*(volatile u64 *)PHYSMAP_VA; }
	if (streq(m, "jmpkern")) { os("evil jmpkern\n"); ((void (*)(void))KERNEL_VA)(); return 0; }
#ifdef __x86_64__
	/* The same three attempts: interrupts off, another page table root, the
	 * machine's power switch (q35's ACPI port). */
	if (streq(m, "daif")) { os("evil daif\n"); __asm__ volatile("cli"); return 0; }
	if (streq(m, "ttbr")) { os("evil ttbr\n"); __asm__ volatile("mov %0, %%cr3" :: "r"(0UL)); return 0; }
	if (streq(m, "psci")) { os("evil psci\n"); __asm__ volatile("outw %%ax, %%dx" :: "a"(0x2000), "d"(0x604)); return 0; }
	if (streq(m, "stack")) { os("evil stack\n"); __asm__ volatile("mov %0, %%rsp\n push %%rax" :: "r"(KERNEL_VA + 0x400000)); return 0; }
#else
	if (streq(m, "daif")) { os("evil daif\n"); __asm__ volatile("msr daifset, #15"); return 0; }
	if (streq(m, "ttbr")) { os("evil ttbr\n"); __asm__ volatile("msr ttbr0_el1, xzr"); return 0; }
	if (streq(m, "psci")) {
		os("evil psci\n");
		register u64 x0 __asm__("x0") = 0x84000008; /* PSCI SYSTEM_OFF */
		__asm__ volatile("hvc #0" : "+r"(x0));
		__asm__ volatile("smc #0" : "+r"(x0));
		return 0;
	}
	if (streq(m, "stack")) { os("evil stack\n"); __asm__ volatile("mov sp, %0\n str xzr, [sp, #-16]!" :: "r"(KERNEL_VA + 0x400000)); return 0; }
#endif
	if (streq(m, "sigreturn")) { os("evil sigreturn\n"); sys0(SYS_rt_sigreturn); return 0; }
	if (streq(m, "spin")) { os("evil spin\n"); for (;;) __asm__ volatile(""); }
	if (streq(m, "oom")) {
		os("evil oom\n");
		for (;;) { i64 p = anon(1 << 20); if (p < 0) break; for (int i = 0; i < (1 << 20); i += 4096) ((u8 *)p)[i] = 1; }
		os("evil oom: mmap failed before the kernel killed us\n");
		return 3;
	}
	if (streq(m, "ptrs")) {
		/* Hostile pointers into every pointer-taking syscall: kernel text,
		 * kernel data, physmap, NULL, wrapping ranges. Linux gives EFAULT. */
		u64 bad[] = { KERNEL_VA, KERNEL_VA + 0x210000, PHYSMAP_VA, 0x10, 0x7ffffffffff8UL };
		for (unsigned i = 0; i < sizeof bad / sizeof bad[0]; i++) {
			u64 b = bad[i];
			t_fault("ptr-write", sys3(SYS_write, 1, b, 16));
			t_fault("ptr-uname", sys1(SYS_uname, b));
			t_fault("ptr-clock", sys2(SYS_clock_gettime, 0, b));
			t_fault("ptr-nanosleep", sys2(SYS_nanosleep, b, 0));
			t_fault("ptr-sigaction-act", sys4(SYS_rt_sigaction, SIGUSR1, b, 0, 8));
			t_fault("ptr-sigaction-oact", sys4(SYS_rt_sigaction, SIGUSR1, 0, b, 8));
			t_fault("ptr-sigprocmask", sys4(SYS_rt_sigprocmask, 0, b, 0, 8));
			t_fault("ptr-sigprocmask-old", sys4(SYS_rt_sigprocmask, 0, 0, b, 8));
			t_fault("ptr-sigaltstack", sys2(SYS_sigaltstack, b, 0));
			t_fault("ptr-getrandom", sys3(SYS_getrandom, b, 16, 0));
			t_fault("ptr-futex", sys6(SYS_futex, b & ~3UL, 0, 0, 0, 0, 0));
			t_fault("ptr-affinity", sys3(SYS_sched_getaffinity, 0, 8, b));
			t_fault("ptr-writev", sys3(SYS_writev, 1, b, 1));
			t_fault("ptr-openat", sys4(SYS_openat, -100, b, 0, 0));
			t_fault("ptr-execve", sys3(SYS_execve, b, 0, 0));
			t_fault("ptr-getcwd", sys2(SYS_getcwd, b, 64));
			t_fault("ptr-prlimit", sys4(SYS_prlimit64, 0, 3, 0, b));
			struct { u64 base, len; } iov = { b, 16 };
			t_fault("ptr-writev-base", sys3(SYS_writev, 1, &iov, 1));
		}
		int st;
		i64 c = fork();
		if (c == 0) exit_group(0);
		t_fault("ptr-wait4-status", wait4(c, (int *)KERNEL_VA, 0));
		wait4(c, &st, 0);
		os("EVIL PTRS checked="); od(cnt); os(" fails="); od(fails); oc('\n');
		return fails ? 1 : 0;
	}
	if (streq(m, "forkbomb")) {
		/* Children live until the parent has hit the limit (independent of
		 * how fast forks are), then the parent kills and reaps them all. */
		int n = 0; i64 e = 0, kids[256]; /* the shim has 255 process address spaces */
		for (;;) { i64 c = fork(); if (c == 0) { for (;;) msleep(1000); } if (c < 0) { e = c; break; } if (n < 256) kids[n] = c; n++; }
		for (int i = 0; i < n && i < 256; i++) sys2(SYS_kill, kids[i], SIGKILL);
		int st; while (wait4(-1, &st, 0) > 0) {}
		os("EVIL FORKBOMB forked="); od(n); os(" err="); od(e); oc('\n');
		return n > 0 && e == -EAGAIN ? 0 : 1;
	}
	if (streq(m, "killer")) {
		/* Same uid as the spinner: allowed. argv[2] = pid to kill. */
		i64 pid = 0; for (const char *s = argv[2]; *s; s++) pid = pid * 10 + (*s - '0');
		msleep(300);
		i64 r = sys2(SYS_kill, pid, SIGKILL);
		os("evil killer: kill="); od(r); oc('\n');
		return r == 0 ? 0 : 1;
	}
	os("evil: unknown mode\n");
	return 2;
}
