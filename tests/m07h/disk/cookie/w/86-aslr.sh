#!/bin/sh
# ASLR (Linux arm64 policy): a PIE program prints the addresses of its
# stack, heap, an mmap, main, a libc function and brk. Two runs must differ
# in every one; with personality(ADDR_NO_RANDOMIZE) (setarch -R) two runs
# must be equal; randomize_va_space=0 turns it off for everyone.
mkdir -p /tmp/aslr && cd /tmp/aslr || exit 1
cat > a.c <<'C'
#include <stdio.h>
#include <stdlib.h>
#include <unistd.h>
#include <string.h>
#include <sys/mman.h>
#include <sys/personality.h>
int main(int argc, char **argv) {
	if (argc > 1 && !strcmp(argv[1], "norand")) {
		personality(ADDR_NO_RANDOMIZE);
		execl("/proc/self/exe", argv[0], (char *)0);
		return 1;
	}
	int local;
	void *m = mmap(0, 4096, PROT_READ, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
	printf("%p %p %p %p %p %p\n", (void *)&local, malloc(16), m, (void *)main, (void *)printf, sbrk(0));
	return 0;
}
C
gcc -O2 a.c -o a 2>&1 || exit 1
echo "randomize_va_space: $(cat /proc/sys/kernel/randomize_va_space)"
cmp_runs() { # label args: compare two runs field by field
	set -- $(./a $2) $(./a $2)
	r=""
	for f in stack heap mmap main libc brk; do
		eval "x=\$1"; eval "y=\$7"
		[ "$x" = "$y" ] && r="$r $f=same" || r="$r $f=differs"
		shift
	done
	echo "$label:$r"
}
label=default; cmp_runs default ""
label=norand; cmp_runs norand norand
echo 0 > /proc/sys/kernel/randomize_va_space
label=sysctl0; cmp_runs sysctl0 ""
echo 2 > /proc/sys/kernel/randomize_va_space
echo "restored: $(cat /proc/sys/kernel/randomize_va_space)"
