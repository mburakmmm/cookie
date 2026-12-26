# Debian's Go toolchain on this kernel (a test of its own: native Go), and
# a program that uses cgo.
export GOFLAGS=-mod=mod GOPROXY=off GOTOOLCHAIN=local GOCACHE=/root/gocache CGO_ENABLED=0
go version; go env GOOS GOARCH
mkdir h; cd h; cat > go.mod <<'M'
module h
go 1.24
M
cat > main.go <<'G'
package main
import ("fmt"; "net"; "os/exec"; "runtime"; "sync"; "time"; "io")
func main() {
	var mu sync.Mutex; var wg sync.WaitGroup; n := 0
	for i := 0; i < 200; i++ { wg.Add(1); go func() { defer wg.Done(); b := make([]byte, 100000); mu.Lock(); n += len(b); mu.Unlock() }() }
	wg.Wait(); runtime.GC(); o, err := exec.Command("echo", "child").Output(); fmt.Print(n, " ", string(o), err, "\n")
	l, _ := net.Listen("tcp", "127.0.0.1:0"); go func() { c, _ := l.Accept(); io.WriteString(c, "tcp"); c.Close() }()
	c, _ := net.Dial("tcp", l.Addr().String()); b, _ := io.ReadAll(c); fmt.Println(string(b)); time.Sleep(10 * time.Millisecond); fmt.Println(runtime.GOOS, runtime.GOARCH)
}
G
cat > h_test.go <<'G'
package main
import "testing"
func TestX(t *testing.T) { if 1+1 != 2 { t.Fatal() } }
G
go build -o h . && ./h; echo "build=$?"; go vet . ; echo "vet=$?"; go test . 2>&1 | sed 's/[0-9.]*s$/N/'; go run . | tail -1; sha256sum h | cut -c1-16
cd ..; mkdir c; cd c; echo 'module c' > go.mod; cat > main.go <<'G'
package main
// #include <stdlib.h>
// #include <pthread.h>
// static void *run(void *a) { return a; }
// static int threads(void) { pthread_t t[8]; int n = 0; void *r; for (long i = 0; i < 8; i++) pthread_create(&t[i], 0, run, (void *)i); for (int i = 0; i < 8; i++) { pthread_join(t[i], &r); n += (long)r; } return n; }
// extern int back(int); static int call(int x) { return back(x); }
import "C"
import ("fmt"; "os/user"; "net")
//export back
func back(x C.int) C.int { return x * 2 }
func main() { u, _ := user.Lookup("nobody"); a, err := net.LookupHost("localhost"); fmt.Println(C.threads(), u.Uid, len(a) > 0, err) }
G
sed -i 's/ static int call(int x) { return back(x); }//' main.go
CGO_ENABLED=1 go build -o c . && ./c; echo "cgo=$?"; ldd ./c | sed 's/ (0x.*//' | sort
