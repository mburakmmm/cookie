#include "sys.h"
/* Smallest end-to-end EL0 program: entry, argv/envp/auxv, stdio, exit. */
int main(int argc, char **argv, char **envp, u64 *auxv) {
	os("hello from EL0: argc="); od(argc);
	for (int i = 0; i < argc; i++) { os(" argv["); od(i); os("]="); os(argv[i]); }
	if (envp[0]) { os(" env0="); os(envp[0]); }
	u64 pagesz = 0;
	for (u64 *a = auxv; a[0]; a += 2)
		if (a[0] == 6) pagesz = a[1]; /* AT_PAGESZ */
	os(" pagesz="); od((i64)pagesz);
	os(" pid="); od(sys0(SYS_getpid) > 1);
	oc('\n');
	return 7;
}
