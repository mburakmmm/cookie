/* VFS semantics on the tmpfs root (fs/namei.c, open.c, stat.c, readdir.c),
 * pipes/FIFOs and character devices; deterministic for the Linux diff. */
#include "t.h"
#include <dirent.h>
#include <fcntl.h>
#include <limits.h>
#include <poll.h>
#include <signal.h>
#include <stdlib.h>
#include <sys/stat.h>
#include <sys/time.h>
#include <sys/wait.h>
#include <unistd.h>

static int has(const char *dir, const char *name) {
	DIR *d = opendir(dir); struct dirent *e; int n = 0;
	if (!d) return -1;
	while ((e = readdir(d))) if (!strcmp(e->d_name, name)) n++;
	closedir(d);
	return n;
}

int main(int argc, char **argv) {
	if (argc > 1 && !strcmp(argv[1], "cloexec-child")) {
		printf("T cloexec-closed-after-exec %s\n", fcntl(9, F_GETFD) == -1 && errno == EBADF ? "PASS" : "FAIL");
		printf("T inherited-fd-open %s\n", fcntl(8, F_GETFD) == 0 ? "PASS" : "FAIL");
		return 0;
	}
	umask(022);
	mkdir("/tmp/fs", 0777);
	chdir("/tmp/fs");
	char cwd[64];
	T("getcwd", getcwd(cwd, sizeof cwd) && !strcmp(cwd, "/tmp/fs"));
	int fd = open("a", O_CREAT | O_EXCL | O_RDWR, 0666);
	T("create", fd >= 0);
	struct stat st;
	fstat(fd, &st);
	T("umask-applied", (st.st_mode & 0777) == 0644 && S_ISREG(st.st_mode) && st.st_nlink == 1);
	ERR("create-excl-eexist", open("a", O_CREAT | O_EXCL | O_WRONLY, 0600), EEXIST);
	T("write", write(fd, "hello world", 11) == 11);
	T("lseek-set", lseek(fd, 6, SEEK_SET) == 6);
	char b[32] = {0};
	T("read-after-seek", read(fd, b, 5) == 5 && !memcmp(b, "world", 5));
	T("read-eof", read(fd, b, 5) == 0);
	T("pwrite-pread", pwrite(fd, "W", 1, 6) == 1 && pread(fd, b, 5, 6) == 5 && !memcmp(b, "World", 5));
	T("lseek-end-hole", lseek(fd, 20, SEEK_END) == 31 && write(fd, "!", 1) == 1 && pread(fd, b, 1, 15) == 1 && b[0] == 0);
	fstat(fd, &st);
	T("size", st.st_size == 32);
	T("ftruncate", ftruncate(fd, 5) == 0 && fstat(fd, &st) == 0 && st.st_size == 5);
	ERR("lseek-negative-einval", lseek(fd, -100, SEEK_SET), EINVAL);
	close(fd);
	fd = open("a", O_WRONLY | O_APPEND);
	write(fd, "+", 1);
	close(fd);
	fd = open("a", O_RDONLY);
	memset(b, 0, sizeof b);
	T("append", read(fd, b, 32) == 6 && !strcmp(b, "hello+"));
	ERR("write-rdonly-ebadf", write(fd, "x", 1), EBADF);
	close(fd);
	ERR("open-enoent", open("nope", O_RDONLY), ENOENT);
	ERR("open-file-as-dir-enotdir", open("a/x", O_RDONLY), ENOTDIR);
	ERR("odirectory-enotdir", open("a", O_RDONLY | O_DIRECTORY), ENOTDIR);
	ERR("open-dir-write-eisdir", open("/tmp", O_WRONLY), EISDIR);
	ERR("trailing-slash-enotdir", open("a/", O_RDONLY), ENOTDIR);
	char longname[300]; memset(longname, 'x', 299); longname[299] = 0;
	ERR("enametoolong", open(longname, O_RDONLY), ENAMETOOLONG);
	/* links */
	T("link", link("a", "b") == 0 && stat("a", &st) == 0 && st.st_nlink == 2);
	T("unlink-keeps-other-name", unlink("a") == 0 && stat("b", &st) == 0 && st.st_nlink == 1);
	T("symlink-readlink", symlink("b", "s") == 0 && readlink("s", b, sizeof b) == 1 && b[0] == 'b');
	T("lstat-symlink", lstat("s", &st) == 0 && S_ISLNK(st.st_mode) && stat("s", &st) == 0 && S_ISREG(st.st_mode));
	ERR("onofollow-eloop", open("s", O_RDONLY | O_NOFOLLOW), ELOOP);
	symlink("loop2", "loop1"); symlink("loop1", "loop2");
	ERR("symlink-loop-eloop", open("loop1", O_RDONLY), ELOOP);
	ERR("readlink-regular-einval", readlink("b", b, sizeof b), EINVAL);
	ERR("link-dir-eperm", link("/tmp/fs", "dl"), EPERM);
	/* unlink while open: data stays readable */
	fd = open("b", O_RDONLY);
	unlink("b");
	memset(b, 0, sizeof b);
	T("unlinked-still-readable", read(fd, b, 32) == 6 && !strcmp(b, "hello+") && fstat(fd, &st) == 0 && st.st_nlink == 0);
	close(fd);
	/* directories */
	T("mkdir", mkdir("d", 0755) == 0 && mkdir("d/e", 0700) == 0);
	ERR("mkdir-eexist", mkdir("d", 0755), EEXIST);
	ERR("rmdir-enotempty", rmdir("d"), ENOTEMPTY);
	ERR("rmdir-file-enotdir", rmdir("s"), ENOTDIR);
	ERR("unlink-dir-eisdir", unlink("d"), EISDIR);
	stat("d", &st);
	T("dir-nlink", st.st_nlink == 3);
	close(open("d/f1", O_CREAT | O_WRONLY, 0644));
	T("readdir", has("d", "f1") == 1 && has("d", "e") == 1 && has("d", ".") == 1 && has("d", "..") == 1);
	/* rename */
	close(open("r1", O_CREAT | O_WRONLY, 0644));
	close(open("r2", O_CREAT | O_WRONLY, 0600));
	T("rename-replace", rename("r1", "r2") == 0 && stat("r2", &st) == 0 && (st.st_mode & 0777) == 0644 && access("r1", F_OK) == -1);
	ERR("rename-into-own-subdir-einval", rename("d", "d/e/x"), EINVAL);
	ERR("rename-dir-over-file-enotdir", rename("d/e", "r2"), ENOTDIR);
	ERR("rename-file-over-dir-eisdir", rename("r2", "d"), EISDIR);
	mkdir("full", 0755); close(open("full/x", O_CREAT | O_WRONLY, 0644));
	mkdir("empty", 0755);
	ERR("rename-over-nonempty-enotempty", rename("empty", "full"), ENOTEMPTY);
	T("rename-dir", rename("empty", "d/moved") == 0 && has("d", "moved") == 1);
	T("chdir-dotdot", chdir("d/moved") == 0 && chdir("../..") == 0 && getcwd(cwd, sizeof cwd) && !strcmp(cwd, "/tmp/fs"));
	/* attributes */
	T("chmod", chmod("r2", 0750) == 0 && stat("r2", &st) == 0 && (st.st_mode & 07777) == 0750);
	struct timespec tsv[2] = { { 1000000000, 5 }, { 1200000000, 7 } };
	T("utimensat", utimensat(AT_FDCWD, "r2", tsv, 0) == 0 && stat("r2", &st) == 0 &&
	   st.st_mtim.tv_sec == 1200000000 && st.st_mtim.tv_nsec == 7 && st.st_atim.tv_sec == 1000000000);
	T("access", access("r2", R_OK | W_OK | X_OK) == 0);
	T("fstatat-nofollow", fstatat(AT_FDCWD, "s", &st, AT_SYMLINK_NOFOLLOW) == 0 && S_ISLNK(st.st_mode));
	int dfd = open("d", O_RDONLY | O_DIRECTORY);
	T("openat-dirfd", openat(dfd, "f1", O_RDONLY) >= 0 && fstatat(dfd, "e", &st, 0) == 0 && S_ISDIR(st.st_mode));
	/* dup shares the offset; O_CLOEXEC closes on exec */
	fd = open("r2", O_RDWR | O_TRUNC);
	write(fd, "0123456789", 10);
	int fd2 = dup(fd);
	lseek(fd, 3, SEEK_SET);
	T("dup-shares-offset", lseek(fd2, 0, SEEK_CUR) == 3);
	dup2(fd, 8);
	int ce = open("r2", O_RDONLY | O_CLOEXEC);
	dup3(ce, 9, O_CLOEXEC);
	fflush(stdout);
	pid_t c = fork();
	if (c == 0) { execl("/tests/bin/fsops", "fsops", "cloexec-child", (char *)0); _exit(99); }
	int ws; waitpid(c, &ws, 0);
	T("exec-child-ok", WIFEXITED(ws) && WEXITSTATUS(ws) == 0);
	/* pipes */
	int p[2];
	T("pipe", pipe(p) == 0);
	T("pipe-write-read", write(p[1], "abc", 3) == 3 && read(p[0], b, 3) == 3 && !memcmp(b, "abc", 3));
	fcntl(p[0], F_SETFL, O_NONBLOCK);
	ERR("pipe-nonblock-eagain", read(p[0], b, 1), EAGAIN);
	struct pollfd pf[2] = { { p[0], POLLIN, 0 }, { p[1], POLLOUT, 0 } };
	T("poll-pipe", poll(pf, 2, 0) == 1 && pf[1].revents == POLLOUT && pf[0].revents == 0);
	close(p[1]);
	T("pipe-eof", read(p[0], b, 1) == 0);
	close(p[0]);
	pipe(p);
	close(p[0]);
	signal(SIGPIPE, SIG_IGN);
	ERR("pipe-epipe", write(p[1], "x", 1), EPIPE);
	signal(SIGPIPE, SIG_DFL);
	c = fork();
	if (c == 0) { write(p[1], "x", 1); _exit(0); }
	waitpid(c, &ws, 0);
	T("sigpipe-kills", WIFSIGNALED(ws) && WTERMSIG(ws) == SIGPIPE);
	close(p[1]);
	pipe(p);
	c = fork();
	if (c == 0) { /* 64 KiB through the pipe, read in pieces by the parent */
		char big[8192]; memset(big, 'z', sizeof big);
		for (int i = 0; i < 8; i++) write(p[1], big, sizeof big);
		_exit(0);
	}
	close(p[1]);
	long total = 0; ssize_t n;
	while ((n = read(p[0], b, sizeof b)) > 0) total += n;
	waitpid(c, &ws, 0);
	T("pipe-64k-stream", total == 65536);
	close(p[0]);
	T("mkfifo", mkfifo("fifo", 0600) == 0 && stat("fifo", &st) == 0 && S_ISFIFO(st.st_mode));
	fd = open("fifo", O_RDWR);
	T("fifo-rdwr", fd >= 0 && write(fd, "q", 1) == 1 && read(fd, b, 1) == 1 && b[0] == 'q');
	close(fd);
	ERR("fifo-wronly-nonblock-enxio", open("fifo", O_WRONLY | O_NONBLOCK), ENXIO);
	/* devices */
	fd = open("/dev/null", O_RDWR);
	T("dev-null", write(fd, "x", 1) == 1 && read(fd, b, 1) == 0);
	close(fd);
	fd = open("/dev/zero", O_RDONLY);
	b[0] = 1;
	T("dev-zero", read(fd, b, 8) == 8 && b[0] == 0 && b[7] == 0);
	close(fd);
	fd = open("/dev/full", O_WRONLY);
	ERR("dev-full-enospc", write(fd, "x", 1), ENOSPC);
	close(fd);
	fd = open("/dev/urandom", O_RDONLY);
	T("dev-urandom", read(fd, b, 16) == 16);
	close(fd);
	ERR("dev-tty-without-ctty-enxio", open("/dev/tty", O_RDWR), ENXIO);
	DONE("FSOPS");
}
