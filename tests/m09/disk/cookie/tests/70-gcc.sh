# The C toolchain, and what its programs need: threads, TLS, robust and
# priority-inheriting mutexes, dlopen, sanitizer-free static binaries.
gcc --version | head -1; ld --version | head -1
cat > a.c <<'C'
#include <stdio.h>
int add(int, int);
int main(void) { printf("sum %d\n", add(2, 3)); return 0; }
C
echo 'int add(int a, int b) { return a + b; }' > b.c; printf 'p: a.o b.o\n\t$(CC) -o $@ $^\n' > Makefile
make -s -j4 && ./p; gcc -O2 -static a.c b.c -o ps && ./ps; gcc -O2 -flto a.c b.c -o pl && ./pl; file /bin/true >/dev/null 2>&1; readelf -h p | grep -E 'Type|Machine'
gcc -O2 -Wall -pthread /cookie/src/threads.c -o th -ldl -rdynamic && ./th; echo "threads=$?"
gcc -shared -fPIC -o libq.so -x c - <<< '__thread int q = 5; int bump(void) { return ++q; }'; ./th dl ./libq.so
gcc -O1 -w -o abi /cookie/src/abi.c && ./abi; echo "abi=$?"
