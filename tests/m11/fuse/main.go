// Command fuse serves a file system of its own through /dev/fuse and says
// what programs see of it. scripts/m11.py runs it as init on Cookie and on
// Linux, and compares.
package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

func no(err error) int {
	switch e := err.(type) {
	case nil:
		return 0
	case *os.PathError:
		return no(e.Err)
	case *os.LinkError:
		return no(e.Err)
	case *os.SyscallError:
		return no(e.Err)
	case syscall.Errno:
		return int(e)
	}
	return -1
}

// gone: Linux says ENODEV when the read starts after the end, and ECONNABORTED
// when it already had the last request in its hands: which one is chance.
func gone(e any) any {
	if s := fmt.Sprint(e); s == "19" || s == "103" {
		return "ENODEV or ECONNABORTED"
	}
	return e
}

func say(v ...any) { fmt.Println(append([]any{" "}, v...)...) }

const m = "/tmp/m"

func dev() int {
	fd, e := syscall.Open("/dev/fuse", syscall.O_RDWR|syscall.O_CLOEXEC, 0)
	if e != nil {
		say("BROKEN /dev/fuse", e)
	}
	return fd
}

func mount(fd int, more string) int {
	return no(syscall.Mount("prog", m, "fuse.test", syscall.MS_NOSUID|syscall.MS_NODEV, fmt.Sprintf("fd=%d,rootmode=40000,user_id=0,group_id=0%s", fd, more)))
}

func start(valid uint64, more string, set func(s *server)) *server {
	s := newServer(dev())
	s.valid = valid
	if set != nil {
		set(s)
	}
	if e := mount(s.fd, more); e != 0 {
		say("BROKEN mount", e)
	}
	go s.serve()
	return s
}

func (s *server) stop() {
	say("umount", no(syscall.Unmount(m, 0)))
	select {
	case e := <-s.ended:
		say("the server's read then gives", gone(e))
	case <-time.After(5 * time.Second):
		say("BROKEN: the server never hears of it")
		panic("so")
	}
	syscall.Close(s.fd)
}

func st(p string) string {
	var b syscall.Stat_t
	if e := syscall.Lstat(p, &b); e != nil {
		return fmt.Sprint("errno ", no(e))
	}
	return fmt.Sprintf("ino %d mode %o nlink %d %d:%d size %d blocks %d bs %d rdev %x a %d.%d m %d.%d", b.Ino, b.Mode, b.Nlink, b.Uid, b.Gid, b.Size, b.Blocks, b.Blksize, b.Rdev, b.Atim.Sec, b.Atim.Nsec, b.Mtim.Sec, b.Mtim.Nsec)
}

func ls(p string) string {
	l, e := os.ReadDir(p)
	var o []string
	for _, x := range l {
		o = append(o, x.Name()+"/"+x.Type().String()[:1])
	}
	return fmt.Sprint(o, " ", no(e))
}

func write(p, s string) int { return no(os.WriteFile(p, []byte(s), 0644)) }
func read(p string) string {
	b, e := os.ReadFile(p)
	return fmt.Sprintf("%q %d", b, no(e))
}

func mounting() {
	fmt.Println("mounting")
	fd := dev()
	b := make([]byte, 1<<16)
	_, e := syscall.Read(fd, b)
	say("read before", no(e))
	_, e = syscall.Write(fd, b[:16])
	say("write before", no(e))
	for _, o := range []string{"", "fd=99,rootmode=40000,user_id=0,group_id=0", fmt.Sprintf("fd=%d,rootmode=40000,user_id=0", fd), fmt.Sprintf("fd=%d,user_id=0,group_id=0", fd),
		"fd=1,rootmode=40000,user_id=0,group_id=0", fmt.Sprintf("fd=%d,rootmode=40000,user_id=0,group_id=0,nonsense", fd), fmt.Sprintf("fd=%d,rootmode=0,user_id=0,group_id=0", fd)} {
		say("mount with", strings.ReplaceAll(o, fmt.Sprintf("fd=%d,", fd), "fd=N,"), no(syscall.Mount("prog", m, "fuse", 0, o)))
	}
	say("mount", mount(fd, ",max_read=65536,allow_other,default_permissions"))
	say("the same line again", mount(fd, ""))
	_, e = syscall.Read(fd, b[:8000])
	say("a short read", no(e))
	n, e := syscall.Read(fd, b)
	say("hello", n, no(e), "op", le.Uint32(b[4:]), "version", le.Uint32(b[40:]), "node", le.Uint64(b[16:]))
	t, _ := os.ReadFile("/proc/mounts")
	for _, l := range strings.Split(string(t), "\n") {
		if strings.Contains(l, m) {
			say(l)
		}
	}
	_, e = syscall.Write(fd, []byte("0123456789abcdef"))
	say("nonsense written", no(e))
	le.PutUint32(b, 16)
	le.PutUint32(b[4:], 0)
	le.PutUint64(b[8:], 4242424242)
	_, e = syscall.Write(fd, b[:16])
	say("an answer to nothing", no(e))
	syscall.Close(fd)
	say("nobody serves it", st(m+"/x"))
	say("umount", no(syscall.Unmount(m, 0)))
}

func files(valid uint64) {
	fmt.Println("files, names hold for", valid)
	defer debug.SetGCPercent(debug.SetGCPercent(-1)) // (nor for one that waits for a page of a mapping)
	s := start(valid, "", nil)
	say(st(m))
	say(st(m + "/none"))
	say("write", write(m+"/a", "hello"), st(m+"/a"))
	say(read(m + "/a"))
	f, e := os.OpenFile(m+"/a", os.O_RDWR|os.O_APPEND, 0)
	say("append", no(e))
	f.WriteString(" world")
	o, _ := f.Seek(0, 2)
	say("end", o)
	b := make([]byte, 5)
	n, e := f.ReadAt(b, 6)
	say("pread", n, no(e), string(b))
	f.Close()
	f, e = os.OpenFile(m+"/a", os.O_RDWR|os.O_CREATE|os.O_EXCL, 0644)
	say("O_EXCL", no(e))
	f, _ = os.OpenFile(m+"/a", os.O_RDWR, 0)
	n, e = f.WriteAt([]byte("J"), 0)
	say("pwrite", n, no(e), read(m+"/a"))
	say("ftruncate", no(f.Truncate(3)), read(m+"/a"), no(f.Truncate(6)), read(m+"/a"))
	say("fsync", no(f.Sync()), "fallocate", no(syscall.Fallocate(int(f.Fd()), 0, 0, 10)), st(m+"/a"))
	say("mode 1", no(syscall.Fallocate(int(f.Fd()), 1, 0, 20)), "hole", no(syscall.Fallocate(int(f.Fd()), 3, 0, 4096)))
	var iov [2]syscall.Iovec
	x, y := []byte("one"), []byte("-two")
	iov[0], iov[1] = syscall.Iovec{Base: &x[0], Len: 3}, syscall.Iovec{Base: &y[0], Len: 4}
	f.Seek(0, 0)
	r, _, en := syscall.Syscall(syscall.SYS_WRITEV, f.Fd(), uintptr(unsafe.Pointer(&iov[0])), 2)
	say("writev", r, int(en), read(m+"/a"))
	f.Close()
	say("O_TRUNC", write(m+"/a", "new"), read(m+"/a"), st(m+"/a"))
	say("truncate", no(os.Truncate(m+"/a", 1)), read(m+"/a"), no(os.Truncate(m, 0)))
	// more than one request holds
	big := make([]byte, 700001)
	for i := range big {
		big[i] = byte(i * 7 >> 3)
	}
	say("big", no(os.WriteFile(m+"/big", big, 0600)))
	g, e := os.ReadFile(m + "/big")
	say("back", no(e), len(g), sha256.Sum256(g) == sha256.Sum256(big))
	f, _ = os.Open(m + "/big")
	p, e := syscall.Mmap(int(f.Fd()), 0, len(big), syscall.PROT_READ, syscall.MAP_PRIVATE)
	say("mapped", no(e), e == nil && bytes.Equal(p, big))
	if e == nil {
		syscall.Munmap(p)
	}
	p, e = syscall.Mmap(int(f.Fd()), 4096, 8192, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE)
	if e == nil {
		p[1] = 9
		say("private", p[1], p[2] == big[4098])
		syscall.Munmap(p)
	}
	out, _ := os.Create("/tmp/out")
	k, e := syscall.Sendfile(int(out.Fd()), int(f.Fd()), nil, 100000)
	say("sendfile from", k, no(e))
	out.Close()
	in, _ := os.Open("/tmp/out")
	to, _ := os.Create(m + "/copy")
	k, e = syscall.Sendfile(int(to.Fd()), int(in.Fd()), nil, 100000)
	say("sendfile to", k, no(e))
	to.Close()
	f.Close()
	g, _ = os.ReadFile(m + "/copy")
	say(bytes.Equal(g, big[:100000]))
	// names
	say("mkdir", no(os.Mkdir(m+"/d", 0750)), no(os.Mkdir(m+"/d", 0750)), st(m+"/d"))
	say("inside", write(m+"/d/x", "x"), "rmdir", no(syscall.Rmdir(m+"/d")), "unlink", no(syscall.Unlink(m+"/d")), "rmdir of a file", no(syscall.Rmdir(m+"/d/x")))
	say("not a directory", no(os.Mkdir(m+"/a/b", 0755)), st(m+"/a/b"))
	say("rename", no(os.Rename(m+"/d/x", m+"/y")), st(m+"/d/x"), read(m+"/y"))
	say("over another", no(os.Rename(m+"/y", m+"/a")), read(m+"/a"), st(m+"/y"))
	say("into itself", no(syscall.Rename(m+"/d", m+"/d/e")), "to elsewhere", no(syscall.Rename(m+"/a", "/tmp/a")))
	write(m+"/p", "p")
	write(m+"/q", "q")
	say("no replace", rename2(m+"/p", m+"/q", 1), rename2(m+"/p", m+"/p2", 1), "exchange", rename2(m+"/p2", m+"/q", 2), read(m+"/p2"), read(m+"/q"), rename2(m+"/q", m+"/none", 2))
	say("symlink", no(os.Symlink("q", m+"/s")), no(os.Symlink("q", m+"/s")), st(m+"/s"), read(m+"/s"))
	l, e := os.Readlink(m + "/s")
	say(l, no(e), "loop", no(os.Symlink("l", m+"/l")), read(m+"/l"))
	os.Symlink("/tmp/out", m+"/away")
	g, e = os.ReadFile(m + "/away")
	say("out of it", len(g), no(e))
	say("link", no(os.Link(m+"/q", m+"/q2")), st(m+"/q"), st(m+"/q2"), "elsewhere", no(os.Link(m+"/q", "/tmp/q")))
	say("mknod", no(syscall.Mkfifo(m+"/pipe", 0640)), no(syscall.Mknod(m+"/null", syscall.S_IFCHR|0666, 1<<8|3)), st(m+"/pipe"), st(m+"/null"))
	_, e = os.Open(m + "/null")
	say("a device on nodev", no(e))
	say("chmod", no(os.Chmod(m+"/q", 0400)), "chown", no(os.Chown(m+"/q", 12, 34)), "utimes", no(os.Chtimes(m+"/q", time.Unix(5, 6000), time.Unix(7, 8000))), st(m+"/q"))
	say("only one time", utimens(m+"/q", 0, 1<<30-2, 11, 12), st(m+"/q"))
	say(ls(m), ls(m+"/d"))
	// open and gone
	f, _ = os.Open(m + "/q2")
	say("unlink", no(os.Remove(m+"/q2")), no(os.Remove(m+"/q")))
	n, e = f.Read(b)
	var fs syscall.Stat_t
	say("still read", n, no(e), string(b[:n]), "nlink", no(syscall.Fstat(int(f.Fd()), &fs)), fs.Nlink)
	f.Close()
	time.Sleep(200 * time.Millisecond)
	s.Lock()
	left := 0
	for _, x := range s.nodes {
		if x.gone {
			left++
		}
	}
	say("gone and not forgotten", left)
	s.Unlock()
	// where one is
	say("chdir", no(os.Chdir(m+"/d")))
	wd, e := syscall.Getwd()
	say(wd, no(e), read("../p2"))
	say("busy", no(syscall.Unmount(m, 0)))
	os.Chdir("/")
	var sf syscall.Statfs_t
	say("statfs", no(syscall.Statfs(m, &sf)), fmt.Sprintf("%x", sf.Type), sf.Bsize, sf.Frsize, sf.Blocks, sf.Bfree, sf.Bavail, sf.Files, sf.Ffree, sf.Namelen, fmt.Sprintf("%x", sf.Flags))
	say("errors", st(m+"/broken"), read(m+"/broken"), write(m+"/broken", ""), st(m+"/broken/x"), st(m+"/"+strings.Repeat("n", 256)))
	s.stop()
}

func rename2(a, b string, flags uintptr) int {
	x, _ := syscall.BytePtrFromString(a)
	y, _ := syscall.BytePtrFromString(b)
	at := -100
	_, _, e := syscall.Syscall6(nrRenameat2, uintptr(at), uintptr(unsafe.Pointer(x)), uintptr(at), uintptr(unsafe.Pointer(y)), flags, 0)
	return int(e)
}

func utimens(p string, as, an, ms, mn int64) int {
	x, _ := syscall.BytePtrFromString(p)
	t := [4]int64{as, an, ms, mn}
	at := -100
	_, _, e := syscall.Syscall6(syscall.SYS_UTIMENSAT, uintptr(at), uintptr(unsafe.Pointer(x)), uintptr(unsafe.Pointer(&t)), 0, 0, 0)
	return int(e)
}

func listing() {
	fmt.Println("a large directory")
	s := start(1, "", nil)
	s.Lock()
	for i := range 3000 {
		s.make(s.root, fmt.Sprintf("a-rather-long-name-%05d", i), syscall.S_IFREG|0644, make([]byte, 40))
	}
	s.Unlock()
	d, _ := os.Open(m)
	l, e := d.Readdirnames(-1)
	sort.Strings(l)
	say(len(l), no(e), l[0], l[len(l)-1])
	d.Seek(0, 0)
	l, e = d.Readdirnames(5)
	say("again", l, no(e))
	b := make([]byte, 20)
	n, e := syscall.ReadDirent(int(d.Fd()), b)
	say("too small", n, no(e))
	d.Close()
	s.stop()
}

// as runs f on a thread of its own as another user.
func as(uid, gid int, f func()) {
	done := make(chan bool)
	go func() {
		runtime.LockOSThread() // (never unlocked: the thread ends)
		syscall.RawSyscall(syscall.SYS_SETGROUPS, 0, 0, 0)
		syscall.RawSyscall(syscall.SYS_SETRESGID, uintptr(gid), uintptr(gid), uintptr(gid))
		syscall.RawSyscall(syscall.SYS_SETRESUID, uintptr(uid), uintptr(uid), uintptr(uid))
		f()
		done <- true
	}()
	<-done
}

func rights() {
	for _, o := range []string{"", ",default_permissions", ",allow_other", ",allow_other,default_permissions"} {
		fmt.Println("rights", o)
		s := start(0, o, nil)
		write(m+"/secret", "s")
		os.Chmod(m+"/secret", 0600)
		write(m+"/locked", "locked")
		os.Mkdir(m+"/closed", 0700)
		os.Mkdir(m+"/open", 0777)
		os.Chmod(m+"/open", 01777)
		write(m+"/open/roots", "")
		write(m+"/plain", "p")
		say("root", no(syscall.Access(m+"/locked", 2)), no(syscall.Access(m+"/secret", 1)), no(syscall.Access(m+"/plain", 4)))
		as(1000, 1000, func() {
			say("other", st(m), st(m+"/plain"), read(m+"/secret"), write(m+"/plain", "x"))
			say(no(syscall.Access(m+"/secret", 4)), no(syscall.Access(m+"/locked", 2)), no(syscall.Access(m+"/plain", 1)), no(syscall.Access(m, 0)))
			say(write(m+"/open/mine", "m"), st(m+"/open/mine"), write(m+"/closed/x", "x"), no(os.Mkdir(m+"/new", 0755)))
			say(no(syscall.Unlink(m+"/open/roots")), no(os.Chmod(m+"/plain", 0777)), no(os.Chown(m+"/plain", 1000, 1000)), no(syscall.Chdir(m+"/closed")), ls(m+"/closed"))
			syscall.Chdir("/")
			var f syscall.Statfs_t
			say("statfs", no(syscall.Statfs(m, &f)), f.Blocks)
		})
		syscall.Chdir("/")
		s.stop()
	}
}

func notices() {
	fmt.Println("notices, names hold for an hour")
	s := start(3600, "", nil)
	write(m+"/a", "a")
	write(m+"/b", "b")
	st(m + "/a")
	st(m + "/b")
	s.Lock()
	a, b := s.root.kids["a"], s.root.kids["b"]
	s.drop(s.root, "a")
	b.data = []byte("much longer")
	s.Unlock()
	say("as remembered", st(m+"/a"), st(m+"/b"))
	name := func(n string) []byte {
		q := make([]byte, 16)
		le.PutUint64(q, 1)
		le.PutUint32(q[8:], uint32(len(n)))
		return append(q, n+"\x00"...)
	}
	say("told", s.notify(3, name("a")), st(m+"/a"), s.notify(3, name("never")))
	i := make([]byte, 24)
	le.PutUint64(i, b.id)
	say("told", s.notify(2, i), st(m+"/b"))
	le.PutUint64(i, 777)
	say("of nothing", s.notify(2, i), s.notify(99, i), s.notify(2, i[:8]))
	_ = a
	d := make([]byte, 24)
	le.PutUint64(d, 1)
	le.PutUint64(d[8:], b.id)
	le.PutUint32(d[16:], 1)
	s.Lock()
	s.drop(s.root, "b")
	s.Unlock()
	say("deleted", s.notify(6, append(d, "b\x00"...)), st(m+"/b"))
	s.stop()
}

func lacking() {
	fmt.Println("a server that knows little")
	s := start(0, "", func(s *server) {
		s.maxW, s.flags = 5000, 0
		for _, op := range []uint32{17, 20, 25, 34, 35, 43, 45} {
			s.refuse[op] = 38
		}
	})
	say("create", write(m+"/a", strings.Repeat("0123456789", 2000)), st(m+"/a"))
	b, e := os.ReadFile(m + "/a")
	say(len(b), no(e), "trunc", write(m+"/a", "x"), read(m+"/a"))
	f, _ := os.OpenFile(m+"/a", os.O_RDWR, 0)
	say("fsync", no(f.Sync()), "fallocate", no(syscall.Fallocate(int(f.Fd()), 0, 0, 10)), "close", no(f.Close()), "access", no(syscall.Access(m+"/a", 2)))
	say("rename", no(os.Rename(m+"/a", m+"/b")), "exchange", rename2(m+"/b", m+"/b", 2), rename2(m+"/b", m+"/c", 1))
	var sf syscall.Statfs_t
	say("statfs", no(syscall.Statfs(m, &sf)))
	s.stop()
	fmt.Println("a server that fails")
	s = start(0, "", nil)
	write(m+"/a", "abc")
	os.Mkdir(m+"/d", 0755)
	s.Lock()
	for _, op := range []uint32{4, 8, 9, 10, 11, 12, 13, 15, 16, 25, 28, 35} {
		s.refuse[op] = 28
	}
	s.Unlock()
	f, _ = os.OpenFile(m+"/a", os.O_RDWR, 0)
	n, e := f.Write([]byte("x"))
	say("write", n, no(e))
	n, e = f.Read(b)
	say("read", max(n, 0), no(e), "close", no(f.Close()))
	say(no(os.Chmod(m+"/a", 0)), no(os.Mkdir(m+"/e", 0755)), no(syscall.Unlink(m+"/a")), no(syscall.Rmdir(m+"/d")), no(os.Rename(m+"/a", m+"/b")), no(os.Link(m+"/a", m+"/b")), write(m+"/new", ""), ls(m))
	say(st(m+"/a"), st(m+"/d"))
	s.stop()
}

func waiting() {
	fmt.Println("waiting")
	s := start(0, "", nil)
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGUSR1)
	res := make(chan string)
	tid := make(chan int, 1)
	go func() {
		runtime.LockOSThread()
		tid <- syscall.Gettid()
		var b syscall.Stat_t
		t := time.Now()
		p, _ := syscall.BytePtrFromString(m + "/slow")
		_, _, e := syscall.Syscall6(nrNewfstatat, ^uintptr(99), uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&b)), 0, 0, 0)
		res <- fmt.Sprint("errno ", int(e), " soon ", time.Since(t) < 2*time.Second)
	}()
	id := <-tid
	time.Sleep(300 * time.Millisecond)
	say("meanwhile", st(m))
	syscall.Tgkill(syscall.Getpid(), id, syscall.SIGUSR1)
	say("interrupted", <-res)
	s.Lock()
	say("the server was told", s.ops[36] > 0)
	s.Unlock()
	// a program that ends while it waits
	p := exec.Command("/proc/self/exe", "stat", m+"/slow2")
	p.Start()
	time.Sleep(300 * time.Millisecond)
	t := time.Now()
	p.Process.Kill()
	p.Wait()
	say("killed", p.ProcessState, time.Since(t) < 2500*time.Millisecond)
	// signals before the server has the request: one that ends the process
	// gives it up, others do not
	stuck := func() {
		s.Lock()
		go syscall.Statfs(m, new(syscall.Statfs_t)) // the server stops at this one
		time.Sleep(300 * time.Millisecond)
	}
	stuck()
	p = exec.Command("/proc/self/exe", "stat", m+"/slow3")
	p.Start()
	time.Sleep(500 * time.Millisecond)
	t = time.Now()
	p.Process.Kill()
	p.Wait()
	say("ended before", p.ProcessState, time.Since(t) < 2*time.Second)
	s.Unlock()
	write(m+"/w", "abc")
	fd, _ := syscall.Open(m+"/w", syscall.O_RDONLY, 0)
	stuck()
	told, flushed := s.ops[36], s.ops[25]
	go func() {
		runtime.LockOSThread()
		tid <- syscall.Gettid()
		_, _, e := syscall.Syscall(syscall.SYS_CLOSE, uintptr(fd), 0, 0)
		res <- fmt.Sprint("errno ", int(e))
	}()
	id = <-tid
	time.Sleep(300 * time.Millisecond)
	syscall.Tgkill(syscall.Getpid(), id, syscall.SIGUSR1)
	time.Sleep(300 * time.Millisecond)
	s.Unlock()
	say("a signal before", <-res)
	time.Sleep(100 * time.Millisecond)
	s.Lock()
	say("flushed", s.ops[25]-flushed, "told", s.ops[36] > told)
	s.Unlock()
	signal.Reset(syscall.SIGUSR1)
	s.stop()
}

func ending() {
	fmt.Println("a server that ends")
	s := start(0, "", nil)
	write(m+"/a", "abc")
	f, _ := os.Open(m + "/a")
	res := make(chan string)
	go func() { res <- st(m + "/slow") }()
	time.Sleep(300 * time.Millisecond)
	s.Lock()
	s.quit = true // at the next question
	s.Unlock()
	go syscall.Statfs(m, new(syscall.Statfs_t))
	select {
	case r := <-res:
		say("who waited", r)
	case <-time.After(5 * time.Second):
		say("who waited: still does")
	}
	time.Sleep(200 * time.Millisecond)
	n, e := f.Read(make([]byte, 5))
	say("read", max(n, 0), no(e), st(m+"/a"), ls(m))
	f.Close()
	say("umount", no(syscall.Unmount(m, 0)))

	fmt.Println("taken off while it is used")
	s = start(0, "", nil)
	write(m+"/a", "abc")
	f, _ = os.Open(m + "/a")
	say("umount", no(syscall.Unmount(m, 0)), "lazily", no(syscall.Unmount(m, syscall.MNT_DETACH)), st(m+"/a"))
	b := make([]byte, 5)
	n, e = f.Read(b)
	say("read", n, no(e), string(b[:max(n, 0)]))
	f.Close()
	select {
	case e := <-s.ended:
		say("the server's read then gives", gone(e))
	case <-time.After(5 * time.Second):
		say("the server never hears of it")
	}
	syscall.Close(s.fd)
}

func running() {
	fmt.Println("a program from there")
	// Until the new program runs, its maker's thread stands still in vfork, and
	// a collection would wait for it: this process is the server too.
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	s := start(1, "", nil)
	b, _ := os.ReadFile("/proc/self/exe")
	say("copied", no(os.WriteFile(m+"/prog", b, 0755)))
	o, e := exec.Command(m+"/prog", "hello").CombinedOutput()
	say(strings.TrimSpace(string(o)), no(e))
	os.Chmod(m+"/prog", 0644)
	_, e = exec.Command(m + "/prog").CombinedOutput()
	say("without x", no(e))
	os.WriteFile(m+"/script", []byte("#!"+m+"/prog hello\n"), 0755)
	os.Chmod(m+"/prog", 0755)
	o, e = exec.Command(m + "/script").CombinedOutput()
	say(strings.TrimSpace(string(o)), no(e))
	time.Sleep(200 * time.Millisecond)
	s.stop()
}

func many() {
	fmt.Println("many at once")
	s := start(0, "", nil)
	var w sync.WaitGroup
	var bad sync.Map
	for i := range 8 {
		w.Add(1)
		go func() {
			defer w.Done()
			for j := range 40 {
				a, b := fmt.Sprintf("%s/t%d-%d", m, i, j), fmt.Sprintf("%s/u%d-%d", m, i, j)
				t := strings.Repeat(a, 50)
				if e := write(a, t); e != 0 {
					bad.Store("write", e)
				}
				if e := no(os.Rename(a, b)); e != 0 {
					bad.Store("rename", e)
				}
				if g, e := os.ReadFile(b); string(g) != t {
					bad.Store("read", no(e))
				}
				if j%2 == 0 {
					if e := no(os.Remove(b)); e != 0 {
						bad.Store("remove", e)
					}
				}
			}
		}()
	}
	w.Wait()
	bad.Range(func(k, v any) bool { say("wrong:", k, v); return true })
	l, _ := os.ReadDir(m)
	say(len(l))
	s.Lock()
	say("opened as often as released", s.ops[35]+s.ops[14] > 0)
	s.Unlock()
	s.stop()
}

func polling() {
	fmt.Println("epoll")
	fd := dev()
	ep, _ := syscall.EpollCreate1(0)
	syscall.EpollCtl(ep, syscall.EPOLL_CTL_ADD, fd, &syscall.EpollEvent{Events: syscall.EPOLLIN | syscall.EPOLLOUT, Fd: 1})
	ev := make([]syscall.EpollEvent, 2)
	look := func(what string) {
		n, e := syscall.EpollWait(ep, ev, 200)
		say(what, n, no(e), fmt.Sprintf("%x", ev[0].Events))
	}
	look("before")
	mount(fd, "")
	look("mounted")
	syscall.SetNonblock(fd, true)
	b := make([]byte, 1<<20)
	n, e := syscall.Read(fd, b)
	say(n > 0, no(e))
	look("read")
	n, e = syscall.Read(fd, b)
	say(n, no(e))
	syscall.Unmount(m, syscall.MNT_DETACH)
	look("off")
	syscall.Close(fd)
}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "hello":
			fmt.Println("hello from", os.Args[0])
			return
		case "stat":
			st(os.Args[2])
			return
		}
	}
	words := os.Args[1:]
	if len(words) > 0 && words[0] == "--" {
		words = words[1:]
	}
	for _, d := range []string{"/proc", "/sys", "/tmp", "/dev"} {
		os.Mkdir(d, 0755)
	}
	syscall.Mount("proc", "/proc", "proc", 0, "")
	syscall.Mount("sysfs", "/sys", "sysfs", 0, "")
	mods, _ := filepath.Glob("/mods/*.ko") // (built into Cookie, a module in the reference kernel)
	for _, m := range mods {
		if f, e := os.Open(m); e == nil {
			p, _ := syscall.BytePtrFromString("")
			if _, _, e := syscall.Syscall(nrFinitModule, f.Fd(), uintptr(unsafe.Pointer(p)), 0); e != 0 {
				say("BROKEN", m, e)
			}
		}
	}
	syscall.Mount("devtmpfs", "/dev", "devtmpfs", 0, "")
	syscall.Mount("tmpfs", "/tmp", "tmpfs", 0, "mode=1777")
	os.Mkdir(m, 0755)
	fmt.Println("== START")
	steps := []struct {
		name string
		f    func()
	}{{"mounting", mounting}, {"files0", func() { files(0) }}, {"files1", func() { files(1) }}, {"listing", listing}, {"rights", rights}, {"notices", notices}, {"lacking", lacking},
		{"waiting", waiting}, {"ending", ending}, {"running", running}, {"many", many}, {"polling", polling}}
	debug.SetTraceback("all")
	time.AfterFunc(50*time.Second, func() { panic("it hangs") })
	for _, s := range steps {
		if len(words) == 0 || slices.Contains(words, s.name) {
			s.f()
		}
	}
	fmt.Println("== END")
	syscall.Sync()
	syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF)
}
