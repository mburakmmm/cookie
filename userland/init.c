/* M04 /init (static musl): runs /tests/run.sh with /bin/sh as a child,
 * reaps everything, prints "== END" and powers off. The same binary is
 * /init on Linux 6.12 for the differential run. */
#include <stdio.h>
#include <unistd.h>
#include <sys/wait.h>
#include <sys/reboot.h>

int main(void) {
	pid_t c = fork();
	if (c == 0) {
		char *argv[] = { "sh", "/tests/run.sh", NULL };
		char *envp[] = { "HOME=/", "TERM=linux", "PATH=/bin:/sbin:/usr/bin:/usr/sbin", NULL };
		execve("/bin/sh", argv, envp);
		perror("init: execve /bin/sh");
		_exit(127);
	}
	int st;
	pid_t w;
	while ((w = wait(&st)) > 0)
		if (w == c) printf("== INIT sh status=%d\n", st);
	printf("== END\n");
	fflush(stdout);
	sync();
	reboot(RB_POWER_OFF);
	return 0;
}
