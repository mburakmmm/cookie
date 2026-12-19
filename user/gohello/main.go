// Command gohello is an unmodified static Go program (stock toolchain,
// GOOS=linux GOARCH=arm64 CGO_ENABLED=0) used as the M03 EL0 Go smoke test.
// It runs on Linux unchanged; the same output is expected on Cookie.
package main

import (
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

func main() {
	fmt.Printf("gohello: %s %s/%s args=%v\n", runtime.Version(), runtime.GOOS, runtime.GOARCH, os.Args[1:])
	var wg sync.WaitGroup
	res := make([]int, 8)
	for i := range res {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s := 0
			for j := 0; j < 200000; j++ {
				s += j % (i + 3)
			}
			res[i] = s
		}(i)
	}
	wg.Wait()
	ch := make(chan string)
	go func() {
		words := strings.Fields("stock go runtime at el0 on cookie")
		sort.Strings(words)
		ch <- strings.Join(words, " ")
	}()
	var junk [][]byte
	for i := 0; i < 200; i++ {
		junk = append(junk, make([]byte, 64<<10))
		if len(junk) > 16 {
			junk = junk[1:]
		}
	}
	runtime.GC()
	start := time.Now()
	time.Sleep(20 * time.Millisecond)
	slept := time.Since(start) >= 20*time.Millisecond
	fmt.Printf("gohello: sums=%v sorted=%q gc=%v slept=%v\n", res, <-ch, len(junk) == 16, slept)
	os.Exit(3)
}
