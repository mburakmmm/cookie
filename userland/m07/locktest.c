/* M07: advisory file locks as apk, adduser and sqlite use them: flock(2),
 * POSIX record locks (fcntl F_GETLK/F_SETLK/F_SETLKW) and OFD locks.
 * Output is compared line by line with Linux 6.12. */
#define _GNU_SOURCE
#include <errno.h>
#include <fcntl.h>
#include <signal.h>
#include <stdio.h>
#include <string.h>
#include <sys/file.h>
#include <sys/wait.h>
#include <unistd.h>

static const char *path = "/tmp/locktest";
static int sync_pipe[2], back_pipe[2];

static const char *err(int r) { return r == 0 ? "ok" : strerror(errno); }

static int lk(int fd, int cmd, short type, off_t start, off_t len) {
	struct flock f = {.l_type = type, .l_whence = SEEK_SET, .l_start = start, .l_len = len};
	return fcntl(fd, cmd, &f);
}

static void getlk(int fd, int cmd, short type, off_t start, off_t len, pid_t holder) {
	struct flock f = {.l_type = type, .l_whence = SEEK_SET, .l_start = start, .l_len = len};
	if (fcntl(fd, cmd, &f) < 0) { printf("getlk: %s\n", strerror(errno)); return; }
	if (f.l_type == F_UNLCK) { printf("getlk [%ld,+%ld]: unlocked\n", (long)start, (long)len); return; }
	printf("getlk [%ld,+%ld]: %s [%ld,+%ld] pid=%s\n", (long)start, (long)len,
	       f.l_type == F_WRLCK ? "write" : "read", (long)f.l_start, (long)f.l_len,
	       f.l_pid == holder ? "holder" : f.l_pid == -1 ? "-1" : "other");
}

static void wait_byte(int fd) { char c; if (read(fd, &c, 1) != 1) _exit(9); }
static void send_byte(int fd) { if (write(fd, "x", 1) != 1) _exit(9); }

static void alarm_handler(int s) { (void)s; }

int main(void) {
	unlink(path);
	int fd = open(path, O_RDWR | O_CREAT, 0644);
	if (fd < 0 || ftruncate(fd, 4096) < 0) { perror("open"); return 1; }
	pipe(sync_pipe); pipe(back_pipe);

	/* flock between two open file descriptions of one process */
	int fd2 = open(path, O_RDWR);
	printf("flock EX: %s\n", err(flock(fd, LOCK_EX)));
	printf("flock other EX|NB: %s\n", err(flock(fd2, LOCK_EX | LOCK_NB)));
	printf("flock other SH|NB: %s\n", err(flock(fd2, LOCK_SH | LOCK_NB)));
	int dupfd = dup(fd);
	close(dupfd); /* the description is still open: lock kept */
	printf("after closing a dup, other EX|NB: %s\n", err(flock(fd2, LOCK_EX | LOCK_NB)));
	printf("downgrade SH: %s\n", err(flock(fd, LOCK_SH)));
	printf("other SH|NB: %s\n", err(flock(fd2, LOCK_SH | LOCK_NB)));
	printf("other upgrade EX|NB: %s\n", err(flock(fd2, LOCK_EX | LOCK_NB)));
	printf("flock UN: %s %s\n", err(flock(fd, LOCK_UN)), err(flock(fd2, LOCK_UN)));
	printf("flock bad op: %s\n", err(flock(fd, 3)));
	printf("flock bad fd: %s\n", err(flock(999, LOCK_SH)));

	/* flock inherited across fork (same description), released on last close */
	flock(fd, LOCK_EX);
	pid_t c = fork();
	if (c == 0) {
		printf("child unlock of the shared description: %s\n", err(flock(fd, LOCK_UN)));
		_exit(0);
	}
	waitpid(c, NULL, 0);
	printf("after child LOCK_UN, other EX|NB: %s\n", err(flock(fd2, LOCK_EX | LOCK_NB)));
	flock(fd2, LOCK_UN);

	/* blocking flock: child waits until the parent unlocks */
	flock(fd, LOCK_EX);
	c = fork();
	if (c == 0) {
		int cfd = open(path, O_RDWR);
		send_byte(back_pipe[1]);
		int r = flock(cfd, LOCK_EX);
		printf("child blocking flock: %s\n", err(r));
		fflush(stdout);
		_exit(0);
	}
	wait_byte(back_pipe[0]);
	usleep(200000);
	printf("parent unlocks\n"); fflush(stdout);
	flock(fd, LOCK_UN);
	waitpid(c, NULL, 0);

	/* interrupted blocking flock */
	flock(fd, LOCK_EX);
	c = fork();
	if (c == 0) {
		struct sigaction sa = {.sa_handler = alarm_handler};
		sigaction(SIGALRM, &sa, NULL);
		int cfd = open(path, O_RDWR);
		alarm(1);
		int r = flock(cfd, LOCK_EX);
		printf("interrupted flock: %s\n", err(r));
		fflush(stdout);
		_exit(0);
	}
	waitpid(c, NULL, 0);
	flock(fd, LOCK_UN);

	/* POSIX record locks: owner merging/splitting, conflicts with another process */
	printf("wrlck [0,100): %s\n", err(lk(fd, F_SETLK, F_WRLCK, 0, 100)));
	printf("rdlck [50,150) same owner: %s\n", err(lk(fd, F_SETLK, F_RDLCK, 50, 100)));
	printf("unlock [20,30): %s\n", err(lk(fd, F_SETLK, F_UNLCK, 20, 10)));
	pid_t me = getpid();
	c = fork();
	if (c == 0) {
		int cfd = open(path, O_RDWR);
		getlk(cfd, F_GETLK, F_WRLCK, 0, 0, me);
		getlk(cfd, F_GETLK, F_WRLCK, 20, 10, me);
		getlk(cfd, F_GETLK, F_RDLCK, 60, 10, me);
		getlk(cfd, F_GETLK, F_WRLCK, 60, 10, me);
		getlk(cfd, F_GETLK, F_WRLCK, 150, 0, me);
		printf("child wrlck [25,26): %s\n", err(lk(cfd, F_SETLK, F_WRLCK, 25, 1)));
		printf("child wrlck [10,11): %s\n", err(lk(cfd, F_SETLK, F_WRLCK, 10, 1)));
		printf("child rdlck [100,101): %s\n", err(lk(cfd, F_SETLK, F_RDLCK, 100, 1)));
		printf("child wrlck [100,101): %s\n", err(lk(cfd, F_SETLK, F_WRLCK, 100, 1)));
		fflush(stdout);
		send_byte(back_pipe[1]);
		wait_byte(sync_pipe[0]);
		/* the parent closed a different fd for the file: all its locks are gone */
		printf("child wrlck [0,EOF) after parent close: %s\n", err(lk(cfd, F_SETLK, F_WRLCK, 0, 0)));
		fflush(stdout);
		_exit(0);
	}
	wait_byte(back_pipe[0]);
	int other = open(path, O_RDONLY);
	close(other); /* POSIX: closing any fd for the file drops the process's locks */
	send_byte(sync_pipe[1]);
	waitpid(c, NULL, 0);

	/* argument checks */
	int ro = open(path, O_RDONLY);
	printf("wrlck on O_RDONLY: %s\n", err(lk(ro, F_SETLK, F_WRLCK, 0, 1)));
	printf("bad type: %s\n", err(lk(fd, F_SETLK, 7, 0, 1)));
	printf("negative start: %s\n", err(lk(fd, F_SETLK, F_RDLCK, -5, 1)));
	printf("negative len: %s\n", err(lk(fd, F_SETLK, F_RDLCK, 10, -5)));
	printf("negative len before 0: %s\n", err(lk(fd, F_SETLK, F_RDLCK, 2, -5)));
	lk(fd, F_SETLK, F_UNLCK, 0, 0);
	close(ro);

	/* F_SETLKW blocking and deadlock detection */
	lk(fd, F_SETLK, F_WRLCK, 0, 10);
	c = fork();
	if (c == 0) {
		int cfd = open(path, O_RDWR);
		lk(cfd, F_SETLK, F_WRLCK, 20, 10);
		send_byte(back_pipe[1]);
		int r = lk(cfd, F_SETLKW, F_WRLCK, 0, 10); /* waits for the parent */
		printf("child setlkw: %s\n", err(r));
		fflush(stdout);
		_exit(0);
	}
	wait_byte(back_pipe[0]);
	usleep(300000);
	printf("parent setlkw on child's range: %s\n", err(lk(fd, F_SETLKW, F_WRLCK, 20, 10)));
	fflush(stdout);
	lk(fd, F_SETLK, F_UNLCK, 0, 0);
	waitpid(c, NULL, 0);

	/* OFD locks: owned by the description, conflict within one process */
	struct flock o = {.l_type = F_WRLCK, .l_whence = SEEK_SET, .l_start = 0, .l_len = 10};
	printf("ofd wrlck: %s\n", err(fcntl(fd, F_OFD_SETLK, &o)));
	o.l_type = F_WRLCK;
	printf("ofd wrlck other description: %s\n", err(fcntl(fd2, F_OFD_SETLK, &o)));
	printf("posix wrlck same process: %s\n", err(lk(fd2, F_SETLK, F_WRLCK, 0, 10)));
	getlk(fd2, F_OFD_GETLK, F_RDLCK, 0, 0, me);
	o.l_pid = 1;
	printf("ofd with l_pid: %s\n", err(fcntl(fd, F_OFD_SETLK, &o)));
	close(fd);
	o.l_pid = 0; o.l_type = F_WRLCK;
	printf("ofd after close of holder: %s\n", err(fcntl(fd2, F_OFD_SETLK, &o)));
	close(fd2);
	unlink(path);
	printf("locktest done\n");
	return 0;
}
