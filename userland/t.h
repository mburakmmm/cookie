/* Tiny test helpers shared by the M04 musl test programs. */
#include <errno.h>
#include <stdio.h>
#include <string.h>
static int fails;
#define T(name, cond) do { int ok_ = (cond); if (!ok_) fails++; printf("T %s %s\n", name, ok_ ? "PASS" : "FAIL"); if (!ok_) printf("  errno=%d (%s)\n", errno, strerror(errno)); } while (0)
#define ERR(name, call, e) do { errno = 0; long r_ = (long)(call); T(name, r_ == -1 && errno == (e)); } while (0)
#define DONE(tag) do { printf("%s DONE fails=%d\n", tag, fails); fflush(stdout); return fails != 0; } while (0)
