/* runas UID GID CMD...: drop to uid/gid and execvp CMD (fixtures for the
 * shell-level permission scenarios). */
#include <stdio.h>
#include <stdlib.h>
#include <unistd.h>
#include <grp.h>
int main(int argc, char **argv) {
	if (argc < 4) { fprintf(stderr, "usage: runas uid gid cmd...\n"); return 2; }
	if (setgroups(0, 0) || setgid(atoi(argv[2])) || setuid(atoi(argv[1]))) { perror("runas"); return 1; }
	execvp(argv[3], argv + 3);
	perror("runas: exec");
	return 127;
}
