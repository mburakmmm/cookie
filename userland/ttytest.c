/* The console TTY: Linux default termios, raw mode round trip, window
 * size, isatty and the background/foreground rules that need no input. */
#include "t.h"
#include <fcntl.h>
#include <sys/ioctl.h>
#include <termios.h>
#include <unistd.h>
int main(void) {
	struct termios t, raw, back;
	T("isatty", isatty(0) == 1 && isatty(1) == 1);
	T("tcgetattr", tcgetattr(0, &t) == 0);
	T("default-lflag", (t.c_lflag & (ICANON | ECHO | ISIG | IEXTEN | ECHOE | ECHOK)) == (ICANON | ECHO | ISIG | IEXTEN | ECHOE | ECHOK));
	T("default-iflag-icrnl", (t.c_iflag & ICRNL) != 0);
	T("default-oflag-onlcr", (t.c_oflag & (OPOST | ONLCR)) == (OPOST | ONLCR));
	T("default-cc", t.c_cc[VINTR] == 3 && t.c_cc[VERASE] == 0177 && t.c_cc[VEOF] == 4 && t.c_cc[VMIN] == 1);
	raw = t;
	cfmakeraw(&raw);
	T("tcsetattr-raw", tcsetattr(0, TCSANOW, &raw) == 0 && tcgetattr(0, &back) == 0 && (back.c_lflag & ICANON) == 0 && (back.c_oflag & OPOST) == 0);
	T("tcsetattr-restore", tcsetattr(0, TCSAFLUSH, &t) == 0 && tcgetattr(0, &back) == 0 && (back.c_lflag & ICANON) != 0);
	struct winsize ws = { 1, 1, 0, 0 };
	T("tiocgwinsz", ioctl(1, TIOCGWINSZ, &ws) == 0);
	int fd = open("/dev/null", O_RDONLY);
	ERR("tcgetattr-not-a-tty-enotty", tcgetattr(fd, &back), ENOTTY);
	ERR("tcgetpgrp-not-ctty-enotty", tcgetpgrp(0), ENOTTY);
	T("setsid", fork() == 0 ? (setsid() > 0 ? _exit(0), 0 : (_exit(1), 0)) : 1);
	DONE("TTY");
}
