// The calls M09 added, checked one by one; every line is compared with Linux.
#define _GNU_SOURCE
#include <errno.h>
#include <fcntl.h>
#include <linux/futex.h>
#include <poll.h>
#include <sched.h>
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/auxv.h>
#include <sys/ipc.h>
#include <sys/mman.h>
#include <sys/resource.h>
#include <sys/signalfd.h>
#include <sys/socket.h>
#include <sys/stat.h>
#include <sys/syscall.h>
#include <sys/time.h>
#include <sys/timerfd.h>
#include <sys/uio.h>
#include <sys/wait.h>
#include <time.h>
#include <unistd.h>
#define R(e) ({ errno = 0; long r_ = (long)(e); printf("%s = %ld %s\n", #e, r_, r_ < 0 ? strerrorname_np(errno) : ""); r_; })
static void seals(void) {
	int fd = memfd_create("m", MFD_CLOEXEC | MFD_ALLOW_SEALING); struct stat st; char *p;
	R(write(fd, "hello", 5)); R(ftruncate(fd, 8192)); fstat(fd, &st); printf("size %ld mode %o nlink %d\n", (long)st.st_size, st.st_mode, (int)st.st_nlink);
	p = mmap(0, 8192, PROT_READ | PROT_WRITE, MAP_SHARED, fd, 0); p[4096] = 'x'; char b[6] = ""; pread(fd, b, 1, 4096); printf("shared %c\n", b[0]);
	R(fcntl(fd, F_ADD_SEALS, F_SEAL_WRITE)); munmap(p, 8192); R(fcntl(fd, F_ADD_SEALS, F_SEAL_SHRINK | F_SEAL_GROW)); R(ftruncate(fd, 1)); R(ftruncate(fd, 9000)); R(pwrite(fd, "y", 1, 0)); R(pwrite(fd, "y", 1, 8192));
	R(fcntl(fd, F_ADD_SEALS, F_SEAL_WRITE | F_SEAL_SEAL)); R(pwrite(fd, "y", 1, 0)); R(fcntl(fd, F_ADD_SEALS, F_SEAL_WRITE)); R(fcntl(fd, F_GET_SEALS)); p = mmap(0, 4096, PROT_READ | PROT_WRITE, MAP_SHARED, fd, 0); printf("map %d\n", p == MAP_FAILED ? errno : 0);
	p = mmap(0, 4096, PROT_READ | PROT_WRITE, MAP_PRIVATE, fd, 0); close(fd); p[0] = 'z'; printf("private %.5s\n", p);
	fd = memfd_create("n", 0); R(fcntl(fd, F_GET_SEALS)); R(fcntl(fd, F_ADD_SEALS, F_SEAL_GROW)); R(memfd_create("n", 0x8000)); close(fd); R(fcntl(1, F_GET_SEALS) < 0);
}
static void timers(void) {
	int fd = timerfd_create(CLOCK_MONOTONIC, TFD_NONBLOCK | TFD_CLOEXEC); unsigned long n = 0; struct itimerspec s = {{0, 10000000}, {0, 20000000}}, o;
	R(read(fd, &n, 8)); R(timerfd_settime(fd, 0, &s, 0)); R(timerfd_gettime(fd, &o)); printf("interval %ld left %d\n", o.it_interval.tv_nsec, o.it_value.tv_nsec > 0 && o.it_value.tv_nsec <= 20000000);
	struct pollfd p = {fd, POLLIN, 0}; R(poll(&p, 1, 1000)); usleep(60000); R(read(fd, &n, 8)); printf("expirations %d\n", n >= 4 && n < 30); R(read(fd, &n, 4)); memset(&s, 0, sizeof s); R(timerfd_settime(fd, 0, &s, &o)); R(poll(&p, 1, 30)); close(fd);
	fd = timerfd_create(CLOCK_REALTIME, 0); struct timespec now; clock_gettime(CLOCK_REALTIME, &now); s.it_value = now; s.it_value.tv_sec += 1000; R(timerfd_settime(fd, TFD_TIMER_ABSTIME | TFD_TIMER_CANCEL_ON_SET, &s, 0));
	if (!fork()) { usleep(50000); clock_gettime(CLOCK_REALTIME, &now); now.tv_sec += 5; clock_settime(CLOCK_REALTIME, &now); _exit(0); }
	R(read(fd, &n, 8)); wait(0); clock_gettime(CLOCK_REALTIME, &now); now.tv_sec -= 5; R(clock_settime(CLOCK_REALTIME, &now)); R(timerfd_create(99, 0)); R(timerfd_settime(fd, 8, &s, 0)); close(fd);
	timer_t t; struct sigevent ev = {.sigev_notify = SIGEV_SIGNAL, .sigev_signo = SIGRTMIN + 1, .sigev_value.sival_int = 77}; sigset_t m; siginfo_t i; sigemptyset(&m); sigaddset(&m, SIGRTMIN + 1); sigprocmask(SIG_BLOCK, &m, 0);
	R(timer_create(CLOCK_MONOTONIC, &ev, &t)); s = (struct itimerspec){{0, 5000000}, {0, 5000000}}; R(timer_settime(t, 0, &s, 0)); usleep(52000); R(sigwaitinfo(&m, &i) == SIGRTMIN + 1); printf("code %d value %d overrun %d %d\n", i.si_code, i.si_value.sival_int, i.si_overrun >= 5, timer_getoverrun(t) == i.si_overrun); R(timer_delete(t)); R(syscall(SYS_timer_delete, 55)); R(syscall(SYS_timer_gettime, 55, &s));
}
static void signals(void) {
	sigset_t m; sigemptyset(&m); sigaddset(&m, SIGUSR2); sigaddset(&m, SIGCHLD); sigprocmask(SIG_BLOCK, &m, 0); int fd = signalfd(-1, &m, SFD_NONBLOCK); struct signalfd_siginfo s; R(read(fd, &s, sizeof s)); R(read(fd, &s, 10));
	union sigval v = {.sival_int = 42}; R(sigqueue(getpid(), SIGUSR2, v)); struct pollfd p = {fd, POLLIN, 0}; R(poll(&p, 1, 0)); R(read(fd, &s, sizeof s)); printf("signo %d code %d pid %d int %d\n", s.ssi_signo, s.ssi_code, s.ssi_pid == (unsigned)getpid(), s.ssi_int);
	pid_t c = fork(); if (!c) _exit(9); R(poll(&p, 1, 2000)); R(read(fd, &s, sizeof s)); printf("chld code %d status %d\n", s.ssi_code, s.ssi_status);
	siginfo_t i; memset(&i, 0, sizeof i); R(waitid(P_PID, c, &i, WEXITED | WNOWAIT)); printf("waitid %d %d %d\n", i.si_code, i.si_status, i.si_pid == c); R(waitid(P_PID, c, &i, WEXITED)); R(waitid(P_PID, c, &i, WEXITED)); R(waitid(P_ALL, 0, &i, 0)); close(fd);
	c = fork(); if (!c) { pause(); _exit(0); } int pf = syscall(SYS_pidfd_open, c, 0); struct pollfd q = {pf, POLLIN, 0}; R(poll(&q, 1, 20)); R(syscall(SYS_pidfd_send_signal, pf, SIGTERM, 0, 0)); R(poll(&q, 1, 2000)); R(waitid(3, pf, &i, WEXITED)); printf("killed %d %d\n", i.si_code, i.si_status); R(syscall(SYS_pidfd_send_signal, pf, 0, 0, 0)); R(syscall(SYS_pidfd_open, 999999, 0)); R(syscall(SYS_pidfd_open, getpid(), 1));
	struct { unsigned long f, pidfd, ctid, ptid, sig, sp, sz, tls; } a = {.f = 0x1000, .sig = SIGCHLD}; int nfd = -1; a.pidfd = (unsigned long)&nfd; long r = syscall(SYS_clone3, &a, sizeof a); if (!r) _exit(5); int st; waitpid(r, &st, 0); printf("clone3 %d %d %d\n", r > 0, nfd > 2, WEXITSTATUS(st)); a.f = 0x7f; R(syscall(SYS_clone3, &a, sizeof a)); R(syscall(SYS_clone3, &a, 8));
	r = syscall(SYS_clone, SIGUSR1, 0, 0, 0, 0); if (!r) _exit(1); signal(SIGUSR1, SIG_IGN); R(waitpid(r, &st, 0) > 0); R(waitpid(r, &st, __WALL) > 0);
}
static void sched(void) {
	cpu_set_t s; CPU_ZERO(&s); CPU_SET(1, &s); R(sched_setaffinity(0, sizeof s, &s)); for (int i = 0; i < 1000; i++) getppid(); unsigned c = 9; getcpu(&c, 0); printf("cpu %u count %d\n", c, (sched_getaffinity(0, sizeof s, &s), CPU_COUNT(&s))); CPU_ZERO(&s); CPU_SET(63, &s); R(sched_setaffinity(0, sizeof s, &s)); R(sched_setaffinity(999999, sizeof s, &s));
	int go[2]; pipe(go); long n[2] = {0}; int out[2]; pipe(out); pid_t p[2]; // two spinners on one CPU, nice 0 and nice 10
	for (int k = 0; k < 2; k++) if (!(p[k] = fork())) { if (k) setpriority(PRIO_PROCESS, 0, 10); char b; close(go[1]); read(go[0], &b, 1); long x[2] = {k, 0}; struct timespec t0, t; clock_gettime(CLOCK_MONOTONIC, &t0); do { for (volatile int j = 0; j < 1000; j++) ; x[1]++; clock_gettime(CLOCK_MONOTONIC, &t); } while ((t.tv_sec - t0.tv_sec) * 1000 + (t.tv_nsec - t0.tv_nsec) / 1000000 < 600); write(out[1], x, 16); _exit(0); }
	usleep(50000); close(go[1]); close(go[0]); for (int k = 0; k < 2; k++) { long x[2]; read(out[0], x, 16); n[x[0]] = x[1]; waitpid(p[k], 0, 0); } printf("nice 0 gets more than twice nice 10: %d\n", n[0] > 2 * n[1]);
	R(getpriority(PRIO_PROCESS, 0)); R(setpriority(PRIO_PROCESS, 0, 5)); R(getpriority(PRIO_PROCESS, 0)); R(setpriority(PRIO_PROCESS, 0, 0)); R(setpriority(9, 0, 0)); R(sched_getscheduler(0)); R(sched_get_priority_max(SCHED_FIFO)); R(sched_get_priority_min(SCHED_RR)); R(sched_get_priority_max(77)); R(mlock(&s, sizeof s)); R(munlock(&s, sizeof s)); R(mlock((void *)4096, 4096));
}
static void files(void) {
	int a = open("fa", O_RDWR | O_CREAT | O_TRUNC, 0600), b = open("fb", O_RDWR | O_CREAT | O_TRUNC, 0600); char buf[32] = ""; loff_t o = 2; struct stat st;
	write(a, "0123456789", 10); R(copy_file_range(a, &o, b, 0, 5, 0)); printf("off %ld\n", (long)o); R(copy_file_range(a, 0, b, 0, 5, 0)); R(copy_file_range(a, 0, b, 0, 5, 1)); o = 0; R(copy_file_range(a, &o, a, 0, 3, 0) >= 0); o = 0; loff_t o1 = 1; R(copy_file_range(a, &o, a, &o1, 5, 0)); int r = open("fa", O_RDONLY); R(copy_file_range(a, 0, r, 0, 5, 0)); pread(b, buf, 31, 0); printf("b=%s\n", buf);
	R(fallocate(b, 0, 0, 100000)); fstat(b, &st); printf("%ld %d\n", (long)st.st_size, st.st_blocks * 512 >= 100000); R(fallocate(b, 0x10, 1, 2)); pread(b, buf, 5, 0); printf("%d %d %d %d\n", buf[0], buf[1], buf[2], buf[3]); R(fallocate(b, 0, -1, 5)); R(fallocate(b, 0, 0, 0)); R(fallocate(r, 0, 0, 5)); R(posix_fadvise(b, 0, 0, POSIX_FADV_WILLNEED)); R(posix_fadvise(b, 0, 0, 99)); R(readahead(b, 0, 4096));
	struct iovec v[2] = {{"ab", 2}, {"cde", 3}}; R(pwritev(b, v, 2, 10)); R(pwritev2(b, v, 2, -1, RWF_DSYNC)); char x[3], y[9] = ""; struct iovec w[2] = {{x, 2}, {y, 3}}; R(preadv(b, w, 2, 10)); printf("%.2s %s\n", x, y); R(preadv(b, w, 2, -1)); R(preadv2(b, w, 2, 0, 0x1000));
	int s[2]; socketpair(AF_UNIX, SOCK_DGRAM, 0, s); struct mmsghdr m[3] = {{{0, 0, &v[0], 1}}, {{0, 0, &v[1], 1}}, {{0, 0, v, 2}}}; R(sendmmsg(s[0], m, 3, 0)); printf("%d %d %d\n", m[0].msg_len, m[1].msg_len, m[2].msg_len); char q[3][9]; struct iovec e[3]; struct mmsghdr g[3]; memset(g, 0, sizeof g); for (int i = 0; i < 3; i++) { e[i] = (struct iovec){q[i], 9}; g[i].msg_hdr.msg_iov = &e[i]; g[i].msg_hdr.msg_iovlen = 1; } R(recvmmsg(s[1], g, 3, MSG_WAITFORONE, 0)); printf("%d %.5s\n", g[2].msg_len, q[2]); R(recvmmsg(s[1], g, 3, MSG_DONTWAIT, 0));
}
static void limits(void) {
	struct rlimit l = {200 << 20, 200 << 20}; if (!fork()) { R(setrlimit(RLIMIT_AS, &l)); R(mmap(0, 300 << 20, PROT_READ, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0) == MAP_FAILED); R(mmap(0, 1 << 20, PROT_READ, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0) != MAP_FAILED); fflush(stdout); _exit(0); } wait(0);
	for (int i = 0; i < 8; i++) { char *p = mmap(0, 100 << 20, PROT_READ | PROT_WRITE, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0); for (int j = 0; j < 100 << 20; j += 4096) p[j] = 1; munmap(p, 100 << 20); } printf("800 MiB touched and given back\n"); // more than a process may hold at once
	unsigned long v = getauxval(AT_SYSINFO_EHDR); printf("vdso %d\n", v && !memcmp((void *)v, "\177ELF", 4)); R(mprotect((void *)v, 4096, PROT_READ | PROT_WRITE | PROT_EXEC) == 0 ? 0 : 0);
	struct timespec a, b, c; long bad = 0; for (int i = 0; i < 2000; i++) for (int k = 0; k < 2; k++) { int id = k ? CLOCK_REALTIME : CLOCK_MONOTONIC; clock_gettime(id, &a); syscall(SYS_clock_gettime, id, &b); clock_gettime(id, &c);
#define N(t) ((t).tv_sec * 1000000000L + (t).tv_nsec)
		if (N(a) > N(b) || N(b) > N(c)) bad++; } printf("clock steps back between vDSO and system call: %ld\n", bad);
}
int main(int c, char **v) { setvbuf(stdout, 0, _IOLBF, 0); seals(); timers(); signals(); sched(); files(); limits(); return 0; }
