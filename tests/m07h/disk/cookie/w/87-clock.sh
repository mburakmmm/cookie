#!/bin/sh
# Settable CLOCK_REALTIME and the RTC: date -s / settimeofday / clock_settime,
# permission and range checks, adjtimex, an absolute realtime sleep that
# follows a clock step, file times and /proc/stat btime after a step, and
# hwclock through /dev/rtc0. The clock is put back at the end.
mkdir -p /tmp/clk && cd /tmp/clk || exit 1
cat > c.c <<'C'
#define _GNU_SOURCE
#include <errno.h>
#include <pthread.h>
#include <stdio.h>
#include <string.h>
#include <sys/time.h>
#include <sys/timex.h>
#include <sys/wait.h>
#include <time.h>
#include <unistd.h>
static struct timespec target;
static double slept;
static void *sleeper(void *a) {
	struct timespec m0, m1;
	clock_gettime(CLOCK_MONOTONIC, &m0);
	int r = clock_nanosleep(CLOCK_REALTIME, TIMER_ABSTIME, &target, 0);
	clock_gettime(CLOCK_MONOTONIC, &m1);
	slept = (m1.tv_sec - m0.tv_sec) + (m1.tv_nsec - m0.tv_nsec) / 1e9;
	printf("abs sleep rc=%d\n", r);
	return 0;
}
#define E(x) printf("%s: %s\n", #x, (x) == 0 ? "ok" : strerror(errno))
int main(void) {
	struct timespec now, ts;
	clock_gettime(CLOCK_REALTIME, &now);
	struct timeval bad = {now.tv_sec, 1000000};
	E(settimeofday(&bad, 0));
	ts = (struct timespec){1, 0}; /* before the boot: below CLOCK_MONOTONIC */
	E(clock_settime(CLOCK_REALTIME, &ts));
	E(clock_settime(CLOCK_MONOTONIC, &now));
	ts = (struct timespec){now.tv_sec, 1000000000};
	E(clock_settime(CLOCK_REALTIME, &ts));
	struct timex tx = {0};
	int st = adjtimex(&tx);
	printf("adjtimex read: state=%s tick=%ld\n", st >= 0 ? "ok" : strerror(errno), tx.tick);
	tx = (struct timex){.modes = ADJ_TICK, .tick = 1};
	E(adjtimex(&tx) < 0 ? -1 : 0);
	/* adjtime: queue a 2 ms slew and read the remainder back. */
	struct timeval d = {0, 2000}, left;
	E(adjtime(&d, 0));
	E(adjtime(0, &left));
	printf("adjtime pending: %s\n", left.tv_usec > 0 && left.tv_usec <= 2000 ? "yes" : "no");
	d = (struct timeval){0, 0};
	adjtime(&d, 0);
	/* An absolute sleep 100 s ahead ends when the clock is stepped past it. */
	clock_gettime(CLOCK_REALTIME, &now);
	target = (struct timespec){now.tv_sec + 100, 0};
	pthread_t th;
	pthread_create(&th, 0, sleeper, 0);
	usleep(300000);
	ts = (struct timespec){now.tv_sec + 200, 0};
	E(clock_settime(CLOCK_REALTIME, &ts));
	pthread_join(th, 0);
	printf("abs sleep ended on the step: %s\n", slept < 5 ? "yes" : "no");
	struct timespec n2;
	clock_gettime(CLOCK_REALTIME, &n2);
	printf("clock follows the step: %s\n", n2.tv_sec >= now.tv_sec + 200 && n2.tv_sec < now.tv_sec + 210 ? "yes" : "no");
	struct timeval tv;
	gettimeofday(&tv, 0);
	printf("gettimeofday agrees: %s\n", tv.tv_sec - n2.tv_sec < 2 ? "yes" : "no");
	ts = (struct timespec){now.tv_sec + 1, 0}; /* put back (about 1 s of real time passed) */
	E(clock_settime(CLOCK_REALTIME, &ts));
	if (fork() == 0) {
		setuid(65534);
		E(clock_settime(CLOCK_REALTIME, &ts));
		E(settimeofday(&tv, 0));
		tx = (struct timex){.modes = ADJ_FREQUENCY};
		E(adjtimex(&tx) < 0 ? -1 : 0);
		tx = (struct timex){0};
		E(adjtimex(&tx) < 0 ? -1 : 0);
		_exit(0);
	}
	wait(0);
	return 0;
}
C
gcc -O2 c.c -o c -lpthread 2>&1 || exit 1
./c
# date -s, file times and btime after a step.
t0=$(date +%s)
b0=$(awk '/^btime/{print $2}' /proc/stat)
date -s @2000000000 >/dev/null && echo "date -s: ok"
touch f
m=$(stat -c %Y f); n=$(date +%s); b1=$(awk '/^btime/{print $2}' /proc/stat)
[ "$m" -ge 2000000000 ] && [ "$m" -lt 2000000010 ] && echo "new file mtime follows: yes" || echo "new file mtime: $m"
[ "$n" -ge 2000000000 ] && [ "$n" -lt 2000000010 ] && echo "date follows: yes" || echo "date: $n"
[ $((b1 - b0)) -gt $((2000000000 - t0 - 10)) ] && echo "btime moves with the step: yes" || echo "btime: $b0 -> $b1"
date -s @$((t0 + 1)) >/dev/null
# hwclock through /dev/rtc0 (the RTC keeps UTC).
ls -l /dev/rtc0 | awk '{print "rtc0:", $1}'
hwclock -r -u >/dev/null 2>&1 && echo "hwclock -r: ok" || echo "hwclock -r: failed"
r=$(python3 -c "
import calendar, fcntl, struct
with open('/dev/rtc0', 'rb') as f:
    t = struct.unpack('9i', fcntl.ioctl(f, 0x80247009, bytes(36)))  # RTC_RD_TIME
print(calendar.timegm((t[5] + 1900, t[4] + 1, t[3], t[2], t[1], t[0])))")
s=$(date +%s)
[ -n "$r" ] && [ $((s - r)) -le 3 ] && [ $((r - s)) -le 3 ] && echo "rtc near the system clock: yes" || echo "rtc: '$r' vs $s"
hwclock -w -u && echo "hwclock -w: ok"
hwclock -s -u && echo "hwclock -s: ok"
s2=$(date +%s)
[ $((s2 - s)) -le 3 ] && [ $((s - s2)) -le 3 ] && echo "clock after hwclock -s: unchanged" || echo "after -s: $s -> $s2"
su nobody -s /bin/sh -c 'hwclock -r -u' >/dev/null 2>&1 && echo "rtc0 as nobody: readable" || echo "rtc0 as nobody: denied"
