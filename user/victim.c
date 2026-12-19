#include "sys.h"
/* A well-behaved process running beside hostile ones: CPU work, memory,
 * syscalls and sleeps; prints a result that only depends on its input. */
int main(int argc, char **argv, char **envp, u64 *auxv) {
	(void)argc; (void)argv; (void)envp; (void)auxv;
	u64 h = 1469598103934665603UL;
	i64 m = anon(1 << 20);
	u8 *p = (u8 *)m;
	for (int round = 0; round < 40; round++) {
		for (int i = 0; i < (1 << 20); i++) { p[i] = (u8)(i * 31 + round); }
		for (int i = 0; i < (1 << 20); i += 64) { h ^= p[i]; h *= 1099511628211UL; }
		if (round % 8 == 0) msleep(10);
		sys0(SYS_getpid);
	}
	os("VICTIM hash="); ox(h); oc('\n');
	return h == 0 ? 1 : 0;
}
