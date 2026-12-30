package main

import (
	"regexp"
	"strconv"
	"strings"
)

var (
	takeRE  = regexp.MustCompile(`\bCALL .*\b(shim\.apiLock|arch\.IRQSave)\b`)
	giveRE  = regexp.MustCompile(`\bCALL .*\b(shim\.apiUnlock|arch\.IRQRestore)\b`)
	jumpRE  = regexp.MustCompile(`^(J[A-Z]+|B[A-Z]*|CBN?ZW?|TBN?Z)\s+(?:.*,\s*)?(0x[0-9a-f]+|-?\d+\(PC\))$`)
	addrRE  = regexp.MustCompile(`\t(0x[0-9a-f]+)\t`)
	leaveRE = regexp.MustCompile(`^RET\b`)
	// What the compiler puts behind an index that cannot be proved: it does
	// not return, and where it is reached the kernel is wrong anyway.
	boundsRE = regexp.MustCompile(`runtime\.(panic(Bounds|unsafeslice\w+|shift|divide)|goPanic\w+)`)
)

// heldProblems follows every path of f from where it takes bigLock or masks
// interrupts. Until they are given back f must not enter code that may call
// into the Go runtime: a function that is not nosplit does so when the
// scheduler has asked for this goroutine, and the machine stops at the first
// system call. A deferred apiUnlock is that too: the closure that the
// compiler makes for it is not nosplit.
func heldProblems(f *fn, unsafe func(string) string) (problems []string) {
	type ins struct {
		at   uint64
		text string
	}
	var code []ins
	index := map[uint64]int{}
	for _, l := range f.lines {
		if m := addrRE.FindStringSubmatch(l); m != nil {
			at, _ := strconv.ParseUint(m[1], 0, 64)
			index[at] = len(code)
			code = append(code, ins{at, strings.TrimSpace(instr(l))})
		}
	}
	type state struct {
		i    int
		held bool
	}
	seen, told := map[state]bool{}, map[string]bool{}
	tell := func(s string) {
		if !told[s] {
			told[s] = true
			problems = append(problems, f.name+": "+s)
		}
	}
	for todo := []state{{}}; len(todo) > 0; {
		s := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		for ; s.i < len(code) && !seen[s]; s.i++ {
			seen[s] = true
			t := code[s.i].text
			if takeRE.MatchString(t) {
				s.held = true
				continue
			}
			if giveRE.MatchString(t) {
				s.held = false
				continue
			}
			if leaveRE.MatchString(t) {
				if s.held {
					tell("returns with bigLock held or interrupts masked")
				}
				break
			}
			if m := directRE.FindStringSubmatch(t); m != nil {
				if s.held && !boundsRE.MatchString(m[2]) {
					if why := unsafe(m[2]); why != "" {
						tell("with bigLock held or interrupts masked: " + why)
					}
				}
				if m[1] != "CALL" && m[1] != "BL" || boundsRE.MatchString(m[2]) {
					break
				}
				continue
			}
			if s.held && (indirRE.MatchString(t) || indirX86RE.MatchString(t)) && !strings.HasPrefix(t, "JMP 0x") {
				tell("with bigLock held or interrupts masked: indirect call: " + t)
				continue
			}
			if m := jumpRE.FindStringSubmatch(t); m != nil {
				var to uint64
				if n, ok := strings.CutSuffix(m[2], "(PC)"); ok { // arm64: in instructions
					d, _ := strconv.ParseInt(n, 10, 64)
					to = code[s.i].at + uint64(d*4)
				} else {
					to, _ = strconv.ParseUint(m[2], 0, 64)
				}
				if i, ok := index[to]; ok {
					todo = append(todo, state{i, s.held})
				} else {
					tell("a jump that this check does not understand: " + t)
				}
				if m[1] == "JMP" || m[1] == "B" {
					break
				}
			}
		}
	}
	return problems
}

// unsafeCalls gives for a function why it may enter the Go runtime, "" if it
// cannot.
func unsafeCalls(funcs map[string]*fn) func(string) string {
	known := map[string]string{}
	var ask func(string) string
	ask = func(name string) string {
		if why, ok := known[name]; ok {
			return why
		}
		known[name] = ""
		if runtimeLeaf[name] || boundsRE.MatchString(name) {
			return ""
		}
		f, why := funcs[name], ""
		switch {
		case strings.HasPrefix(name, "runtime."):
			why = "calls " + name
		case f == nil:
			why = "calls " + name + ", which is not known"
		default:
			for _, l := range f.lines {
				if m := directRE.FindStringSubmatch(instr(l)); m != nil && m[2] != name {
					if strings.Contains(m[2], "morestack") {
						why = "calls " + name + ", which is not nosplit"
					} else if w := ask(m[2]); w != "" {
						why = name + " " + w
					}
					if why != "" {
						break
					}
				}
			}
		}
		known[name] = why
		return why
	}
	return ask
}
