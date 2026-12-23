#!/bin/sh
# membarrier(2): command semantics (query, registration, EPERM before
# registering, flags, registrations not inherited by fork) and a
# store-buffering litmus test in which only membarrier on the slow side
# separates the store from the load (the fast side has a compiler barrier
# only): the outcome r1 == r2 == 0 must never appear.
mkdir -p /tmp/mb && cd /tmp/mb || exit 1
cat > m.c <<'C'
#define _GNU_SOURCE
#include <errno.h>
#include <pthread.h>
#include <stdio.h>
#include <string.h>
#include <sys/syscall.h>
#include <sys/wait.h>
#include <unistd.h>
/* <linux/membarrier.h> (linux-headers is not installed) */
enum {
	MEMBARRIER_CMD_QUERY = 0,
	MEMBARRIER_CMD_GLOBAL = 1 << 0,
	MEMBARRIER_CMD_GLOBAL_EXPEDITED = 1 << 1,
	MEMBARRIER_CMD_REGISTER_GLOBAL_EXPEDITED = 1 << 2,
	MEMBARRIER_CMD_PRIVATE_EXPEDITED = 1 << 3,
	MEMBARRIER_CMD_REGISTER_PRIVATE_EXPEDITED = 1 << 4,
	MEMBARRIER_CMD_PRIVATE_EXPEDITED_SYNC_CORE = 1 << 5,
	MEMBARRIER_CMD_REGISTER_PRIVATE_EXPEDITED_SYNC_CORE = 1 << 6,
	MEMBARRIER_CMD_PRIVATE_EXPEDITED_RSEQ = 1 << 7,
	MEMBARRIER_CMD_REGISTER_PRIVATE_EXPEDITED_RSEQ = 1 << 8,
	MEMBARRIER_CMD_GET_REGISTRATIONS = 1 << 9,
};
static long mb(int cmd, unsigned flags) { return syscall(__NR_membarrier, cmd, flags, 0); }
#define R(x) do { long r = (x); printf("%s = %s\n", #x, r < 0 ? strerror(errno) : (snprintf(buf, sizeof buf, "%ld", r), buf)); } while (0)
static char buf[32];
static volatile int x, y, r1, go, done;
static volatile int stop;
static void *fast(void *a) {
	int seen = 0;
	while (!stop) {
		while (go == seen && !stop)
			;
		if (stop)
			break;
		seen = go;
		x = 1;
		__asm__ volatile("" ::: "memory");
		r1 = y;
		done = seen;
	}
	return 0;
}
int main(void) {
	long q = mb(MEMBARRIER_CMD_QUERY, 0);
	printf("INFO query mask %#lx\n", q);
	printf("query (without rseq bits) = %#lx\n", q & ~(long)(MEMBARRIER_CMD_PRIVATE_EXPEDITED_RSEQ | MEMBARRIER_CMD_REGISTER_PRIVATE_EXPEDITED_RSEQ));
	R(mb(MEMBARRIER_CMD_GLOBAL, 0));
	R(mb(MEMBARRIER_CMD_PRIVATE_EXPEDITED, 0));
	R(mb(MEMBARRIER_CMD_GET_REGISTRATIONS, 0));
	R(mb(MEMBARRIER_CMD_REGISTER_PRIVATE_EXPEDITED, 0));
	R(mb(MEMBARRIER_CMD_PRIVATE_EXPEDITED, 0));
	R(mb(MEMBARRIER_CMD_PRIVATE_EXPEDITED, 1));
	R(mb(MEMBARRIER_CMD_PRIVATE_EXPEDITED_SYNC_CORE, 0));
	R(mb(MEMBARRIER_CMD_REGISTER_PRIVATE_EXPEDITED_SYNC_CORE, 0));
	R(mb(MEMBARRIER_CMD_PRIVATE_EXPEDITED_SYNC_CORE, 0));
	R(mb(MEMBARRIER_CMD_REGISTER_GLOBAL_EXPEDITED, 0));
	R(mb(MEMBARRIER_CMD_GLOBAL_EXPEDITED, 0));
	R(mb(MEMBARRIER_CMD_GET_REGISTRATIONS, 0));
	R(mb(3, 0));
	R(mb(1 << 12, 0));
	if (fork() == 0) {
		R(mb(MEMBARRIER_CMD_GET_REGISTRATIONS, 0));
		R(mb(MEMBARRIER_CMD_PRIVATE_EXPEDITED, 0));
		_exit(0);
	}
	wait(0);
	pthread_t th;
	pthread_create(&th, 0, fast, 0);
	int bad = 0, n = 3000;
	for (int i = 1; i <= n; i++) {
		x = y = 0;
		r1 = -1;
		__sync_synchronize();
		go = i;
		y = 1;
		mb(MEMBARRIER_CMD_PRIVATE_EXPEDITED, 0);
		int r2 = x;
		while (done != i)
			;
		__sync_synchronize();
		if (r1 == 0 && r2 == 0)
			bad++;
	}
	stop = 1;
	pthread_join(th, 0);
	printf("litmus: %d rounds, forbidden outcome %d times\n", n, bad);
	return 0;
}
C
gcc -O2 m.c -o m -lpthread 2>&1 || exit 1
./m
