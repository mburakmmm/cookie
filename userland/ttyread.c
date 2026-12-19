/* Console input through the line discipline. Each phase prints READYn and
 * the feeder (scripts/feed.py) then sends that phase's input:
 *   1 canonical + echo + erase   2 raw (VMIN=3, no echo)
 *   3 ISIG: a new session takes the console as controlling terminal and
 *     ^C delivers SIGINT to its foreground group, interrupting read(). */
#include <errno.h>
#include <signal.h>
#include <stdio.h>
#include <string.h>
#include <sys/ioctl.h>
#include <sys/wait.h>
#include <termios.h>
#include <unistd.h>
static volatile int got;
static void on_int(int s) { (void)s; got = 1; }
int main(void) {
	char b[64] = {0};
	struct termios t, raw;
	tcgetattr(0, &t);
	printf("READY1\n"); fflush(stdout);
	ssize_t n = read(0, b, sizeof b - 1);
	if (n > 0 && b[n - 1] == '\n') b[--n] = 0;
	printf("line=[%s] n=%zd\n", b, n);
	raw = t; raw.c_lflag &= ~(ICANON | ECHO); raw.c_cc[VMIN] = 3; raw.c_cc[VTIME] = 0;
	tcsetattr(0, TCSANOW, &raw);
	printf("READY2\n"); fflush(stdout);
	memset(b, 0, sizeof b);
	n = read(0, b, 3);
	tcsetattr(0, TCSANOW, &t);
	printf("raw=[%s] n=%zd\n", b, n);
	fflush(stdout);
	pid_t c = fork();
	if (c == 0) {
		setsid();
		int r = ioctl(0, TIOCSCTTY, 0);
		struct sigaction sa; memset(&sa, 0, sizeof sa); sa.sa_handler = on_int; sigaction(SIGINT, &sa, 0);
		printf("ctty=%d pgrp-is-me=%d\n", r, tcgetpgrp(0) == getpid());
		printf("READY3\n"); fflush(stdout);
		errno = 0;
		n = read(0, b, sizeof b);
		printf("\nsigint=%d read=%zd errno=%s\n", got, n, errno == EINTR ? "EINTR" : strerror(errno));
		fflush(stdout);
		_exit(0);
	}
	int st; waitpid(c, &st, 0);
	printf("session-child status=%d\n", st);
	return 0;
}
