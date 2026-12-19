/* Shared library for dynhello: exported data, TLS and a constructor. */
int cookie_ctor_ran;
__thread int cookie_tls = 7;
int cookie_counter = 40;
__attribute__((constructor)) static void init(void) { cookie_ctor_ran = 1; }
int cookie_add(int a, int b) { cookie_counter++; return a + b; }
