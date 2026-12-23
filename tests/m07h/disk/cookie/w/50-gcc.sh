#!/bin/sh
# The toolchain: gcc (cc1, as, collect2/ld), make, dynamic and static
# linking, pthreads.
mkdir -p /tmp/cc && cd /tmp/cc || exit 1
printf '#include <stdio.h>\nint add(int, int);\nint main(void) { printf("sum %%d\\n", add(2, 3)); return 0; }\n' > a.c
printf 'int add(int a, int b) { return a + b; }\n' > b.c
printf 'prog: a.o b.o\n\t$(CC) -o $@ a.o b.o\n' > Makefile
make CC=gcc 2>&1; echo "make status=$?"
./prog
cat > t.c <<'C'
#include <pthread.h>
#include <stdio.h>
static long n; static pthread_mutex_t mu = PTHREAD_MUTEX_INITIALIZER;
static void *run(void *a) { for (int i = 0; i < 100000; i++) { pthread_mutex_lock(&mu); n++; pthread_mutex_unlock(&mu); } return a; }
int main(void) { pthread_t t[4]; for (int i = 0; i < 4; i++) pthread_create(&t[i], 0, run, 0);
  for (int i = 0; i < 4; i++) pthread_join(t[i], 0); printf("threads %ld\n", n); return 0; }
C
gcc -O2 -pthread t.c -o t 2>&1 && ./t
gcc -static -O2 a.c b.c -o s 2>&1 && ./s && file_kind=$(head -c 4 s | od -An -c | tr -d ' ') && echo "static: $file_kind"
