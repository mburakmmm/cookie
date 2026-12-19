/* File mappings and runtime errors (M05): MAP_PRIVATE contents, zero fill
 * past EOF, SIGBUS beyond the last page, private writes not reaching the
 * file, refused kinds, and /proc privacy for an unprivileged user. */
#include <errno.h>
#include <fcntl.h>
#include <setjmp.h>
#include <signal.h>
#include <stdio.h>
#include <string.h>
#include <sys/mman.h>
#include <sys/wait.h>
#include <unistd.h>
static int fails;
#define T(n, c) do { int ok_ = (c); if (!ok_) fails++; printf("T %s %s\n", n, ok_ ? "PASS" : "FAIL"); } while (0)
static sigjmp_buf jb;
static volatile int bus_code;
static void on_bus(int s, siginfo_t *si, void *u) { (void)s; (void)u; bus_code = si->si_code; siglongjmp(jb, 1); }
int main(void) {
	int fd = open("/tmp/fmap.dat", O_CREAT | O_TRUNC | O_RDWR, 0644);
	char buf[6000];
	for (int i = 0; i < 6000; i++) buf[i] = 'a' + i % 26;
	write(fd, buf, sizeof buf);
	char *m = mmap(0, 3 * 4096, PROT_READ | PROT_WRITE, MAP_PRIVATE, fd, 0);
	T("mmap-file-private", m != MAP_FAILED);
	T("contents", m[0] == 'a' && m[5999] == buf[5999] && m[4096] == buf[4096]);
	T("zero-past-eof", m[6000] == 0 && m[8191] == 0);
	m[10] = '#';
	char c; pread(fd, &c, 1, 10);
	T("private-write-not-in-file", c == buf[10]);
	struct sigaction sa; memset(&sa, 0, sizeof sa); sa.sa_sigaction = on_bus; sa.sa_flags = SA_SIGINFO;
	sigaction(SIGBUS, &sa, 0);
	if (sigsetjmp(jb, 1) == 0) { volatile char x = m[8192]; (void)x; T("sigbus-beyond-eof", 0); }
	else T("sigbus-beyond-eof", bus_code == BUS_ADRERR);
	char *o = mmap(0, 4096, PROT_READ, MAP_PRIVATE, fd, 4096);
	T("mmap-offset", o != MAP_FAILED && o[0] == buf[4096]);
	errno = 0; T("mmap-unaligned-offset-einval", mmap(0, 4096, PROT_READ, MAP_PRIVATE, fd, 100) == MAP_FAILED && errno == EINVAL);
	int wo = open("/tmp/fmap.dat", O_WRONLY);
	errno = 0; T("mmap-wronly-eacces", mmap(0, 4096, PROT_READ, MAP_PRIVATE, wo, 0) == MAP_FAILED && errno == EACCES);
	int dfd = open("/tmp", O_RDONLY);
	errno = 0; T("mmap-dir-enodev", mmap(0, 4096, PROT_READ, MAP_PRIVATE, dfd, 0) == MAP_FAILED && errno == ENODEV);
	pid_t ch = fork();
	if (ch == 0) {
		T("fork-keeps-file-mapping", m[1] == 'b' && m[10] == '#');
		_exit(fails);
	}
	int st; waitpid(ch, &st, 0);
	fflush(stdout);
	ch = fork();
	if (ch == 0) {
		setgid(1000); setuid(1000);
		errno = 0; T("proc-environ-other-eacces", open("/proc/1/environ", O_RDONLY) == -1 && errno == EACCES);
		errno = 0; T("proc-fd-dir-other-eacces", open("/proc/1/fd", O_RDONLY | O_DIRECTORY) == -1 && errno == EACCES);
		errno = 0; T("proc-self-environ-after-setuid-eacces", open("/proc/self/environ", O_RDONLY) == -1 && errno == EACCES); /* not dumpable after the uid change */
		errno = 0; T("proc-write-ro-eacces", open("/proc/self/stat", O_WRONLY) == -1 && errno == EACCES);
		fflush(stdout);
		_exit(fails);
	}
	int st2; waitpid(ch, &st2, 0);
	fails += WEXITSTATUS(st) + WEXITSTATUS(st2);
	printf("FMAP DONE fails=%d\n", fails);
	return fails != 0;
}
