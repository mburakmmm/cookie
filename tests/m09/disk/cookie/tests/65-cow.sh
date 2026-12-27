# Copy-on-write: what one process writes after fork, another must never see;
# private file mappings keep their own writes; every way the kernel writes to
# a page counts as a write.
cat > cow.c <<'C'
#define _GNU_SOURCE
#include <errno.h>
#include <fcntl.h>
#include <pthread.h>
#include <setjmp.h>
#include <signal.h>
#include <stdatomic.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mman.h>
#include <sys/syscall.h>
#include <sys/wait.h>
#include <linux/futex.h>
#include <unistd.h>

#define PG 4096
#define N 512
static int bad;
static void ok(const char *n, int c) { printf("%s %s\n", c ? "ok  " : "FAIL", n); fflush(stdout); if (!c) bad++; }
static int child(int (*f)(void *), void *a) {
	pid_t p = fork();
	if (!p) _exit(f(a));
	int s; waitpid(p, &s, 0);
	return WIFEXITED(s) ? WEXITSTATUS(s) : 100 + WTERMSIG(s);
}
static void fill(unsigned *m, unsigned v) { for (int i = 0; i < N; i++) m[i * 1024] = v + i, m[i * 1024 + 1023] = ~(v + i); }
static int is(unsigned *m, unsigned v) {
	for (int i = 0; i < N; i++) if (m[i * 1024] != v + i || m[i * 1024 + 1023] != ~(v + i)) return 0;
	return 1;
}
static void *anon(size_t n) { return mmap(0, n, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0); }

static int c_write(void *m) { if (!is(m, 1000)) return 1; fill(m, 9000); return !is(m, 9000); }
/* a chain: every generation writes and checks after its own child is gone */
static int c_chain(void *m) {
	static int depth;
	unsigned v = 1000 + depth * 1000;
	if (!is(m, v)) return 1;
	fill(m, v + 1000); depth++;
	if (depth < 8 && child(c_chain, m)) return 2;
	return !is(m, v + 1000);
}
/* the kernel writes: read, pipe, futex wake-op, clock_gettime, wait status */
static int c_kernel(void *p) {
	char *m = p; int fd[2];
	if (pipe(fd) || write(fd[1], "kernelwrite", 11) != 11) return 1;
	if (read(fd[0], m + PG - 5, 11) != 11 || memcmp(m + PG - 5, "kernelwrite", 11)) return 2;
	struct timespec *t = (void *)(m + 3 * PG); t->tv_sec = 0;
	if (syscall(SYS_clock_gettime, CLOCK_REALTIME, t) || !t->tv_sec) return 3;
	unsigned *w = (void *)(m + 5 * PG), old = *w;
	if (syscall(SYS_futex, m, FUTEX_WAKE_OP, 1, 1, w, FUTEX_OP(FUTEX_OP_ADD, 7, FUTEX_OP_CMP_EQ, 0)) < 0) return 4;
	return *w != old + 7 ? 5 : 0;
}
static sigjmp_buf jb; static volatile sig_atomic_t code;
static void segv(int s, siginfo_t *i, void *c) { code = i->si_code; siglongjmp(jb, 1); }
static int faults(volatile char *a, int w) { if (sigsetjmp(jb, 1)) return code; if (w) *a = 1; else (void)*a; return 0; }

/* writers in several threads while the process forks: each child sees, in
 * every page, a pair of equal counters (they change under a lock) */
static unsigned *shared_pages; static atomic_int stop; static pthread_mutex_t mu = PTHREAD_MUTEX_INITIALIZER;
static void *writer(void *a) {
	unsigned i = (unsigned)(long)a;
	while (!stop) {
		pthread_mutex_lock(&mu);
		for (int k = 0; k < 16; k++) { unsigned *q = shared_pages + (i = (i * 5 + 1) % N) * 1024; q[0]++; q[1023]++; }
		pthread_mutex_unlock(&mu);
	}
	return 0;
}
static int c_pairs(void *m) {
	unsigned *q = m;
	for (int r = 0; r < 3; r++) for (int i = 0; i < N; i++) {
		if (q[i * 1024] != q[i * 1024 + 1023]) return 1;
		q[i * 1024] += r; q[i * 1024 + 1023] += r;
	}
	return 0;
}

int main(void) {
	unsigned *m = anon(N * PG);
	fill(m, 1000);
	ok("child writes, parent keeps", child(c_write, m) == 0 && is(m, 1000));
	pid_t p[4]; int go[2]; pipe(go);
	for (int i = 0; i < 4; i++) if (!(p[i] = fork())) {
		char b; read(go[0], &b, 1); /* the parent has written by now */
		int r = !is(m, 1000); fill(m, 5000 + i); usleep(1000); _exit(r || !is(m, 5000 + i));
	}
	fill(m, 2000); write(go[1], "....", 4);
	int all = 0, s; for (int i = 0; i < 4; i++) { waitpid(p[i], &s, 0); all |= s; }
	ok("parent writes, four children keep", !all && is(m, 2000));
	fill(m, 1000);
	ok("chain of eight generations", child(c_chain, m) == 0 && is(m, 1000));
	char *k = anon(8 * PG); memset(k, 0, 8 * PG);
	ok("kernel writes to shared pages", child(c_kernel, k) == 0);
	int z = 0; for (int i = 0; i < 8 * PG; i++) z |= k[i];
	ok("... and the parent does not see them", !z);

	struct sigaction sa = {.sa_sigaction = segv, .sa_flags = SA_SIGINFO}; sigaction(SIGSEGV, &sa, 0);
	pid_t q = fork(); if (!q) { pause(); _exit(0); }
	mprotect(m, PG, PROT_READ);
	ok("read-only page of a shared frame", faults((void *)m, 1) == SEGV_ACCERR && faults((void *)m, 0) == 0);
	mprotect(m, PG, PROT_READ | PROT_WRITE);
	ok("... writable again", faults((void *)m, 1) == 0 && faults((void *)(m + 1024), 1) == 0);
	mprotect(m, PG, PROT_NONE);
	ok("PROT_NONE after use", faults((void *)m, 0) == SEGV_ACCERR && faults((void *)m, 1) == SEGV_ACCERR);
	int fd0 = open("/dev/null", O_WRONLY), fdp[2]; pipe(fdp);
	ok("... EFAULT for the kernel too", write(fdp[1], m, 1) == -1 && errno == EFAULT);
	mprotect(m, PG, PROT_READ | PROT_WRITE);
	ok("... and the data is still there", m[1023] == ~1000u);
	kill(q, SIGKILL); waitpid(q, &s, 0); close(fd0);

	int fd = open("f", O_RDWR | O_CREAT | O_TRUNC, 0600);
	char b[PG]; for (int i = 0; i < 20; i++) { memset(b, 'a' + i, PG); write(fd, b, PG); } write(fd, "tail", 4);
	char *f = mmap(0, 21 * PG, PROT_READ | PROT_WRITE, MAP_PRIVATE, fd, 0), *g = mmap(0, 21 * PG, PROT_READ, MAP_PRIVATE, fd, 0);
	int r = f[0] == 'a' && f[19 * PG] == 't' && g[19 * PG] == 't' && f[20 * PG + 4] == 0;
	f[0] = 'X'; f[19 * PG + 7] = 'Y'; f[20 * PG + 100] = 'Z'; read(fdp[0], b, 0);
	pread(fd, b, PG, 0); r &= b[0] == 'a' && g[0] == 'a'; pread(fd, b, PG, 19 * PG); r &= b[7] == 't' && g[19 * PG + 7] == 't' && g[20 * PG + 100] == 0;
	ok("private file mapping: writes stay in it", r && f[0] == 'X' && f[19 * PG + 7] == 'Y');
	pwrite(fd, "W", 1, 0); pread(fd, b, 1, 0);
	ok("... and the file's do not replace them", f[0] == 'X' && b[0] == 'W');
	ok("pread into a mapping of the same file", pread(fd, f + 2 * PG, PG, 3 * PG) == PG && f[2 * PG] == 'd' && g[2 * PG] == 'c' && pread(fd, b, 1, 2 * PG) == 1 && b[0] == 'c');
	char *mv = mremap(f, 21 * PG, 40 * PG, MREMAP_MAYMOVE);
	char *no = anon(3 * PG); no[0] = 'p'; no[2 * PG] = 'q'; mprotect(no, 3 * PG, PROT_NONE);
	no = mremap(no, 3 * PG, 600 * PG, MREMAP_MAYMOVE);
	ok("mremap of PROT_NONE pages", no != MAP_FAILED && faults(no, 0) == SEGV_ACCERR && !mprotect(no, 600 * PG, PROT_READ) && no[0] == 'p' && no[PG] == 0 && no[2 * PG] == 'q');
	ok("mremap keeps both", mv[0] == 'X' && mv[2 * PG] == 'd' && mv[4 * PG] == 'e' && mv[19 * PG + 7] == 'Y');
	char *h = mmap(0, 19 * PG, PROT_READ, MAP_PRIVATE, fd, 0);
	h = mremap(h + 5 * PG, 14 * PG, 30 * PG, MREMAP_MAYMOVE | MREMAP_FIXED, anon(30 * PG));
	ok("mremap from the middle of a file mapping", h != MAP_FAILED && h[0] == 'f' && h[13 * PG] == 's');
	unlink("f"); close(fd);
	ok("own pages outlive the file", mv[0] == 'X' && mv[2 * PG] == 'd');

	shared_pages = m; memset(m, 0, N * PG);
	pthread_t t[3]; for (long i = 0; i < 3; i++) pthread_create(&t[i], 0, writer, (void *)(i * 100));
	r = 0;
	for (int i = 0; i < 150; i++) { pthread_mutex_lock(&mu); pid_t c = fork(); if (!c) _exit(c_pairs(m)); pthread_mutex_unlock(&mu); waitpid(c, &s, 0); r |= s; }
	stop = 1; for (int i = 0; i < 3; i++) pthread_join(t[i], 0);
	ok("150 forks under three writing threads", !r && c_pairs(m) == 0);
	return bad != 0;
}
C
gcc -O1 -pthread -w -o cow cow.c && ./cow; echo "exit=$?"
# The kernel's copies to and from programs stop at the exact byte, whatever
# the alignment: the buffer ends at a page that is not there.
python3 - <<'P'
import ctypes, mmap, os
c = ctypes.CDLL(None, use_errno=True)
c.mmap.restype = ctypes.c_void_p; c.mmap.argtypes = [ctypes.c_void_p, ctypes.c_size_t] + [ctypes.c_int] * 3 + [ctypes.c_long]
c.munmap.argtypes = [ctypes.c_void_p, ctypes.c_size_t]
for f in (c.pread, c.pwrite): f.argtypes = [ctypes.c_int, ctypes.c_void_p, ctypes.c_size_t, ctypes.c_long]; f.restype = ctypes.c_ssize_t
m = c.mmap(None, 3 * 4096, 3, 0x22, -1, 0); c.munmap(m + 2 * 4096, 4096); end = m + 2 * 4096
data = os.urandom(6000); fd = os.open("d", os.O_RDWR | os.O_CREAT); os.write(fd, data); bad = 0
for n in list(range(0, 140)) + [511, 4095, 4096, 4097, 5000]:
    for shift in range(9):
        a = end - n - shift; ctypes.memset(m, 0, 8192)
        bad += c.pread(fd, a, n, shift) != n or ctypes.string_at(a, n) != data[shift:shift + n] or ctypes.string_at(a + n, shift) != bytes(shift)
        bad += c.pwrite(fd, a, n, 0) != n or os.pread(fd, n, 0) != data[shift:shift + n]
        os.pwrite(fd, data, 0)
print("aligned and unaligned copies up to the last byte: bad =", bad)
r = [c.pread(fd, end - n, n + 1, 0) for n in (0, 1, 7, 8, 9, 63, 64, 65, 200)]
print("one byte too many:", [x if x >= 0 else -1 for x in r][:1], all(-1 <= x <= 200 for x in r))
P
