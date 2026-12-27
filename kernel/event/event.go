// Package event waits for the shim's event words: counters that move with
// every upcall or device interrupt.
//
// The quickest way to wait is a futex, but a goroutine blocked in a system
// call keeps its P until the runtime's sysmon takes it away, 10 to 20 ms
// later. With as many such waits as Ps, a timer that ends has no P to run on
// until then, and sleeping programs wake that late. So only a short wait is a
// futex; after it the goroutine parks like one that waits for the network,
// which holds neither thread nor P.
package event

// Result says how a wait ended.
type Result int

const (
	Woken    Result = iota
	Moved           // the word had moved before
	TimedOut        // of the caller's time
)
