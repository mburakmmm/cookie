/* Cookie M03 user test library: freestanding Linux, arm64 and x86-64 (no libc). The same
 * static ELFs run unmodified on Linux for differential testing. */
#ifndef COOKIE_SYS_H
#define COOKIE_SYS_H
typedef unsigned long u64;
typedef long i64;
typedef unsigned int u32;
typedef unsigned char u8;

#ifdef __x86_64__
#define MACHINE "x86_64"
#define SYS_getcwd 79
#define SYS_dup 32
#define SYS_dup3 292
#define SYS_fcntl 72
#define SYS_ioctl 16
#define SYS_openat 257
#define SYS_close 3
#define SYS_read 0
#define SYS_write 1
#define SYS_writev 20
#define SYS_exit 60
#define SYS_exit_group 231
#define SYS_set_tid_address 218
#define SYS_futex 202
#define SYS_nanosleep 35
#define SYS_clock_gettime 228
#define SYS_sched_yield 24
#define SYS_kill 62
#define SYS_tkill 200
#define SYS_tgkill 234
#define SYS_sigaltstack 131
#define SYS_rt_sigaction 13
#define SYS_rt_sigprocmask 14
#define SYS_rt_sigreturn 15
#define SYS_setgid 106
#define SYS_setuid 105
#define SYS_uname 63
#define SYS_getpid 39
#define SYS_getppid 110
#define SYS_getuid 102
#define SYS_geteuid 107
#define SYS_getgid 104
#define SYS_getegid 108
#define SYS_gettid 186
#define SYS_brk 12
#define SYS_munmap 11
#define SYS_clone 56
#define SYS_execve 59
#define SYS_mmap 9
#define SYS_mprotect 10
#define SYS_madvise 28
#define SYS_wait4 61
#define SYS_getrandom 318
#define SYS_sched_getaffinity 204
#define SYS_reboot 169
#define SYS_prlimit64 302
#define SYS_arch_prctl 158

static inline i64 sys6(i64 n, i64 a, i64 b, i64 c, i64 d, i64 e, i64 f) {
	register i64 r10 __asm__("r10") = d;
	register i64 r8 __asm__("r8") = e;
	register i64 r9 __asm__("r9") = f;
	__asm__ volatile("syscall" : "+a"(n) : "D"(a), "S"(b), "d"(c), "r"(r10), "r"(r8), "r"(r9) : "rcx", "r11", "memory");
	return n;
}
#else
#define MACHINE "aarch64"
#define SYS_getcwd 17
#define SYS_dup 23
#define SYS_dup3 24
#define SYS_fcntl 25
#define SYS_ioctl 29
#define SYS_openat 56
#define SYS_close 57
#define SYS_read 63
#define SYS_write 64
#define SYS_writev 66
#define SYS_exit 93
#define SYS_exit_group 94
#define SYS_set_tid_address 96
#define SYS_futex 98
#define SYS_nanosleep 101
#define SYS_clock_gettime 113
#define SYS_sched_yield 124
#define SYS_kill 129
#define SYS_tkill 130
#define SYS_tgkill 131
#define SYS_sigaltstack 132
#define SYS_rt_sigaction 134
#define SYS_rt_sigprocmask 135
#define SYS_rt_sigreturn 139
#define SYS_setgid 144
#define SYS_setuid 146
#define SYS_uname 160
#define SYS_getpid 172
#define SYS_getppid 173
#define SYS_getuid 174
#define SYS_geteuid 175
#define SYS_getgid 176
#define SYS_getegid 177
#define SYS_gettid 178
#define SYS_brk 214
#define SYS_munmap 215
#define SYS_clone 220
#define SYS_execve 221
#define SYS_mmap 222
#define SYS_mprotect 226
#define SYS_madvise 233
#define SYS_wait4 260
#define SYS_getrandom 278
#define SYS_sched_getaffinity 123
#define SYS_reboot 142
#define SYS_prlimit64 261

static inline i64 sys6(i64 n, i64 a, i64 b, i64 c, i64 d, i64 e, i64 f) {
	register i64 x8 __asm__("x8") = n;
	register i64 x0 __asm__("x0") = a;
	register i64 x1 __asm__("x1") = b;
	register i64 x2 __asm__("x2") = c;
	register i64 x3 __asm__("x3") = d;
	register i64 x4 __asm__("x4") = e;
	register i64 x5 __asm__("x5") = f;
	__asm__ volatile("svc #0" : "+r"(x0) : "r"(x8), "r"(x1), "r"(x2), "r"(x3), "r"(x4), "r"(x5) : "memory");
	return x0;
}
#endif
#define sys0(n) sys6(n, 0, 0, 0, 0, 0, 0)
#define sys1(n, a) sys6(n, (i64)(a), 0, 0, 0, 0, 0)
#define sys2(n, a, b) sys6(n, (i64)(a), (i64)(b), 0, 0, 0, 0)
#define sys3(n, a, b, c) sys6(n, (i64)(a), (i64)(b), (i64)(c), 0, 0, 0)
#define sys4(n, a, b, c, d) sys6(n, (i64)(a), (i64)(b), (i64)(c), (i64)(d), 0, 0)
#define sys5(n, a, b, c, d, e) sys6(n, (i64)(a), (i64)(b), (i64)(c), (i64)(d), (i64)(e), 0)

/* errno values (asm-generic) */
#define EPERM 1
#define ENOENT 2
#define ESRCH 3
#define EINTR 4
#define EBADF 9
#define ECHILD 10
#define EAGAIN 11
#define ENOMEM 12
#define EACCES 13
#define EFAULT 14
#define EEXIST 17
#define EINVAL 22
#define ENOTTY 25
#define ENOSYS 38

/* Output: one write() per line so concurrent processes interleave by line. */
static char obuf[512];
static int olen;
static inline void oflush(void) { if (olen) { sys3(SYS_write, 1, obuf, olen); olen = 0; } }
static inline void oc(char c) { if (olen == sizeof obuf) oflush(); obuf[olen++] = c; if (c == '\n') oflush(); }
static inline void os(const char *s) { while (*s) oc(*s++); }
static inline void od(i64 v) {
	char t[24]; int n = 0; u64 u = v < 0 ? (u64)(-v) : (u64)v;
	if (v < 0) oc('-');
	do { t[n++] = '0' + u % 10; u /= 10; } while (u);
	while (n) oc(t[--n]);
}
static inline void ox(u64 v) { os("0x"); for (int i = 60; i >= 0; i -= 4) oc("0123456789abcdef"[(v >> i) & 15]); }

static int fails;
/* T <name> <PASS|FAIL> [detail]: deterministic lines for the Linux diff. */
static inline void check(const char *name, int ok, const char *detail, i64 v) {
	if (!ok) fails++;
	os("T "); os(name); os(ok ? " PASS" : " FAIL");
	if (detail) { oc(' '); os(detail); oc('='); od(v); }
	oc('\n');
}
static inline __attribute__((noreturn)) void exit_group(int c) { oflush(); sys1(SYS_exit_group, c); for (;;) {} }

static inline int streq(const char *a, const char *b) { while (*a && *a == *b) { a++; b++; } return *a == *b; }
static inline u64 slen(const char *s) { u64 n = 0; while (s[n]) n++; return n; }
static inline void *mset(void *d, int c, u64 n) { u8 *p = d; while (n--) *p++ = (u8)c; return d; }

int main(int argc, char **argv, char **envp, u64 *auxv);

/* Entry: sp -> argc, argv..., NULL, envp..., NULL, auxv pairs. */
#ifdef __x86_64__
__asm__(".text\n.global _start\n_start:\n xor %ebp, %ebp\n mov %rsp, %rdi\n and $-16, %rsp\n call cstart\n");
#else
__asm__(".text\n.global _start\n_start:\n mov x29, #0\n mov x30, #0\n mov x0, sp\n and sp, x0, #~15\n b cstart\n");
#endif
__attribute__((used)) static void cstart(u64 *sp) {
	int argc = (int)sp[0];
	char **argv = (char **)(sp + 1);
	char **envp = argv + argc + 1;
	char **e = envp;
	while (*e) e++;
	exit_group(main(argc, argv, envp, (u64 *)(e + 1)));
}
/* The compiler may emit calls to these for struct copies / zeroing. */
void *memset(void *d, int c, u64 n) { return mset(d, c, n); }
void *memcpy(void *d, const void *s, u64 n) { u8 *a = d; const u8 *b = s; while (n--) *a++ = *b++; return d; }
#endif

/* ---- signals ---- */
#define SIGHUP 1
#define SIGILL 4
#define SIGTRAP 5
#define SIGBUS 7
#define SIGKILL 9
#define SIGUSR1 10
#define SIGSEGV 11
#define SIGUSR2 12
#define SIGTERM 15
#define SIGCHLD 17
#define SIGCONT 18
#define SIGSTOP 19
#define SIGWINCH 28
#define SA_SIGINFO 4
#define SA_ONSTACK 0x08000000
#define SA_RESTART 0x10000000
#define SA_NODEFER 0x40000000
#define SA_RESETHAND 0x80000000
#define SA_RESTORER 0x04000000
struct ksigaction { void *handler; u64 flags; void *restorer; u64 mask; };
typedef struct { int si_signo, si_errno, si_code, _pad; union { void *addr; struct { int pid; u32 uid; int status; } c; } u; char _rest[96]; } ksiginfo;
#ifdef __x86_64__
struct kucontext { u64 flags; void *link; struct { void *sp; int flags; int _p; u64 size; } stack;
	struct { u64 r8, r9, r10, r11, r12, r13, r14, r15, di, si, bp, bx, dx, ax, cx, sp, pc, pstate; unsigned short cs, gs, fs, ss; u64 err, trapno, oldmask, cr2; void *fpstate; u64 _res[8]; } mc; u64 sigmask; };
extern void sig_restorer(void);
__asm__(".text\n.global sig_restorer\nsig_restorer:\n mov $15, %eax\n syscall\n");
#else
struct kucontext { u64 flags; void *link; struct { void *sp; int flags; int _p; u64 size; } stack; u64 sigmask; u8 _unused[120]; u8 _align[8];
	struct { u64 fault_address; u64 regs[31]; u64 sp, pc, pstate; } mc; };
extern void sig_restorer(void);
__asm__(".text\n.global sig_restorer\nsig_restorer:\n mov x8, #139\n svc #0\n");
#endif
static inline i64 sigact(int sig, void *h, u64 flags, u64 mask, int restorer) {
	struct ksigaction a = { h, flags | (restorer ? SA_RESTORER : 0), restorer ? (void *)sig_restorer : 0, mask };
	return sys4(SYS_rt_sigaction, sig, &a, 0, 8);
}
#define SIGBIT(s) (1UL << ((s) - 1))
static inline i64 sigmask_set(int how, u64 set, u64 *old) { return sys4(SYS_rt_sigprocmask, how, &set, old, 8); }
static inline u64 sigmask_get(void) { u64 o = 0; sys4(SYS_rt_sigprocmask, 0, 0, &o, 8); return o; }
static inline i64 getpid(void) { return sys0(SYS_getpid); }
static inline i64 gettid(void) { return sys0(SYS_gettid); }
static inline i64 tgkill(i64 g, i64 t, int s) { return sys3(SYS_tgkill, g, t, s); }

/* ---- processes ---- */
static inline i64 fork(void) { return sys5(SYS_clone, SIGCHLD, 0, 0, 0, 0); }
static inline i64 wait4(i64 pid, int *st, int opt) { return sys4(SYS_wait4, pid, st, opt, 0); }
#define WEXITSTATUS(s) (((s) >> 8) & 0xff)
#define WTERMSIG(s) ((s) & 0x7f)
#define WIFEXITED(s) (WTERMSIG(s) == 0)
#define WIFSIGNALED(s) (((signed char)(((s) & 0x7f) + 1) >> 1) > 0)
struct kts { i64 sec, nsec; };
static inline void msleep(int ms) { struct kts t = { ms / 1000, (ms % 1000) * 1000000L }; sys2(SYS_nanosleep, &t, 0); }

#define PROT_READ 1
#define PROT_WRITE 2
#define PROT_EXEC 4
#define MAP_PRIVATE 2
#define MAP_SHARED 1
#define MAP_FIXED 0x10
#define MAP_ANONYMOUS 0x20
#define MAP_FIXED_NOREPLACE 0x100000
static inline i64 mmap_(u64 a, u64 n, int prot, int fl, int fd, u64 off) { return sys6(SYS_mmap, a, n, prot, fl, fd, off); }
static inline i64 anon(u64 n) { return mmap_(0, n, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0); }
#ifdef __x86_64__
#define KERNEL_VA 0xffffffff81000000UL /* Cookie's kernel text, and about where Linux's is */
#define PHYSMAP_VA 0xffffc00000001000UL
#else
#define KERNEL_VA 0x800000011000UL /* Cookie's kernel text; unmapped user VA on Linux */
#define PHYSMAP_VA 0xffff000000001000UL
#endif
