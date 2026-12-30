// Command shimcheck verifies, on the final kernel ELF, that every function
// reachable from the shim's exception/boot entry points is trap-context safe:
//
//   - only Cookie shim/arch/platform code or an explicit allowlist of
//     runtime leaf assembly routines is reachable;
//   - no function calls runtime.morestack* (all are nosplit);
//   - no write barrier, allocation, panic or other runtime entry is reachable;
//   - compiled Go code never dereferences the g register (R28; R14 on amd64,
//     where the ABI0 wrappers load it) — g belongs to the interrupted goroutine
//     and is only saved/restored by the entry asm;
//   - indirect calls exist only at the documented finalSwitch stack reset, and
//     into the firmware (EFICall), which a kernel that ends does (crash.go);
//   - a function that takes bigLock or masks interrupts enters nothing that
//     may call into the runtime before it gives them back (held.go).
//
// It disassembles with the pinned toolchain's `go tool objdump`.
package main

import (
	"bufio"
	"bytes"
	"debug/elf"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
)

var (
	roots = []string{"cookie/shim.vectors.abi0", "cookie/shim.bootEntry.abi0", "cookie/shim.secondaryEntry.abi0"}
	// Indirect edges allowed: caller -> callee (resolved by symbol).
	indirectAllow = map[string]string{
		"cookie/shim.finalSwitch.abi0": "cookie/shim.finalMain.abi0",
		"cookie/arch.EFICall.abi0":     "", // the firmware
	}
	// Asm functions allowed to name g (they save/restore/zero it).
	gAllow = map[string]bool{
		"cookie/shim.commonEntry.abi0":    true,
		"cookie/shim.restoreCtx.abi0":     true,
		"cookie/shim.bootEntry.abi0":      true,
		"cookie/shim.secondaryEntry.abi0": true,
		"cookie/shim.enterShim.abi0":      true,
		"cookie/shim.nestedEntry.abi0":    true,
		"cookie/shim.nestedEntry":         true, // (its name on amd64)
		"cookie/shim.syscallEntry.abi0":   true,
		"cookie/arch.EFICall.abi0":        true,
		"cookie/arch.efiReturn":           true,
	}
	// Runtime leaf assembly with no g/stack dependence (NOSPLIT|NOFRAME).
	runtimeLeaf = map[string]bool{
		"runtime.memmove":              true,
		"runtime.memclrNoHeapPointers": true,
		"runtime.duffzero":             true,
		"runtime.duffcopy":             true,
	}
	allowedPkg = []string{"cookie/shim.", "cookie/arch.", "cookie/platform/"}

	textRE   = regexp.MustCompile(`^TEXT (\S+)\(SB\)`)
	directRE = regexp.MustCompile(`\b(CALL|JMP|B|BL)\s+([A-Za-z0-9_./∕·*()\[\]{}-]+?)(\+\d+)?\(SB\)`)
	indirRE  = regexp.MustCompile(`\b(CALL|JMP|BLR|BR)\s+\(R\d+\)`)
	// amd64
	indirX86RE = regexp.MustCompile(`\b(CALL|JMP)\s+(\S*\((?:[A-RT-Z]|S[IP])|[A-Z]+\d*\s*$|\*)`)
	tableX86RE = regexp.MustCompile(`^JMP \S*\([A-Z0-9]+\)\([A-Z0-9]+\*8\)\s*$`) // a switch, inside the function
	gUseX86RE  = regexp.MustCompile(`\bR14\b`)
	gLoadX86RE = regexp.MustCompile(`^MOVQ FS:0xfffffff8, R14\s*$`)
	gUseRE     = regexp.MustCompile(`\(g\)|,\s*g\b|\bg\s*,|\(g,|, g\)`)
)

type fn struct {
	name  string
	lines []string
}

func main() {
	goBin := flag.String("go", "go", "go command of the pinned toolchain")
	verbose := flag.Bool("v", false, "list reachable functions")
	flag.Parse()
	if flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: shimcheck [-go path] kernel.elf")
		os.Exit(2)
	}
	f, err := elf.Open(flag.Arg(0))
	if err != nil {
		fmt.Fprintln(os.Stderr, "shimcheck:", err)
		os.Exit(2)
	}
	amd64 := f.Machine == elf.EM_X86_64
	f.Close()
	if amd64 {
		// SYSCALL's entry is reached through a system register.
		roots = append(roots, "cookie/shim.syscallEntry.abi0")
	}
	cmd := exec.Command(*goBin, "tool", "objdump", "-s", `^(cookie/|runtime\.(memmove|memclrNoHeapPointers|duffzero|duffcopy)$)`, flag.Arg(0))
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "shimcheck: objdump:", err)
		os.Exit(2)
	}
	funcs := map[string]*fn{}
	var cur *fn
	sc := bufio.NewScanner(&out)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		l := sc.Text()
		if m := textRE.FindStringSubmatch(l); m != nil {
			cur = &fn{name: m[1]}
			funcs[cur.name] = cur
			continue
		}
		if cur != nil {
			cur.lines = append(cur.lines, l)
		}
	}

	var problems []string
	seen := map[string]bool{}
	queue := append([]string(nil), roots...)
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if seen[name] {
			continue
		}
		seen[name] = true
		if runtimeLeaf[name] {
			continue
		}
		ok := false
		for _, p := range allowedPkg {
			if strings.HasPrefix(name, p) {
				ok = true
			}
		}
		if !ok {
			problems = append(problems, "reachable non-shim function: "+name)
			continue
		}
		f := funcs[name]
		if f == nil {
			problems = append(problems, "no disassembly for reachable function: "+name)
			continue
		}
		for _, l := range f.lines {
			for _, m := range directRE.FindAllStringSubmatch(l, -1) {
				t := m[2]
				if t == name || strings.HasPrefix(t, "-") {
					continue
				}
				if strings.Contains(t, "morestack") {
					problems = append(problems, name+": calls "+t+" (not nosplit)")
					continue
				}
				queue = append(queue, t)
			}
			if indirRE.MatchString(l) || amd64 && indirX86RE.MatchString(instr(l)) && !tableX86RE.MatchString(instr(l)) {
				if tgt, ok := indirectAllow[name]; ok {
					if tgt != "" {
						queue = append(queue, tgt)
					}
				} else {
					problems = append(problems, name+": indirect call/jump: "+strings.TrimSpace(l))
				}
			}
			usesG := gUseRE.MatchString(instr(l))
			if amd64 {
				usesG = gUseX86RE.MatchString(instr(l)) && !gLoadX86RE.MatchString(instr(l))
			}
			if !gAllow[name] && usesG {
				problems = append(problems, name+": uses g register: "+strings.TrimSpace(l))
			}
		}
	}
	// The other way into the shim: its functions that normal Go code calls.
	unsafe, sections := unsafeCalls(funcs), 0
	for name, f := range funcs {
		if name == "cookie/shim.apiLock" || !strings.HasPrefix(name, "cookie/") {
			continue
		}
		for _, l := range f.lines {
			if takeRE.MatchString(l) {
				sections++
				problems = append(problems, heldProblems(f, unsafe)...)
				break
			}
		}
	}
	if sections == 0 {
		problems = append(problems, "no function takes bigLock: this check does not see them")
	}
	sort.Strings(problems)
	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)
	if *verbose {
		for _, n := range names {
			fmt.Println("reachable:", n)
		}
	}
	if len(problems) > 0 {
		for _, p := range problems {
			fmt.Println("FAIL:", p)
		}
		fmt.Printf("shimcheck: FAIL (%d problems, %d reachable functions)\n", len(problems), len(names))
		os.Exit(1)
	}
	fmt.Printf("shimcheck: PASS (%d reachable trap/boot-context functions; no runtime entry, morestack, write barrier, or g use; %d functions keep out of the runtime while they hold the lock)\n", len(names), sections)
}

// instr returns the disassembled instruction text of an objdump line.
func instr(l string) string {
	f := strings.Split(l, "\t")
	for i := 3; i < len(f); i++ { // (more than one tab after short machine code)
		if f[i] != "" {
			return f[i]
		}
	}
	return l
}
