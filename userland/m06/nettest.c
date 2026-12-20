/* Sockets over the Cookie network stack (and on Linux 6.12 for the diff):
 * a host peer reached through QEMU guestfwd, in-guest TCP server/client on
 * 10.0.2.15 and 127.0.0.1, UDP + DNS through the musl resolver, AF_UNIX,
 * epoll on sockets, non-blocking connect, negative cases. */
#include <arpa/inet.h>
#include <errno.h>
#include <fcntl.h>
#include <netdb.h>
#include <netinet/in.h>
#include <stddef.h>
#include <netinet/tcp.h>
#include <poll.h>
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/epoll.h>
#include <sys/socket.h>
#include <sys/un.h>
#include <sys/wait.h>
#include <unistd.h>
#include <time.h>
static int fails;
static long t0ms;
static long nowms(void) { struct timespec ts; clock_gettime(CLOCK_MONOTONIC, &ts); return ts.tv_sec * 1000 + ts.tv_nsec / 1000000; }
#define TIMING(what) do { printf("TIMING %s %ld ms\n", what, nowms() - t0ms); fflush(stdout); t0ms = nowms(); } while (0)
#define T(n, c) do { int ok_ = (c); if (!ok_) fails++; printf("T %s %s\n", n, ok_ ? "PASS" : "FAIL"); if (!ok_) printf("  errno=%d (%s)\n", errno, strerror(errno)); fflush(stdout); } while (0)
#define ERR(n, call, e) do { errno = 0; long r_ = (long)(call); T(n, r_ == -1 && errno == (e)); } while (0)
static struct sockaddr_in sin4(const char *ip, int port) {
	struct sockaddr_in a = { .sin_family = AF_INET, .sin_port = htons(port) };
	inet_pton(AF_INET, ip, &a.sin_addr); return a;
}
static unsigned char pat(long i) { return (unsigned char)(i * 131 + (i >> 9)); }
static int echo_roundtrip(const char *ip, int port, long size) {
	int s = socket(AF_INET, SOCK_STREAM, 0);
	struct sockaddr_in a = sin4(ip, port);
	if (connect(s, (struct sockaddr *)&a, sizeof a)) { close(s); return -1; }
	pid_t w = fork();
	if (w == 0) { /* writer */
		static unsigned char b[16384];
		for (long off = 0; off < size; off += sizeof b) { for (int i = 0; i < (int)sizeof b; i++) b[i] = pat(off + i); write(s, b, sizeof b); }
		shutdown(s, SHUT_WR); _exit(0);
	}
	static unsigned char b[16384]; long got = 0; ssize_t n; int ok = 1;
	while ((n = read(s, b, sizeof b)) > 0) { for (ssize_t i = 0; i < n; i++) if (b[i] != pat(got + i)) ok = 0; got += n; }
	waitpid(w, 0, 0); close(s);
	return ok && got == size ? 0 : 1;
}
int main(int argc, char **argv) {
	signal(SIGPIPE, SIG_IGN);
	long big = argc > 1 ? atol(argv[1]) : 256 * 1024;
	t0ms = nowms();
	/* 1. host peer (guestfwd 10.0.2.100:7 -> cat; :13 -> a banner) */
	T("peer-echo-roundtrip", echo_roundtrip("10.0.2.100", 7, big) == 0);
	TIMING("echo");
	{
		int s = socket(AF_INET, SOCK_STREAM, 0); struct sockaddr_in a = sin4("10.0.2.100", 13);
		T("peer-banner-connect", connect(s, (struct sockaddr *)&a, sizeof a) == 0);
		char b[64] = {0}; int n = 0, r; while ((r = read(s, b + n, sizeof b - 1 - n)) > 0) n += r;
		printf("banner: %s", b); close(s);
	}
	TIMING("banner");
	/* 2. non-blocking connect to a port nobody serves: in progress, then
	 * whatever the peer (slirp) does, within 3 s */
	{
		int s = socket(AF_INET, SOCK_STREAM | SOCK_NONBLOCK, 0); struct sockaddr_in a = sin4("10.0.2.100", 9);
		errno = 0; int r = connect(s, (struct sockaddr *)&a, sizeof a);
		T("nonblock-connect-einprogress", r == -1 && errno == EINPROGRESS);
		struct pollfd p = { s, POLLOUT, 0 }; int pr = poll(&p, 1, 3000);
		int err = 0; socklen_t el = sizeof err; getsockopt(s, SOL_SOCKET, SO_ERROR, &err, &el);
		printf("unserved-port: poll=%d so_error=%s\n", pr, err ? strerror(err) : "0"); close(s);
	}
	TIMING("nonblock-connect");
	/* 3. in-guest server, clients over eth0 address and loopback */
	int ls = socket(AF_INET, SOCK_STREAM | SOCK_CLOEXEC, 0); int one = 1;
	T("so-reuseaddr", setsockopt(ls, SOL_SOCKET, SO_REUSEADDR, &one, sizeof one) == 0);
	struct sockaddr_in any = sin4("0.0.0.0", 8080);
	T("bind", bind(ls, (struct sockaddr *)&any, sizeof any) == 0);
	T("listen", listen(ls, 8) == 0);
	{ int d = socket(AF_INET, SOCK_STREAM, 0); ERR("bind-eaddrinuse", bind(d, (struct sockaddr *)&any, sizeof any), EADDRINUSE); close(d); }
	int ep = epoll_create1(0); struct epoll_event ev = { .events = EPOLLIN, .data.fd = ls };
	epoll_ctl(ep, EPOLL_CTL_ADD, ls, &ev);
	const char *targets[] = { "10.0.2.15", "127.0.0.1" };
	for (int i = 0; i < 2; i++) {
		pid_t c = fork();
		if (c == 0) {
			int s = socket(AF_INET, SOCK_STREAM, 0); struct sockaddr_in a = sin4(targets[i], 8080);
			if (connect(s, (struct sockaddr *)&a, sizeof a)) _exit(2);
			int nd = 1; setsockopt(s, IPPROTO_TCP, TCP_NODELAY, &nd, sizeof nd);
			write(s, "ping", 4); char b[8] = {0}; read(s, b, 4); _exit(strcmp(b, "pong") ? 3 : 0);
		}
		struct epoll_event out; T(i ? "epoll-listen-ready-lo" : "epoll-listen-ready", epoll_wait(ep, &out, 1, 5000) == 1 && out.data.fd == ls);
		struct sockaddr_in peer; socklen_t pl = sizeof peer;
		int cs = accept4(ls, (struct sockaddr *)&peer, &pl, SOCK_CLOEXEC);
		char pip[16]; inet_ntop(AF_INET, &peer.sin_addr, pip, sizeof pip);
		printf("accepted from %s\n", pip);
		char b[8] = {0}; read(cs, b, 4); write(cs, "pong", 4);
		int st; waitpid(c, &st, 0);
		T(i ? "loopback-exchange" : "eth0-exchange", WIFEXITED(st) && WEXITSTATUS(st) == 0 && !strcmp(b, "ping"));
		char eofb; T("eof-after-peer-exit", read(cs, &eofb, 1) == 0);
		struct sockaddr_in me; socklen_t ml = sizeof me; getsockname(cs, (struct sockaddr *)&me, &ml);
		printf("getsockname port %d\n", ntohs(me.sin_port));
		close(cs);
	}
	TIMING("local-server");
	fcntl(ls, F_SETFL, O_NONBLOCK);
	ERR("accept-nonblock-eagain", accept(ls, 0, 0), EAGAIN);
	close(ls); close(ep);
	/* 4. UDP + DNS through the resolver */
	pid_t d = fork();
	if (d == 0) { execl("/tests/bin/dnsd", "dnsd", "3", (char *)0); _exit(127); }
	usleep(300000);
	struct addrinfo hints = { .ai_family = AF_INET, .ai_socktype = SOCK_STREAM }, *res = 0;
	int g = getaddrinfo("www.cookie.test", "80", &hints, &res);
	char ip[16] = "?"; if (!g) inet_ntop(AF_INET, &((struct sockaddr_in *)res->ai_addr)->sin_addr, ip, sizeof ip);
	T("dns-resolve", g == 0 && !strcmp(ip, "10.0.2.15")); printf("www.cookie.test -> %s\n", ip);
	g = getaddrinfo("nonexistent.example", "80", &hints, &res);
	T("dns-nxdomain", g == EAI_NONAME || g == EAI_FAIL);
	{ int u = socket(AF_INET, SOCK_DGRAM, 0); struct sockaddr_in a = sin4("127.0.0.1", 53);
	  unsigned char q[] = { 0x12, 0x34, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0, 1, 'x', 6, 'c','o','o','k','i','e', 4, 't','e','s','t', 0, 0, 1, 0, 1 };
	  sendto(u, q, sizeof q, 0, (struct sockaddr *)&a, sizeof a);
	  unsigned char r[512]; struct sockaddr_in f; socklen_t fl = sizeof f; ssize_t n = recvfrom(u, r, sizeof r, 0, (struct sockaddr *)&f, &fl);
	  T("udp-roundtrip", n == (ssize_t)sizeof q + 16 && r[0] == 0x12 && ntohs(f.sin_port) == 53); close(u); }
	waitpid(d, 0, 0);
	TIMING("dns-udp");
	/* 5. AF_UNIX */
	int sv[2]; T("socketpair", socketpair(AF_UNIX, SOCK_STREAM, 0, sv) == 0);
	write(sv[0], "unix", 4); char ub[8] = {0}; read(sv[1], ub, 4); T("socketpair-data", !strcmp(ub, "unix"));
	close(sv[0]); T("socketpair-eof", read(sv[1], ub, 1) == 0); close(sv[1]);
	{
		int s = socket(AF_UNIX, SOCK_STREAM, 0); struct sockaddr_un a = { .sun_family = AF_UNIX };
		strcpy(a.sun_path, "/tmp/cookie.sock"); unlink(a.sun_path);
		T("unix-bind", bind(s, (struct sockaddr *)&a, sizeof a) == 0 && listen(s, 4) == 0);
		pid_t c = fork();
		if (c == 0) { int x = socket(AF_UNIX, SOCK_STREAM, 0); connect(x, (struct sockaddr *)&a, sizeof a); write(x, "named", 5); _exit(0); }
		int cs = accept(s, 0, 0); char b[8] = {0}; read(cs, b, 5); waitpid(c, 0, 0);
		T("unix-named-stream", !strcmp(b, "named")); close(cs); close(s);
		struct sockaddr_un bad = { .sun_family = AF_UNIX }; strcpy(bad.sun_path, "/tmp/nobody.sock");
		int x = socket(AF_UNIX, SOCK_STREAM, 0); ERR("unix-connect-enoent", connect(x, (struct sockaddr *)&bad, sizeof bad), ENOENT); close(x);
		int dg = socket(AF_UNIX, SOCK_DGRAM, 0); struct sockaddr_un ab = { .sun_family = AF_UNIX }; memcpy(ab.sun_path, "\0cookie-abs", 11);
		T("unix-abstract-bind", bind(dg, (struct sockaddr *)&ab, offsetof(struct sockaddr_un, sun_path) + 11) == 0);
		int dc = socket(AF_UNIX, SOCK_DGRAM, 0);
		sendto(dc, "dgram", 5, 0, (struct sockaddr *)&ab, offsetof(struct sockaddr_un, sun_path) + 11);
		memset(b, 0, sizeof b); T("unix-abstract-dgram", recv(dg, b, sizeof b, 0) == 5 && !strcmp(b, "dgram"));
		close(dg); close(dc);
	}
	TIMING("unix");
	/* 6. negative cases */
	ERR("socket-bad-family-eafnosupport", socket(99, SOCK_STREAM, 0), EAFNOSUPPORT);
	ERR("enotsock", bind(0, (struct sockaddr *)&any, sizeof any), ENOTSOCK);
	{ int s = socket(AF_INET, SOCK_STREAM, 0);
	  ERR("bind-efault", bind(s, (struct sockaddr *)0x10, 16), EFAULT);
	  ERR("bind-short-einval", bind(s, (struct sockaddr *)&any, 4), EINVAL);
	  ERR("send-unconnected-epipe", send(s, "x", 1, MSG_NOSIGNAL), EPIPE);
	  ERR("getpeername-enotconn", getpeername(s, (struct sockaddr *)&any, &(socklen_t){16}), ENOTCONN);
	  ERR("sockopt-enoprotoopt", setsockopt(s, SOL_SOCKET, 9999, &one, sizeof one), ENOPROTOOPT);
	  close(s); }
	pid_t u = fork();
	if (u == 0) {
		setuid(1000); int s = socket(AF_INET, SOCK_STREAM, 0); struct sockaddr_in a = sin4("0.0.0.0", 80);
		errno = 0; int r = bind(s, (struct sockaddr *)&a, sizeof a);
		printf("T user-bind-port80-eacces %s\n", r == -1 && errno == EACCES ? "PASS" : "FAIL"); fflush(stdout); _exit(0);
	}
	waitpid(u, 0, 0);
	printf("NETTEST DONE fails=%d\n", fails);
	return fails != 0;
}
