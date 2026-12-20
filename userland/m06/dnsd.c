/* DNS fixture (UDP, 127.0.0.1:53): answers A queries for *.cookie.test with
 * 10.0.2.15 and NXDOMAIN otherwise; serves N queries then exits. */
#include <arpa/inet.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/socket.h>
#include <unistd.h>
int main(int argc, char **argv) {
	int n = argc > 1 ? atoi(argv[1]) : 4;
	int s = socket(AF_INET, SOCK_DGRAM, 0);
	struct sockaddr_in a = { .sin_family = AF_INET, .sin_port = htons(53) };
	inet_pton(AF_INET, "127.0.0.1", &a.sin_addr);
	if (bind(s, (struct sockaddr *)&a, sizeof a)) { perror("dnsd: bind"); return 1; }
	printf("dnsd ready\n"); fflush(stdout);
	while (n-- > 0) {
		unsigned char q[512], r[512]; struct sockaddr_in from; socklen_t fl = sizeof from;
		ssize_t len = recvfrom(s, q, sizeof q, 0, (struct sockaddr *)&from, &fl);
		if (len < 17) continue;
		char name[256] = {0}; int o = 12, p = 0;
		while (o < len && q[o]) { int l = q[o++]; if (p) name[p++] = '.'; memcpy(name + p, q + o, l); p += l; o += l; }
		o++;
		int qtype = q[o] << 8 | q[o + 1];
		int end = o + 4;
		memcpy(r, q, end);
		r[2] = 0x81; r[3] = 0x80; r[6] = r[7] = 0; r[8] = r[9] = r[10] = r[11] = 0;
		int match = strlen(name) >= 11 && !strcmp(name + strlen(name) - 11, "cookie.test");
		int rl = end;
		if (match && qtype == 1) {
			r[7] = 1;
			unsigned char ans[] = { 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 60, 0, 4, 10, 0, 2, 15 };
			memcpy(r + rl, ans, sizeof ans); rl += sizeof ans;
		} else if (!match) {
			r[3] = 0x83; /* NXDOMAIN */
		}
		sendto(s, r, rl, 0, (struct sockaddr *)&from, fl);
	}
	return 0;
}
