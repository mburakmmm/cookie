/* ext2 data paths: large files through single and double indirect blocks,
 * holes, O_APPEND, pwrite, ftruncate, MAP_SHARED writes + msync, unlinked
 * open files, rename over, fsync, statfs, ENOSPC and EROFS. Run as
 *   diskio write DIR | verify DIR | again DIR   (one boot each) */
#include <errno.h>
#include <fcntl.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/mman.h>
#include <sys/mount.h>
#include <sys/stat.h>
#include <sys/statfs.h>
#include <unistd.h>
static int fails;
#define T(n, c) do { int ok_ = (c); if (!ok_) fails++; printf("T %s %s\n", n, ok_ ? "PASS" : "FAIL"); if (!ok_) printf("  errno=%d\n", errno); } while (0)
static char path[256];
static const char *P(const char *dir, const char *n) { snprintf(path, sizeof path, "%s/%s", dir, n); return path; }
static unsigned char pat(long i) { unsigned long x = i * 2654435761UL; return (unsigned char)(x >> 13); }
static int check_big(const char *f, long size) {
	int fd = open(f, O_RDONLY); if (fd < 0) return 0;
	static unsigned char b[65536]; long off = 0; ssize_t n; int ok = 1;
	while ((n = read(fd, b, sizeof b)) > 0) { for (ssize_t i = 0; i < n; i++) if (b[i] != pat(off + i)) ok = 0; off += n; }
	close(fd); return ok && off == size;
}
int main(int argc, char **argv) {
	if (argc < 3) return 2;
	const char *m = argv[1], *d = argv[2];
	long big = 6L << 20; /* 6 MiB: past the 4 MiB single-indirect range (4 KiB blocks) */
	if (!strcmp(m, "write")) {
		int fd = open(P(d, "big"), O_CREAT | O_TRUNC | O_WRONLY, 0644);
		static unsigned char b[65536];
		for (long off = 0; off < big; off += sizeof b) { for (long i = 0; i < (long)sizeof b; i++) b[i] = pat(off + i); write(fd, b, sizeof b); }
		T("fsync", fsync(fd) == 0); close(fd);
		T("big-readback", check_big(P(d, "big"), big));
		fd = open(P(d, "holes"), O_CREAT | O_RDWR, 0644);
		T("pwrite-hole", pwrite(fd, "end", 3, 5L << 20) == 3);
		char z[4] = {1, 1, 1, 1}; pread(fd, z, 4, 4096); T("hole-reads-zero", !z[0] && !z[3]);
		close(fd);
		fd = open(P(d, "log"), O_CREAT | O_WRONLY | O_APPEND, 0600);
		write(fd, "one\n", 4); write(fd, "two\n", 4); close(fd);
		fd = open(P(d, "shared"), O_CREAT | O_RDWR, 0644);
		ftruncate(fd, 8192);
		char *s = mmap(0, 8192, PROT_READ | PROT_WRITE, MAP_SHARED, fd, 0);
		T("mmap-shared", s != MAP_FAILED);
		strcpy(s, "written-through-mmap"); strcpy(s + 4096, "second-page");
		T("msync", msync(s, 8192, MS_SYNC) == 0);
		char rb[32] = {0}; pread(fd, rb, 20, 0); T("shared-visible-to-read", !memcmp(rb, "written-through-mmap", 20));
		munmap(s, 8192); close(fd);
		fd = open(P(d, "ro-map"), O_CREAT | O_RDWR, 0644); write(fd, "x", 1); close(fd);
		fd = open(P(d, "ro-map"), O_RDONLY);
		errno = 0; T("mmap-shared-write-on-rdonly-eacces", mmap(0, 4096, PROT_WRITE, MAP_SHARED, fd, 0) == MAP_FAILED && errno == EACCES);
		close(fd);
		fd = open(P(d, "tmp.new"), O_CREAT | O_WRONLY, 0644); write(fd, "new\n", 4); close(fd);
		fd = open(P(d, "target"), O_CREAT | O_WRONLY, 0644); write(fd, "old\n", 4); close(fd);
		char a[256], bb[256]; snprintf(a, sizeof a, "%s/tmp.new", d); snprintf(bb, sizeof bb, "%s/target", d);
		T("rename-replace", rename(a, bb) == 0);
		fd = open(P(d, "doomed"), O_CREAT | O_RDWR, 0644); write(fd, "still here", 10);
		unlink(P(d, "doomed")); char dd[16] = {0}; pread(fd, dd, 10, 0);
		T("unlinked-open-readable", !strcmp(dd, "still here")); close(fd);
		errno = 0; T("exdev", link(P(d, "target"), "/tmp/x") == -1 && errno == EXDEV);
		struct statfs sf; T("statfs-ext2", statfs(d, &sf) == 0 && sf.f_type == 0xEF53 && sf.f_bsize == 4096);
	} else if (!strcmp(m, "verify")) {
		T("big-persisted", check_big(P(d, "big"), big));
		struct stat st; T("hole-size", stat(P(d, "holes"), &st) == 0 && st.st_size == (5L << 20) + 3 && st.st_blocks < 64);
		char b[64] = {0}; int fd = open(P(d, "log"), O_RDONLY); read(fd, b, sizeof b - 1); close(fd);
		T("append-persisted", !strcmp(b, "one\ntwo\n"));
		fd = open(P(d, "shared"), O_RDONLY); memset(b, 0, sizeof b); pread(fd, b, 20, 0); char c[12] = {0}; pread(fd, c, 11, 4096); close(fd);
		T("mmap-write-persisted", !strcmp(b, "written-through-mmap") && !strcmp(c, "second-page"));
		fd = open(P(d, "target"), O_RDONLY); memset(b, 0, sizeof b); read(fd, b, 63); close(fd);
		T("rename-persisted", !strcmp(b, "new\n"));
		T("unlinked-gone", access(P(d, "doomed"), F_OK) == -1);
		fd = open(P(d, "big"), O_WRONLY); T("ftruncate-shrink", ftruncate(fd, 5000) == 0); close(fd);
		/* fill the disk: ENOSPC, then free it again */
		fd = open(P(d, "fill"), O_CREAT | O_WRONLY | O_TRUNC, 0644);
		static char z[1 << 16]; long w = 0; ssize_t n; errno = 0;
		while ((n = write(fd, z, sizeof z)) > 0) { w += n; if (w > (1L << 30)) break; }
		int fsync_rc = fsync(fd);
		T("enospc", (n < 0 && errno == ENOSPC) || (fsync_rc < 0 && errno == ENOSPC));
		close(fd); T("unlink-fill", unlink(P(d, "fill")) == 0); sync();
	} else {
		struct stat st; T("truncate-persisted", stat(P(d, "big"), &st) == 0 && st.st_size == 5000);
		T("space-freed", access(P(d, "fill"), F_OK) == -1);
		T("remount-ro", mount("/dev/vda", d, "ext2", MS_REMOUNT | MS_RDONLY, 0) == 0);
		errno = 0; T("erofs", open(P(d, "x"), O_CREAT | O_WRONLY, 0644) == -1 && errno == EROFS);
		T("remount-rw", mount("/dev/vda", d, "ext2", MS_REMOUNT, 0) == 0);
	}
	printf("DISKIO %s DONE fails=%d\n", m, fails);
	return fails != 0;
}
