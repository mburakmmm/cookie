/* Negative permission tests: root prepares fixtures, then the process drops
 * to uid/gid 1000 and every forbidden operation must fail as on Linux. */
#include "t.h"
#include <fcntl.h>
#include <signal.h>
#include <sys/stat.h>
#include <sys/sysmacros.h>
#include <sys/wait.h>
#include <unistd.h>

int main(void) {
	mkdir("/tmp/sticky-root", 0755);
	int fd = open("/tmp/rootfile", O_CREAT | O_WRONLY, 0644);
	close(fd);
	pid_t sleeper = fork();
	if (sleeper == 0) { pause(); _exit(0); }
	pid_t tester = fork();
	if (tester != 0) { /* root parent: reap the tester, then end the sleeper */
		int ws;
		waitpid(tester, &ws, 0);
		kill(sleeper, SIGKILL);
		waitpid(sleeper, 0, 0);
		return WIFEXITED(ws) ? WEXITSTATUS(ws) : 1;
	}
	T("drop-privileges", setgid(1000) == 0 && setuid(1000) == 0 && getuid() == 1000 && geteuid() == 1000);
	ERR("read-0600-root-file-eacces", open("/root/secret", O_RDONLY), EACCES);
	ERR("search-0700-root-dir-eacces", open("/root/x", O_CREAT | O_WRONLY, 0644), EACCES);
	ERR("write-0644-root-file-eacces", open("/tmp/rootfile", O_WRONLY), EACCES);
	ERR("create-in-0555-dir-eacces", open("/tests/ro/f", O_CREAT | O_WRONLY, 0644), EACCES);
	ERR("create-in-root-owned-0755-eacces", open("/tmp/sticky-root/f", O_CREAT | O_WRONLY, 0644), EACCES);
	ERR("unlink-others-in-sticky-tmp-eperm", unlink("/tmp/rootfile"), EPERM);
	ERR("chmod-others-file-eperm", chmod("/tmp/rootfile", 0777), EPERM);
	ERR("chown-to-root-eperm", chown("/tmp/rootfile", 1000, 1000), EPERM);
	ERR("exec-without-x-eacces", execl("/tests/noexec.sh", "noexec.sh", (char *)0), EACCES);
	ERR("kill-root-process-eperm", kill(sleeper, SIGTERM), EPERM);
	ERR("setuid-back-to-root-eperm", setuid(0), EPERM);
	ERR("open-console-0600-eacces", open("/dev/console", O_RDWR), EACCES);
	ERR("mknod-chr-eperm", mknod("/tmp/c", S_IFCHR | 0600, makedev(1, 3)), EPERM);
	ERR("chroot-eperm", chroot("/tmp"), EPERM);
	ERR("rmdir-root-owned-in-sticky-eperm", rmdir("/tmp/sticky-root"), EPERM);
	fd = open("/tmp/mine", O_CREAT | O_EXCL | O_WRONLY, 0600);
	struct stat st;
	T("own-file-ok", fd >= 0 && fstat(fd, &st) == 0 && st.st_uid == 1000 && st.st_gid == 1000);
	T("own-file-chmod", fchmod(fd, 0640) == 0);
	ERR("chgrp-to-foreign-group-eperm", fchown(fd, -1, 0), EPERM);
	T("home-writable", mkdir("/home/user/work", 0700) == 0);
	DONE("PERMS");
}
