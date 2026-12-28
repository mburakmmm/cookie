package wlan

import "time"

// Kinds of a Rate: before 802.11n, and with each generation since.
const (
	RateOld = iota
	RateHT
	RateVHT
	RateHE
)

// Rate is how fast messages go through the air. The zero value: not known.
type Rate struct {
	Speed   int // 100 kbit/s
	Kind    int
	Coding  int // 0..7, 0..9, 0..11
	Streams int
	Width   int  // MHz
	Pause   int  // between symbols, 100 ns
	Twice   bool // one carrier repeats another
}

// Info is what is known of the network that one is in.
type Info struct {
	BSSID         [6]byte
	Since         time.Time
	Heard         time.Time // the last message
	Signal        int       // dBm, of the last messages; 0: not known
	Classes       bool      // data have classes
	Protected     bool      // management messages are
	Width, Centre int       // MHz, and the middle channel; 0: old
	Sent, Got     Traffic
	Failed        uint64 // did not reach it
	Out, In       Rate
}

// Traffic counts data.
type Traffic struct{ Messages, Bytes uint64 }

func (t *Traffic) add(n int) { t.Messages, t.Bytes = t.Messages+1, t.Bytes+uint64(n) }

// Info says how it goes; false: in no network. What only the radio knows
// (Failed, Out, In) is left out.
func (s *Station) Info() (i Info, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.net == nil || !s.open {
		return
	}
	l := &s.net.Link
	i = Info{BSSID: s.net.BSSID, Since: s.since, Heard: s.heard, Signal: s.signal, Classes: l.Width != 0, Protected: s.protect, Width: l.Width, Centre: l.Centre, Sent: s.sent, Got: s.got}
	return i, true
}
