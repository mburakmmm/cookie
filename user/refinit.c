#include "sys.h"
/* Linux reference runner (PID 1 in a Linux 6.12 initramfs): runs the M03
 * differential list with fork+execve and prints the same "== RUN" /
 * "== STATUS" framing as Cookie's m03diff mode, then powers off. Not used
 * by Cookie itself (which has no execve before M04). */
static const char *list[][3] = {
	{ "/hello", "hello", "arg1" }, { "/l1", "l1", 0 }, { "/sig", "sig", 0 }, { "/proc", "proc", 0 },
	{ "/evil", "evil", "ptrs" }, { "/victim", "victim", 0 }, { "/evil", "evil", "rdkern" },
	{ "/evil", "evil", "wrkern" }, { "/evil", "evil", "physmap" }, { "/evil", "evil", "jmpkern" },
	{ "/evil", "evil", "stack" }, { "/evil", "evil", "daif" }, { "/evil", "evil", "ttbr" },
	{ "/evil", "evil", "psci" }, { "/evil", "evil", "sigreturn" }, { "/gohello", "gohello", "x" },
};
int main(int argc, char **argv, char **envp, u64 *auxv) {
	(void)argc; (void)argv; (void)envp; (void)auxv;
	char *env[] = { "COOKIE=m03", 0 };
	for (unsigned i = 0; i < sizeof list / sizeof list[0]; i++) {
		char *av[3] = { (char *)list[i][1], (char *)list[i][2], 0 };
		os("== RUN "); os(av[0]); if (av[1]) { oc(' '); os(av[1]); } oc('\n');
		i64 c = fork();
		if (c == 0) { sys3(SYS_execve, list[i][0], av, env); os("execve failed\n"); exit_group(127); }
		int st = 0;
		wait4(c, &st, 0);
		os("== STATUS "); os(av[0]); if (av[1]) { oc(' '); os(av[1]); } os(" status="); od(st); oc('\n');
	}
	os("== END\n");
	sys4(SYS_reboot, 0xfee1dead, 672274793, 0x4321fedc, 0); /* reboot(LINUX_REBOOT_CMD_POWER_OFF) */
	return 0;
}
