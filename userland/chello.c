/* musl libc smoke: stdio, malloc/realloc (mremap), qsort, strtod, getopt,
 * time, environ, getpwnam over /etc/passwd, popen through /bin/sh. */
#include <pwd.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include <unistd.h>
static int cmp(const void *a, const void *b) { return *(const int *)a - *(const int *)b; }
int main(int argc, char **argv) {
	int o, verbose = 0;
	while ((o = getopt(argc, argv, "v")) != -1) if (o == 'v') verbose = 1;
	int v[] = { 5, 3, 9, 1, 7 };
	qsort(v, 5, sizeof *v, cmp);
	char *p = malloc(16);
	for (int i = 1; i <= 8; i++) p = realloc(p, (size_t)i << 20); /* large: mmap + mremap */
	memset(p, 'a', 8 << 20);
	struct passwd *pw = getpwnam("user");
	FILE *f = popen("echo popen-ok | tr a-z A-Z", "r");
	char line[64] = {0};
	fgets(line, sizeof line, f);
	int pst = pclose(f);
	printf("chello: sorted=%d%d%d%d%d strtod=%.2f verbose=%d big=%c user=%s:%d:%s popen=%s pst=%d time>0=%d\n",
	       v[0], v[1], v[2], v[3], v[4], strtod("3.14159", 0), verbose, p[(8 << 20) - 1],
	       pw ? pw->pw_name : "?", pw ? (int)pw->pw_uid : -1, pw ? pw->pw_dir : "?", strtok(line, "\n"), pst, time(0) > 0);
	free(p);
	return 0;
}
