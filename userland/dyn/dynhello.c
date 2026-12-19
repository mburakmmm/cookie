/* M05 dynamic test: PIE + PT_INTERP, DT_NEEDED libcookie.so, data and TLS
 * relocations across objects, a constructor, pthreads, dlopen/dlsym. */
#include <dlfcn.h>
#include <pthread.h>
#include <stdio.h>
extern int cookie_ctor_ran, cookie_counter;
extern __thread int cookie_tls;
int cookie_add(int, int);
static __thread int my_tls = 3;
static void *worker(void *a) { my_tls += (int)(long)a; cookie_tls += 1; return (void *)(long)(my_tls + cookie_tls); }
int main(void) {
	pthread_t t; void *r;
	pthread_create(&t, 0, worker, (void *)10); pthread_join(t, &r);
	void *h = dlopen("libplugin.so", RTLD_NOW);
	int (*pv)(void) = h ? (int (*)(void))dlsym(h, "plugin_value") : 0;
	printf("dynhello: add=%d counter=%d ctor=%d tls_main=%d/%d thread=%ld plugin=%d\n",
	       cookie_add(2, 3), cookie_counter, cookie_ctor_ran, my_tls, cookie_tls, (long)r, pv ? pv() : -1);
	return 0;
}
