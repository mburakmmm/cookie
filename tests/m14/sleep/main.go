// Command sleep puts the machine to sleep and looks at what went on
// meanwhile. scripts/m14sleep.py runs it; "HOST" lines ask it for something.
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

func read(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return err.Error()
	}
	return strings.TrimSpace(string(b))
}

func write(p, s string) error {
	f, err := os.OpenFile(p, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.Write([]byte(s))
	return err
}

var bad bool

func check(what string, ok bool, more ...any) {
	s := "PASS"
	if !ok {
		s, bad = "FAIL", true
	}
	fmt.Println(s, what, more)
}

const (
	state = "/sys/power/state"
	alarm = "/sys/class/rtc/rtc0/wakealarm"
	last  = "/sys/power/suspend_stats/last_wakeup"
)

func main() {
	if len(os.Args) > 1 { // the other program: it counts, and also sleeps in the kernel now and then
		n, last, gap := 0, time.Now(), time.Duration(0)
		var t atomic.Int64
		go func() {
			for {
				time.Sleep(20 * time.Millisecond)
				t.Add(1)
			}
		}()
		for end := time.Now().Add(100 * time.Second); time.Now().Before(end); n++ {
			now := time.Now()
			gap = max(gap, now.Sub(last))
			last = now
			if n%200000 == 0 {
				os.WriteFile("/dev/shm/n", []byte(fmt.Sprintf("%d %d %d", n, t.Load(), gap.Milliseconds())), 0o644)
			}
		}
		return
	}
	for _, m := range [][2]string{{"proc", "/proc"}, {"sysfs", "/sys"}, {"devtmpfs", "/dev"}} {
		syscall.Mount(m[0], m[1], m[0], 0, "")
	}
	os.MkdirAll("/dev/shm", 0o755)
	syscall.Mount("tmpfs", "/dev/shm", "tmpfs", 0, "")
	time.Sleep(time.Second)
	check("state", read(state) == "freeze mem" && read("/sys/power/mem_sleep") == "[s2idle]", read(state))
	check("another state", errors.Is(write(state, "disk"), syscall.EINVAL))
	d, err := time.Parse("2006-01-02 15:04:05", read("/sys/class/rtc/rtc0/date")+" "+read("/sys/class/rtc/rtc0/time"))
	e, _ := strconv.ParseInt(read("/sys/class/rtc/rtc0/since_epoch"), 10, 64)
	check("clock", err == nil && d.Unix()-e < 2 && e-d.Unix() < 2 && time.Since(d).Abs() < 5*time.Second, d, e)
	check("no alarm", read(alarm) == "")
	check("alarm taken back", write(alarm, "+100") == nil && read(alarm) != "" && errors.Is(write(alarm, "+50"), syscall.EBUSY) && write(alarm, "0") == nil && read(alarm) == "")
	check("an alarm that is none", errors.Is(write(alarm, "soon"), syscall.EINVAL))
	// The other program.
	child, err := os.StartProcess("/sbin/init", []string{"init", "count"}, &os.ProcAttr{Files: []*os.File{os.Stdin, os.Stdout, os.Stderr}})
	check("the other program", err == nil, err)
	time.Sleep(700 * time.Millisecond)
	count := func() (n [3]int) {
		fmt.Sscan(read("/dev/shm/n"), &n[0], &n[1], &n[2])
		return
	}
	lights, _ := filepath.Glob("/sys/class/backlight/*")
	a := count()
	write(alarm, "+4")
	t0 := time.Now()
	err = write(state, "mem")
	took := time.Since(t0)
	b := count()
	check("woken by the alarm", err == nil && took > 2500*time.Millisecond && took < 6*time.Second && read(last) == "the clock's alarm", took, err, read(last))
	time.Sleep(500 * time.Millisecond)
	c := count()
	check("nothing ran", b[0]-a[0] < (c[0]-b[0])/2+400000 && c[2] > 2400 && c[0] > b[0], a, b, c)
	check("the alarm is over", read(alarm) == "")
	ways := []string{"key", "power"}
	if runtime.GOARCH == "arm64" {
		ways = ways[:1] // (Cookie has no driver for the button of these machines)
	}
	for _, what := range ways {
		fmt.Println("HOST", what)
		t0 = time.Now()
		err = write(state, "freeze")
		took = time.Since(t0)
		check("woken by "+what, err == nil && took > time.Second && took < 20*time.Second, took, read(last))
	}
	check("counted", read("/sys/power/suspend_stats/success") == strconv.Itoa(1+len(ways)) && read("/sys/power/suspend_stats/fail") == "0")
	if len(lights) > 0 {
		check("the light is as it was", read(lights[0]+"/actual_brightness") == read(lights[0]+"/brightness"))
	}
	child.Kill()
	child.Wait()
	fmt.Println("== END", map[bool]string{true: "FAIL", false: "PASS"}[bad])
	syscall.Sync()
	syscall.Reboot(0x4321fedc)
}
