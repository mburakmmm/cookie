# strace and gdb: system calls, breakpoints, steps, threads, children, a
# crash, a running program. Addresses and numbers of processes are left out.
export LC_ALL=C DEBUGINFOD_URLS= HOME=$PWD
cat > d.c <<'C'
#include <pthread.h>
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/wait.h>
#include <unistd.h>
int total; volatile int go;
int add(int a, int b) {
	int c = a + b;
	total += c;
	return c;
}
void *work(void *p) {
	int n = (int)(long)p;
	add(n, 100);
	return NULL;
}
void on(int s) { total += 1000; }
int main(int argc, char **argv) {
	char *m = argc > 1 ? argv[1] : "";
	signal(SIGUSR1, on);
	for (int i = 0; i < 3; i++)
		add(i, 1);
	if (!strcmp(m, "threads")) {
		pthread_t t[3];
		for (long i = 0; i < 3; i++) {
			pthread_create(&t[i], NULL, work, (void *)i);
			pthread_join(t[i], NULL);
		}
	} else if (!strcmp(m, "fork")) {
		if (!fork()) {
			add(40, 2);
			_exit(total);
		}
		int ws;
		wait(&ws);
		printf("child %d\n", WEXITSTATUS(ws));
	} else if (!strcmp(m, "crash")) {
		*(int *)8 = 1;
	} else if (!strcmp(m, "signal")) {
		raise(SIGUSR1);
	} else if (!strcmp(m, "spin")) {
		while (!go)
			usleep(10000);
	}
	printf("total %d\n", total);
	return 0;
}
C
gcc -g -O0 -pthread -o d d.c
clean() { sed -E 's/0x[0-9a-f]+/0xX/g; s/([Pp]rocess|LWP|Thread) [0-9]+/\1 N/g; s/si_pid=[0-9]+/si_pid=N/; s/^\[pid +/[pid /; s/\(LWP N\)//; s/[0-9]+ (pid|\[)/N \1/g; /^(warning|Using host|\[Thread debugging|Download failed)/d; /libthread_db/d; s/ \[PAC\]//; s/(Target Id) +Frame/\1 Frame/; s/ +$//'; }
echo "-- strace"
strace -f -e trace=write,exit_group,clone,clone3,wait4 -e signal=all ./d signal 2>&1 | grep -v '^strace' | clean
strace -c -f ./d threads 2>&1 | grep -cE '(mmap|clone3)$'
strace -f -e trace=exit_group ./d fork 2>&1 | sed -E 's/[0-9]{2,}/N/g; s/^\[pid +/[pid /' | clean
strace -e inject=write:error=ENOSPC -e trace=write /bin/echo hello 2>&1 | clean | head -3
strace -o t1 -e trace=openat,execve,read,close /bin/cat /etc/debian_version; grep -c . t1; grep debian_version t1 | clean
./d spin & p=$!; sleep 0.3; timeout 1 strace -p $p -e trace=clock_nanosleep 2>&1 | clean | grep -o '^clock_nanosleep.*NULL) *= 0' | sort -u; kill -0 $p && echo "goes on"; kill $p; wait $p 2>/dev/null; echo "ended $?"
g() { local a=(); while [ "$1" != -- ]; do a+=(-ex "$1"); shift; done; shift; timeout 100 gdb -nx -q -batch -ex 'set confirm off' -ex 'set pagination off' -ex 'set width 0' -ex 'set can-use-hw-watchpoints 0' "${a[@]}" --args ./d "$@" 2>&1 < /dev/null | clean; }
echo "-- breakpoints and steps"
g 'break add' run bt 'info args' next next 'print total' finish 'delete' 'print add(20, 3)' 'print $_' continue --
g 'break add if a == 2' run 'print a' 'set var b = 50' stepi 'stepi 3' up 'info locals' kill -- x | grep -v '^.*<'
g 'break main' run 'watch total' continue continue 'print total' 'delete' continue -- x
g 'tbreak main' run 'step' 'step' 'step' 'x/3i $pc' 'print sizeof(int)' 'info registers pc' kill -- x | sed -E 's/<[^>]*>//g; s/:\s.*/:/' | head -12
echo "-- threads"
g 'break add thread 1' 'break work' run 'info threads' bt continue -- threads | grep -v 'New Thread\|exited\]' | head -40
echo "-- children"
g 'set follow-fork-mode child' 'break 33' run 'next' 'print total' continue -- fork | grep -v 'Attaching\|Detaching\|New inferior\|libc' | sort
g 'catch fork' 'catch syscall write' run continue continue 'info program' -- fork | grep -v 'Detaching' | head -20
echo "-- a signal, a crash"
g 'handle SIGUSR1 stop print' run 'signal 0' -- signal
g run bt 'print $_siginfo.si_signo' 'print $_siginfo._sifields._sigfault.si_addr' 'info registers' -- crash | head -12 | grep -v '^[a-z][a-z0-9]* '
echo "-- a running program"
./d spin & p=$!; sleep 0.3
timeout 60 gdb -nx -q -batch -p $p -ex 'print total' -ex 'set var go = 1' -ex detach 2>&1 < /dev/null | clean | grep -E '^(\$|.Inferior)' > o; wait $p; echo "ended $?"; cat o
