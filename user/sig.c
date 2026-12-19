#include "sys.h"
/* Signal delivery at EL0: handlers, siginfo, masks, sa_mask, SA_NODEFER,
 * SA_RESETHAND, sigaltstack/SA_ONSTACK, fault signals with si_addr and
 * context editing, rt_sigreturn validation, interrupted syscalls. */
static volatile int hits, last_code, last_pid, depth, maxdepth, inmask_ok, on_alt;
static volatile u64 last_addr;
static char altstk[16384] __attribute__((aligned(16)));

static void h_info(int sig, ksiginfo *si, void *uc) {
	(void)uc; hits++; last_code = si->si_code; last_pid = si->u.c.pid;
	if (sig == SIGUSR1) inmask_ok = (sigmask_get() & SIGBIT(SIGUSR1)) != 0;
}
static void h_nodefer(int sig) {
	depth++; if (depth > maxdepth) maxdepth = depth;
	if (depth < 3) tgkill(getpid(), gettid(), sig); /* delivered at once: not blocked */
	depth--;
}
static void h_alt(int sig) {
	(void)sig; char here; on_alt = (u64)&here >= (u64)altstk && (u64)&here < (u64)altstk + sizeof altstk; hits++;
}
static void h_fault(int sig, ksiginfo *si, struct kucontext *uc) {
	(void)sig; hits++; last_code = si->si_code; last_addr = (u64)si->u.addr;
	uc->mc.pc += 4; /* skip the faulting instruction */
}
static void h_badframe(int sig, ksiginfo *si, struct kucontext *uc) {
	(void)sig; (void)si; uc->mc.pstate = 0x3c5; /* EL1h, DAIF masked: must be refused */
}
static void h_noop(int sig) { (void)sig; hits++; }
/* Faulting accesses as fixed single instructions without writeback: the
 * fault handler skips exactly this instruction (pc += 4), so the compiler
 * must not fold address arithmetic into it (e.g. "strb w, [x0, #100]!"). */
static void poke8(u64 a) { __asm__ volatile("strb wzr, [%0]" :: "r"(a) : "memory"); }
static void peek64(u64 a) { u64 v; __asm__ volatile("ldr %0, [%1]" : "=r"(v) : "r"(a) : "memory"); (void)v; }

int main(int argc, char **argv, char **envp, u64 *auxv) {
	(void)argc; (void)argv; (void)envp; (void)auxv;
	int me = getpid();
	/* 1. kill -> SI_USER with the sender's pid; tgkill -> SI_TKILL */
	sigact(SIGUSR1, h_info, SA_SIGINFO, 0, 1);
	hits = 0; sys2(SYS_kill, me, SIGUSR1);
	check("kill-handler", hits == 1 && last_code == 0 && last_pid == me, "code", last_code);
	check("handler-masks-own-signal", inmask_ok, 0, 0);
	check("mask-restored-after-return", (sigmask_get() & SIGBIT(SIGUSR1)) == 0, 0, 0);
	hits = 0; tgkill(me, gettid(), SIGUSR1);
	check("tgkill-handler", hits == 1 && last_code == -6 && last_pid == me, "code", last_code);
	/* 2. without SA_RESTORER the kernel's return trampoline is used */
	sigact(SIGUSR2, h_noop, 0, 0, 0);
	hits = 0; tgkill(me, gettid(), SIGUSR2);
	check("handler-without-restorer", hits == 1, 0, 0);
	/* 3. a blocked signal stays pending and arrives on unblock */
	u64 old;
	sigmask_set(0, SIGBIT(SIGUSR2), &old);
	hits = 0; tgkill(me, gettid(), SIGUSR2);
	int early = hits;
	sigmask_set(2, old, 0);
	check("blocked-then-delivered", early == 0 && hits == 1, 0, 0);
	/* 4. sa_mask blocks other signals inside the handler */
	sigact(SIGUSR1, h_info, SA_SIGINFO, SIGBIT(SIGUSR2), 1);
	hits = 0; tgkill(me, gettid(), SIGUSR1);
	check("sa-mask", hits == 1, 0, 0);
	/* 5. SA_NODEFER: nested delivery of the same signal */
	sigact(SIGUSR2, h_nodefer, SA_NODEFER, 0, 1);
	maxdepth = 0; tgkill(me, gettid(), SIGUSR2);
	check("sa-nodefer-nesting", maxdepth == 3, "depth", maxdepth);
	/* 6. SA_RESETHAND: the second SIGWINCH takes the default (ignore) */
	sigact(SIGWINCH, h_noop, SA_RESETHAND, 0, 1);
	hits = 0; tgkill(me, gettid(), SIGWINCH); tgkill(me, gettid(), SIGWINCH);
	check("sa-resethand", hits == 1, 0, 0);
	/* 7. sigaltstack + SA_ONSTACK */
	struct { void *sp; int flags; int pad; u64 size; } ss = { altstk, 0, 0, sizeof altstk }, os_;
	check("sigaltstack-set", sys2(SYS_sigaltstack, &ss, 0) == 0, 0, 0);
	check("sigaltstack-too-small", (ss.size = 1024, sys2(SYS_sigaltstack, &ss, 0)) == -ENOMEM, 0, 0);
	sigact(SIGUSR2, h_alt, SA_ONSTACK, 0, 1);
	hits = 0; on_alt = 0; tgkill(me, gettid(), SIGUSR2);
	check("sa-onstack", hits == 1 && on_alt, 0, 0);
	sys2(SYS_sigaltstack, 0, &os_);
	check("sigaltstack-query", os_.sp == altstk && os_.size == sizeof altstk && os_.flags == 0, 0, 0);
	ss.flags = 2; sys2(SYS_sigaltstack, &ss, 0); /* SS_DISABLE */
	/* 8. fault signals: SIGSEGV MAPERR/ACCERR with si_addr, SIGILL, SIGTRAP */
	sigact(SIGSEGV, h_fault, SA_SIGINFO, 0, 1);
	sigact(SIGILL, h_fault, SA_SIGINFO, 0, 1);
	sigact(SIGTRAP, h_fault, SA_SIGINFO, 0, 1);
	sigact(SIGBUS, h_fault, SA_SIGINFO, 0, 1);
	hits = 0; poke8(0x18);
	check("sigsegv-null-maperr", hits == 1 && last_code == 1 && last_addr == 0x18, "code", last_code);
	i64 ro = mmap_(0, 4096, PROT_READ, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
	(void)*(volatile u8 *)ro;
	hits = 0; poke8((u64)ro + 100);
	check("sigsegv-readonly-accerr", hits == 1 && last_code == 2 && last_addr == (u64)ro + 100, "code", last_code);
	hits = 0; peek64(KERNEL_VA);
	check("sigsegv-kernel-va", hits == 1 && last_addr == KERNEL_VA, 0, 0);
	hits = 0; __asm__ volatile("udf #0");
	check("sigill-udf", hits == 1 && last_code == 1, "code", last_code);
	hits = 0; __asm__ volatile("brk #0");
	check("sigtrap-brk", hits == 1 && last_code == 1, "code", last_code);
	u64 cpu_ = 0;
	hits = 0; __asm__ volatile("mrs %0, sctlr_el1" : "=r"(cpu_));
	(void)cpu_; /* the skipped MRS leaves its destination register undefined */
	check("sigill-el1-register", hits == 1, 0, 0);
	hits = 0; __asm__ volatile("hvc #0");
	check("sigill-hvc", hits == 1, 0, 0);
	hits = 0; __asm__ volatile("smc #0");
	check("sigill-smc", hits == 1, 0, 0);
	/* 9. a frame that asks for EL1 is refused: SIGSEGV kills the child */
	i64 c = fork();
	if (c == 0) {
		sigact(SIGSEGV, 0, 0, 0, 0); /* SIG_DFL: the refused frame's SIGSEGV must kill */
		sigact(SIGUSR1, h_badframe, SA_SIGINFO, 0, 1);
		tgkill(getpid(), gettid(), SIGUSR1);
		os("T badframe-survived FAIL\n");
		exit_group(0);
	}
	int st = 0;
	wait4(c, &st, 0);
	check("sigreturn-el1-pstate-refused", WIFSIGNALED(st) && WTERMSIG(st) == SIGSEGV, "status", st);
	/* 10. default action terminates; ignored signal does nothing */
	c = fork();
	if (c == 0) { for (;;) msleep(1000); }
	sys2(SYS_kill, c, SIGTERM);
	wait4(c, &st, 0);
	check("sigterm-default-kills", WIFSIGNALED(st) && WTERMSIG(st) == SIGTERM, "status", st);
	sigact(SIGTERM, (void *)1, 0, 0, 0); /* SIG_IGN */
	sys2(SYS_kill, me, SIGTERM);
	check("sig-ign", 1, 0, 0);
	/* 11. SIGCHLD handler gets CLD_EXITED, the child pid and status */
	sigact(SIGCHLD, h_info, SA_SIGINFO, 0, 1);
	hits = 0;
	c = fork();
	if (c == 0) exit_group(5);
	wait4(c, &st, 0);
	check("sigchld-info", hits == 1 && last_code == 1 && last_pid == c, "code", last_code);
	sigact(SIGCHLD, 0, 0, 0, 0);
	/* 12. nanosleep interrupted by a handled signal: EINTR */
	sigact(SIGUSR2, h_noop, SA_RESTART, 0, 1);
	c = fork();
	if (c == 0) { msleep(50); sys2(SYS_kill, sys0(SYS_getppid), SIGUSR2); exit_group(0); }
	struct kts t = { 5, 0 }, rem = { 0, 0 };
	i64 r = sys2(SYS_nanosleep, &t, &rem);
	wait4(c, &st, 0);
	check("nanosleep-eintr", r == -EINTR && rem.sec < 5 && (rem.sec > 0 || rem.nsec > 0), "ret", r);
	/* 13. real-time signals queue: three instances, three deliveries */
	sigact(40, h_noop, 0, 0, 1);
	sigmask_set(0, SIGBIT(40), &old);
	tgkill(me, gettid(), 40); tgkill(me, gettid(), 40); sys2(SYS_kill, me, 40);
	hits = 0;
	sigmask_set(2, old, 0);
	check("rt-signals-queued", hits == 3, "deliveries", hits);
	/* 14. job control: stop, report with WUNTRACED, continue, WCONTINUED */
	c = fork();
	if (c == 0) { for (;;) msleep(1000); }
	sys2(SYS_kill, c, SIGSTOP);
	i64 w = wait4(c, &st, 2 /* WUNTRACED */);
	check("sigstop-wuntraced", w == c && (st & 0xff) == 0x7f && ((st >> 8) & 0xff) == SIGSTOP, "status", st);
	sys2(SYS_kill, c, SIGCONT);
	w = wait4(c, &st, 8 /* WCONTINUED */);
	check("sigcont-wcontinued", w == c && st == 0xffff, "status", st);
	sys2(SYS_kill, c, SIGKILL);
	wait4(c, &st, 0);
	check("sigkill-after-continue", WTERMSIG(st) == SIGKILL, "status", st);
	os("SIG DONE fails="); od(fails); oc('\n');
	return fails ? 1 : 0;
}
