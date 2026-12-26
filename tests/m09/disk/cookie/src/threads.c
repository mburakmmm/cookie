/* What glibc asks of the kernel for threads: each line is a result. */
#define _GNU_SOURCE
#include <dirent.h>
#include <dlfcn.h>
#include <errno.h>
#include <fcntl.h>
#include <pthread.h>
#include <sched.h>
#include <semaphore.h>
#include <signal.h>
#include <stdatomic.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mman.h>
#include <sys/prctl.h>
#include <sys/syscall.h>
#include <sys/wait.h>
#include <time.h>
#include <unistd.h>

static pthread_mutex_t mu = PTHREAD_MUTEX_INITIALIZER;
static pthread_cond_t cv = PTHREAD_COND_INITIALIZER;
static __thread int tls = 7;
static long n;
static void *count(void *a) { for (int i = 0; i < 100000; i++) { pthread_mutex_lock(&mu); n++; pthread_mutex_unlock(&mu); } tls += (long)a; return (void *)(long)tls; }
static pthread_mutex_t *shared(int proto, int robust, int kind) {
	pthread_mutexattr_t at; pthread_mutex_t *m = mmap(0, 4096, PROT_READ | PROT_WRITE, MAP_SHARED | MAP_ANONYMOUS, -1, 0);
	pthread_mutexattr_init(&at); pthread_mutexattr_setpshared(&at, PTHREAD_PROCESS_SHARED); pthread_mutexattr_settype(&at, kind);
	if (robust) pthread_mutexattr_setrobust(&at, PTHREAD_MUTEX_ROBUST);
	int e = pthread_mutexattr_setprotocol(&at, proto); if (!e) e = pthread_mutex_init(m, &at);
	if (e) { printf("mutex init: %s\n", strerror(e)); return 0; }
	return m;
}
static void *take(void *m) { return (void *)(long)pthread_mutex_lock(m); }
static void *holdexit(void *m) { pthread_mutex_lock(m); return 0; }
static void robust(int proto, const char *what) {
	pthread_mutex_t *m = shared(proto, 1, PTHREAD_MUTEX_ERRORCHECK); if (!m) return;
	/* the owner is a process that is killed while others wait */
	int p[2]; pipe(p); pid_t c = fork(); if (!c) { pthread_mutex_lock(m); write(p[1], "x", 1); pause(); }
	char b; read(p[0], &b, 1); pthread_t t; pthread_create(&t, 0, take, m); usleep(50000); kill(c, SIGKILL); waitpid(c, 0, 0);
	void *r; pthread_join(t, &r); printf("%s robust: owner killed: %s\n", what, strerror((long)r));
	/* the waiter ended without unlocking: owner died again, this time a thread */
	int e = pthread_mutex_lock(m); printf("%s robust: thread ended: %s\n", what, strerror(e)); pthread_mutex_consistent(m); e = pthread_mutex_unlock(m);
	pthread_create(&t, 0, holdexit, m); pthread_join(t, 0); e = pthread_mutex_trylock(m); printf("%s robust: trylock: %s\n", what, strerror(e)); e = pthread_mutex_unlock(m);
	e = pthread_mutex_lock(m); printf("%s robust: after unlock without consistent: %s\n", what, strerror(e));
}
static void *pilock(void *m) { for (int i = 0; i < 20000; i++) { pthread_mutex_lock(m); n++; pthread_mutex_unlock(m); } return 0; }
static void pi(void) {
	pthread_mutex_t *m = shared(PTHREAD_PRIO_INHERIT, 0, PTHREAD_MUTEX_ERRORCHECK); if (!m) return;
	pthread_t t[6]; n = 0; for (int i = 0; i < 6; i++) pthread_create(&t[i], 0, pilock, m); for (int i = 0; i < 6; i++) pthread_join(t[i], 0); printf("pi: %ld\n", n);
	n = 0; for (int i = 0; i < 3; i++) if (!fork()) { n = 0; pilock(m); _exit(n == 20000 ? 0 : 1); }
	int st, bad = 0; while (wait(&st) > 0) bad |= st; printf("pi processes: %d\n", bad);
	pthread_mutex_lock(m); printf("pi relock: %s\n", strerror(pthread_mutex_lock(m)));
	pid_t c = fork(); if (!c) { struct timespec ts; clock_gettime(CLOCK_REALTIME, &ts); ts.tv_nsec += 50000000; if (ts.tv_nsec >= 1000000000) ts.tv_sec++, ts.tv_nsec -= 1000000000; _exit(pthread_mutex_timedlock(m, &ts)); }
	waitpid(c, &st, 0); printf("pi timedlock: %s\n", strerror(WEXITSTATUS(st))); printf("pi unlock: %s\n", strerror(pthread_mutex_unlock(m)));
}
static int go; static void *bcast(void *a) { pthread_mutex_lock(&mu); while (!go) pthread_cond_wait(&cv, &mu); n++; pthread_mutex_unlock(&mu); return a; }
static _Atomic int ready; static void *named(void *a) { prctl(PR_SET_NAME, a); ready++; pause(); return 0; }
static void nop(int s) { (void)s; }
static void *cancelled(void *a) { for (;;) pause(); return a; }
static int cmp(const void *a, const void *b) { return strcmp(*(char **)a, *(char **)b); }
static void task(void) {
	pthread_t t[3]; char nm[3][8] = { "t-one", "t-two", "t-three" }, *s[16]; int k = 0, tids = 0;
	signal(SIGUSR1, nop); for (int i = 0; i < 3; i++) pthread_create(&t[i], 0, named, nm[i]); while (ready < 3) usleep(1000);
	DIR *d = opendir("/proc/self/task"); if (!d) { printf("task: %s\n", strerror(errno)); return; }
	struct dirent *e; while ((e = readdir(d))) { if (e->d_name[0] == '.') continue; tids++; char p[99]; snprintf(p, 99, "/proc/self/task/%s/comm", e->d_name); FILE *f = fopen(p, "r"); char b[32] = "?\n"; if (f) { fgets(b, 32, f); fclose(f); } b[strcspn(b, "\n")] = 0; s[k++] = strdup(b); }
	closedir(d); qsort(s, k, sizeof *s, cmp); printf("task: %d:", tids); for (int i = 0; i < k; i++) printf(" %s", s[i]); printf("\n");
	char p[99], line[200]; snprintf(p, 99, "/proc/self/task/%d/status", (int)syscall(SYS_gettid)); FILE *f = fopen(p, "r"); while (f && fgets(line, 200, f)) if (!strncmp(line, "Threads:", 8) || !strncmp(line, "Name:", 5)) fputs(line, stdout);
	printf("task of another number: %d\n", access("/proc/self/task/999999", F_OK)); for (int i = 0; i < 3; i++) { pthread_kill(t[i], SIGUSR1); pthread_join(t[i], 0); }
}
int main(int c, char **v) {
	setvbuf(stdout, 0, _IOLBF, 0);
	if (c == 3) { void *h = dlopen(v[2], RTLD_NOW); int (*f)(void) = h ? (int (*)(void))dlsym(h, "bump") : 0; if (!f) { puts(dlerror()); return 1; } f(); printf("dlopen tls %d\n", f()); return dlclose(h); }
	pthread_t t[8]; void *r; long s = 0; for (long i = 0; i < 8; i++) pthread_create(&t[i], 0, count, (void *)i); for (int i = 0; i < 8; i++) { pthread_join(t[i], &r); s += (long)r; } printf("count %ld tls %ld %d\n", n, s, tls);
	n = 0; for (int i = 0; i < 8; i++) pthread_create(&t[i], 0, bcast, 0); usleep(50000); pthread_mutex_lock(&mu); go = 1; pthread_cond_broadcast(&cv); pthread_mutex_unlock(&mu); for (int i = 0; i < 8; i++) pthread_join(t[i], 0); printf("broadcast %ld\n", n);
	pthread_create(&t[0], 0, cancelled, 0); pthread_cancel(t[0]); pthread_join(t[0], &r); printf("cancel %d\n", r == PTHREAD_CANCELED);
	robust(PTHREAD_PRIO_NONE, "plain"); pi(); robust(PTHREAD_PRIO_INHERIT, "pi"); task();
	sem_t *q = sem_open("/cookie", O_CREAT, 0600, 0); if (!fork()) { sem_post(q); _exit(0); } sem_wait(q); wait(0); sem_unlink("/cookie"); puts("semaphore");
	struct sched_param sp = { 0 }; int pol; pthread_getschedparam(pthread_self(), &pol, &sp); printf("sched %d %d\n", pol, sp.sched_priority);
	timer_t tm; struct sigevent se = { .sigev_notify = SIGEV_SIGNAL, .sigev_signo = SIGRTMIN }; signal(SIGRTMIN, nop); if (timer_create(CLOCK_MONOTONIC, &se, &tm)) perror("timer"); else { struct itimerspec it = { .it_value.tv_nsec = 1000000 }; timer_settime(tm, 0, &it, 0); pause(); puts("timer"); }
	return 0;
}
