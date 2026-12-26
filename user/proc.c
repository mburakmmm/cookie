#include "sys.h"
/* Process model: fork (isolated copy), wait4 status/WNOHANG/ECHILD, exit
 * codes and signals, threads (CLONE_THREAD) with futex and CLEARTID, vfork,
 * credentials and signal permission checks. */
#define CLONE_VM 0x100
#define CLONE_FS 0x200
#define CLONE_FILES 0x400
#define CLONE_SIGHAND 0x800
#define CLONE_VFORK 0x4000
#define CLONE_THREAD 0x10000
#define CLONE_SYSVSEM 0x40000
#define CLONE_SETTLS 0x80000
#define CLONE_PARENT_SETTID 0x100000
#define CLONE_CHILD_CLEARTID 0x200000
#define FUTEX_WAIT 0
#define FUTEX_WAKE 1
#define FUTEX_PRIVATE 128

static volatile int shared = 41;
static volatile u32 counter;
static volatile int ctid1, ctid2, ptid;
static char tstack1[65536] __attribute__((aligned(16)));
static char tstack2[65536] __attribute__((aligned(16)));

/* Raw thread start: clone returns 0 on the new stack; the child runs fn and
 * exits with SYS_exit (the thread only). */
static i64 spawn_thread(void *stack_top, volatile int *ctid, void (*fn)(void)) {
#ifdef __x86_64__
	i64 r = SYS_clone;
	register i64 r10 __asm__("r10") = (i64)ctid;
	register i64 r8 __asm__("r8") = 0x1234; /* TLS for the child */
	register void (*r9)(void) __asm__("r9") = fn;
	__asm__ volatile("syscall\n test %%rax, %%rax\n jnz 1f\n call *%%r9\n xor %%edi, %%edi\n mov $60, %%eax\n syscall\n 1:"
	                 : "+a"(r) : "D"(CLONE_VM | CLONE_FS | CLONE_FILES | CLONE_SIGHAND | CLONE_THREAD | CLONE_SYSVSEM |
	                                 CLONE_PARENT_SETTID | CLONE_CHILD_CLEARTID | CLONE_SETTLS),
	                   "S"(stack_top), "d"(&ptid), "r"(r10), "r"(r8), "r"(r9) : "rcx", "r11", "memory");
	return r;
#else
	register i64 x8 __asm__("x8") = SYS_clone;
	register i64 x0 __asm__("x0") = CLONE_VM | CLONE_FS | CLONE_FILES | CLONE_SIGHAND | CLONE_THREAD | CLONE_SYSVSEM |
	                                CLONE_PARENT_SETTID | CLONE_CHILD_CLEARTID | CLONE_SETTLS;
	register i64 x1 __asm__("x1") = (i64)stack_top;
	register i64 x2 __asm__("x2") = (i64)&ptid;
	register i64 x3 __asm__("x3") = 0x1234; /* TLS for the child */
	register i64 x4 __asm__("x4") = (i64)ctid;
	register void (*x5)(void) __asm__("x5") = fn;
	__asm__ volatile("svc #0\n cbnz x0, 1f\n blr x5\n mov x0, #0\n mov x8, #93\n svc #0\n 1:"
	                 : "+r"(x0) : "r"(x8), "r"(x1), "r"(x2), "r"(x3), "r"(x4), "r"(x5) : "memory", "x30");
	return x0;
#endif
}
static void futex_wait_zero(volatile int *a) {
	int v;
	while ((v = *a) != 0) sys6(SYS_futex, (i64)a, FUTEX_WAIT, v, 0, 0, 0);
}
static volatile u64 child_tls;
static volatile i64 child_tid, child_pid;
static void thread_fn(void) {
	u64 tp = 0;
#ifdef __x86_64__
	sys2(SYS_arch_prctl, 0x1003 /* ARCH_GET_FS */, &tp);
#else
	__asm__ volatile("mrs %0, tpidr_el0" : "=r"(tp));
#endif
	child_tls = tp;
	child_tid = gettid(); child_pid = getpid();
	for (int i = 0; i < 100000; i++) __atomic_fetch_add(&counter, 1, __ATOMIC_RELAXED);
}

int main(int argc, char **argv, char **envp, u64 *auxv) {
	(void)argc; (void)argv; (void)envp; (void)auxv;
	int st = 0;
	/* fork: separate address space */
	i64 c = fork();
	if (c == 0) { shared = 99; exit_group(shared == 99 && sys0(SYS_getppid) > 1 ? 42 : 1); }
	check("fork-returns-pid", c > 0, 0, 0);
	check("wait4-exit-status", wait4(c, &st, 0) == c && WIFEXITED(st) && WEXITSTATUS(st) == 42, "status", st);
	check("fork-memory-isolated", shared == 41, 0, 0);
	check("wait4-echild", wait4(-1, &st, 0) == -ECHILD, 0, 0);
	c = fork();
	if (c == 0) { msleep(100); exit_group(3); }
	check("wait4-wnohang", wait4(c, &st, 1) == 0, 0, 0);
	check("wait4-any", wait4(-1, &st, 0) == c && WEXITSTATUS(st) == 3, 0, 0);
	c = fork();
	if (c == 0) { *(volatile int *)0 = 1; exit_group(0); }
	wait4(c, &st, 0);
	check("child-segv-status", WIFSIGNALED(st) && WTERMSIG(st) == SIGSEGV, "status", st);
	check("wait4-bad-options", wait4(-1, &st, 0x100) == -EINVAL, 0, 0);
	/* threads: shared memory, TLS, CLEARTID wakeup, TID != PID */
	counter = 0; ctid1 = 1; ctid2 = 1;
	i64 t1 = spawn_thread(tstack1 + sizeof tstack1, &ctid1, thread_fn);
	i64 t2 = spawn_thread(tstack2 + sizeof tstack2, &ctid2, thread_fn);
	for (int i = 0; i < 100000; i++) __atomic_fetch_add(&counter, 1, __ATOMIC_RELAXED);
	futex_wait_zero(&ctid1);
	futex_wait_zero(&ctid2);
	check("clone-thread-tids", t1 > 0 && t2 > 0 && t1 != t2 && t1 != getpid(), 0, 0);
	check("thread-shared-atomics", counter == 300000, "counter", counter);
	check("thread-tls-and-identity", child_tls == 0x1234 && child_pid == getpid() && child_tid != getpid(), 0, 0);
	/* futex errors */
	volatile int fw = 5;
	check("futex-eagain", sys6(SYS_futex, (i64)&fw, FUTEX_WAIT | FUTEX_PRIVATE, 4, 0, 0, 0) == -EAGAIN, 0, 0);
	struct kts to = { 0, 20000000 };
	check("futex-etimedout", sys6(SYS_futex, (i64)&fw, FUTEX_WAIT | FUTEX_PRIVATE, 5, (i64)&to, 0, 0) == -110, 0, 0);
	check("futex-unaligned-einval", sys6(SYS_futex, (i64)&fw + 1, FUTEX_WAKE, 1, 0, 0, 0) == -EINVAL, 0, 0);
	check("futex-efault", sys6(SYS_futex, KERNEL_VA, FUTEX_WAIT, 0, 0, 0, 0) == -EFAULT, 0, 0);
	check("futex-wake-none", sys6(SYS_futex, (i64)&fw, FUTEX_WAKE | FUTEX_PRIVATE, 1, 0, 0, 0) == 0, 0, 0);
	/* vfork: the parent waits for the child's exit */
	shared = 41;
	c = sys5(SYS_clone, CLONE_VM | CLONE_VFORK | SIGCHLD, 0, 0, 0, 0);
	if (c == 0) sys1(SYS_exit_group, 6);
	check("vfork", c > 0 && wait4(c, &st, 0) == c && WEXITSTATUS(st) == 6, 0, 0);
	/* credentials: an unprivileged process may not signal root's processes */
	c = fork();
	if (c == 0) { for (;;) msleep(1000); } /* lives until the parent kills it */
	i64 d = fork();
	if (d == 0) {
		int ok = sys1(SYS_setuid, 1000) == 0 && sys0(SYS_getuid) == 1000 && sys0(SYS_geteuid) == 1000;
		ok = ok && sys2(SYS_kill, c, SIGKILL) == -EPERM; /* the root sibling */
		ok = ok && sys2(SYS_kill, getpid(), 0) == 0;      /* itself */
		ok = ok && sys1(SYS_setuid, 0) == -EPERM;         /* no way back */
		exit_group(ok ? 0 : 1);
	}
	wait4(d, &st, 0);
	check("cred-setuid-kill-eperm", WIFEXITED(st) && WEXITSTATUS(st) == 0, "status", st);
	sys2(SYS_kill, c, SIGKILL);
	wait4(c, &st, 0);
	check("cred-root-sibling-alive", WIFSIGNALED(st) && WTERMSIG(st) == SIGKILL, "status", st);
	os("PROC DONE fails="); od(fails); oc('\n');
	return fails ? 1 : 0;
}
