package linux

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
)

// The kernel log buffer read by syslog(2) (dmesg) and /dev/kmsg-less
// readers: every line the kernel writes to its log, as "<level>[ secs]
// text" records, in a bounded ring (CONFIG_LOG_BUF_SHIFT=17: 128 KiB).

const klogSize = 128 << 10

type klog struct {
	mu      sync.Mutex
	out     io.Writer
	buf     []byte // ring contents, oldest first, at most klogSize
	partial []byte // the current line before its newline
	unread  int    // bytes not yet consumed by SYSLOG_ACTION_READ
	wake    chan struct{}
}

func newKlog(out io.Writer) *klog { return &klog{out: out, wake: make(chan struct{})} }

// Write passes p to the console log and records its complete lines.
func (l *klog) Write(p []byte) (int, error) {
	n, err := l.out.Write(p)
	l.record(p)
	return n, err
}

// Log is the kernel log, for drivers: the console and dmesg. The other
// writer leaves out the console: for what was printed there before k was.
func (k *Kernel) Log() (log, record io.Writer) { return k.log, recorder{k.klog} }

type recorder struct{ l *klog }

func (r recorder) Write(p []byte) (int, error) {
	r.l.record(p)
	return len(p), nil
}

func (l *klog) record(p []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.partial = append(l.partial, p...)
	for {
		i := strings.IndexByte(string(l.partial), '\n')
		if i < 0 {
			break
		}
		d := time.Since(bootTime)
		rec := fmt.Sprintf("<6>[%5d.%06d] %s\n", d/time.Second, d%time.Second/time.Microsecond, l.partial[:i])
		l.partial = l.partial[i+1:]
		l.buf = append(l.buf, rec...)
		l.unread += len(rec)
		if over := len(l.buf) - klogSize; over > 0 {
			l.buf = l.buf[over:]
			l.unread = min(l.unread, len(l.buf))
		}
		close(l.wake)
		l.wake = make(chan struct{})
	}
}

const (
	syslogClose, syslogOpen, syslogRead, syslogReadAll, syslogReadClear = 0, 1, 2, 3, 4
	syslogClear, syslogConsoleOff, syslogConsoleOn, syslogConsoleLevel  = 5, 6, 7, 8
	syslogSizeUnread, syslogSizeBuffer                                  = 9, 10
)

// sysSyslog is syslog(2) (klogctl). dmesg_restrict is 0, as Alpine's
// default: READ_ALL and SIZE_BUFFER are open to everyone; the others need
// privilege (CAP_SYSLOG: uid 0 here).
func (k *Kernel) sysSyslog(t *Thread, typ int, ubuf uint64, n int) int64 {
	l := k.klog
	switch typ {
	case syslogReadAll, syslogSizeBuffer:
	case syslogClose, syslogOpen:
		return 0
	default:
		if typ < 0 || typ > syslogSizeBuffer {
			return -EINVAL
		}
		if !t.cred.can(capSyslog) {
			return -EPERM
		}
	}
	switch typ {
	case syslogSizeBuffer:
		return klogSize
	case syslogSizeUnread:
		l.mu.Lock()
		defer l.mu.Unlock()
		return int64(l.unread)
	case syslogConsoleOff, syslogConsoleOn:
		return 0 // the console level is not adjustable: every line goes to the log
	case syslogConsoleLevel:
		if n < 1 || n > 8 {
			return -EINVAL
		}
		return 0
	case syslogClear:
		l.mu.Lock()
		l.buf, l.unread = nil, 0
		l.mu.Unlock()
		return 0
	}
	if n < 0 {
		return -EINVAL
	}
	if n == 0 {
		return 0
	}
	l.mu.Lock()
	if typ == syslogRead {
		for l.unread == 0 { // blocks until there is something to read (signals: EINTR/restart)
			w := l.wake
			l.mu.Unlock()
			if woken, _ := k.blockLocked(t, w, -1); !woken {
				return k.restartOrEINTR(t, true)
			}
			l.mu.Lock()
		}
	}
	var out []byte
	switch typ {
	case syslogRead:
		start := len(l.buf) - l.unread
		out = l.buf[start:min(len(l.buf), start+n)]
		l.unread -= len(out)
	default: // READ_ALL, READ_CLEAR: the newest n bytes
		out = l.buf[max(0, len(l.buf)-n):]
	}
	out = append([]byte(nil), out...)
	if typ == syslogReadClear {
		l.buf, l.unread = nil, 0
	}
	l.mu.Unlock()
	if len(out) > 0 && k.copyOutLocked(t.p, ubuf, out) != nil {
		return -EFAULT
	}
	return int64(len(out))
}
