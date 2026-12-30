package net

import (
	"cmp"
	"errors"
	"slices"
)

// Policy routing: rules that say which table a packet's way is looked up in
// (ip-rule(8)). What the machine itself takes comes before all of them, as if
// from the table "local". A table has a number; the card's own routes are in
// TableMain.

const (
	TableDefault, TableMain, TableLocal = 253, 254, 255

	RuleTable, RuleBlackhole, RuleUnreachable, RuleProhibit = 1, 6, 7, 8 // Rule.Action

	RouteUnicast, RouteBlackhole, RouteUnreachable, RouteProhibit, RouteThrow = 1, 6, 7, 8, 9 // Route.Type
)

var (
	ErrAccess   = errors.New("EACCES")
	errNoResult = errors.New("no route here")
)

// Way is what a socket says of the way of its packets.
type Way struct {
	Dev  int    // SO_BINDTODEVICE: this interface only (0: any)
	Mark uint32 // SO_MARK
	NoDF bool   // IP_PMTUDISC_DONT: routers may cut it
	src  IP     // where the packet starts, if that is known
}

// way is c's when it is bound to src.
func (w Way) way(src IP) Way { w.src = src; return w }

// Rule is one rule. Zero: does not matter.
type Rule struct {
	V6             bool
	Prio           uint32
	Src, Dst       IP
	SrcLen, DstLen int
	Mark, Mask     uint32
	Iif, Oif       string // names of interfaces; what the machine sends comes in by "lo"
	Invert         bool
	Suppress       int32 // no route with a prefix as short as this (-1: any)
	Table          uint32
	Action, Proto  byte
}

func (s *Stack) defaultRules() []Rule {
	main := Rule{Prio: 32766, Suppress: -1, Table: TableMain, Action: RuleTable, Proto: 2}
	last, main6 := main, main
	last.Prio, last.Table, main6.V6 = 32767, TableDefault, true
	return []Rule{main, last, main6}
}

// Rules are all rules in their order, but for the first (the local table).
func (s *Stack) Rules() []Rule {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rules == nil {
		return s.defaultRules()
	}
	return slices.Clone(s.rules)
}

// AddRule puts r in after those of its priority. next: it goes before the
// first that was added or made, with the priority below that one's.
func (s *Stack) AddRule(r Rule, next, excl bool) (Rule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rules == nil {
		s.rules = s.defaultRules()
	}
	if r.Table == 0 && r.Action == RuleTable { // as Linux: the first table that nothing is in
		for r.Table = 1; slices.ContainsFunc(s.rules, func(o Rule) bool { return o.Table == r.Table }) || slices.ContainsFunc(s.routes, func(o Route) bool { return o.Table == r.Table }); {
			r.Table++
		}
	}
	if next {
		if i := slices.IndexFunc(s.rules, func(o Rule) bool { return o.V6 == r.V6 }); i >= 0 && s.rules[i].Prio > 0 {
			r.Prio = s.rules[i].Prio - 1
		}
	}
	if excl && slices.ContainsFunc(s.rules, func(o Rule) bool { r := r; r.Proto = o.Proto; return o == r }) {
		return r, ErrExist
	}
	s.rules = append(s.rules, r)
	slices.SortStableFunc(s.rules, func(a, b Rule) int { return cmp.Compare(a.Prio, b.Prio) })
	return r, nil
}

// DelRule takes away the first that match says.
func (s *Stack) DelRule(match func(Rule) bool) (Rule, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.rules == nil {
		s.rules = s.defaultRules()
	}
	i := slices.IndexFunc(s.rules, match)
	if i < 0 {
		return Rule{}, ErrNotFound
	}
	r := s.rules[i]
	s.rules = append(s.rules[:i:i], s.rules[i+1:]...)
	return r, nil
}

func (s *Stack) matches(r *Rule, dst IP, w Way) bool {
	named := func(n string) bool {
		t := s.tun(w.Dev)
		return n == "eth0" && w.Dev == IfCard || t != nil && t.name == n
	}
	in := func(a, net IP, n int) bool { return n == 0 || a.Is4() == net.Is4() && Prefix(a, n) == Prefix(net, n) }
	ok := (r.Iif == "" || r.Iif == "lo") && (r.Oif == "" || named(r.Oif)) && (w.Mark^r.Mark)&r.Mask == 0 && in(dst, r.Dst, r.DstLen) && in(w.src, r.Src, r.SrcLen)
	return ok != r.Invert
}

// route finds the way to dst, which is not local, by the rules. What is bound
// to an interface goes there over IPv4 also when nothing says so: as on Linux,
// it is taken to be a neighbor.
func (s *Stack) route(dst IP, w Way) (path, error) {
	p, e := s.ruled(dst, w)
	if e == nil || !dst.Is4() || w.Dev == 0 {
		return p, e
	}
	p = path{tun: s.tun(w.Dev), hop: dst, src: w.src}
	if p.tun == nil && (w.Dev != IfCard || !s.up) || p.tun != nil && !p.tun.up {
		return path{}, e
	}
	if p.src.IsZero() {
		ok := false
		if p.src, ok = s.source(p, dst); !ok {
			return path{}, e
		}
	}
	return p, nil
}

func (s *Stack) ruled(dst IP, w Way) (path, error) {
	rules := s.rules
	if rules == nil {
		if p, _, e := s.lookup(dst, w, TableMain); e != errNoResult || !dst.Is4() {
			return p, unreach(e)
		}
		p, _, e := s.lookup(dst, w, TableDefault)
		return p, unreach(e)
	}
	for i := range rules {
		r := &rules[i]
		if r.V6 == dst.Is4() || !s.matches(r, dst, w) {
			continue
		}
		switch r.Action {
		case RuleBlackhole, 0:
			return path{}, ErrInval
		case RuleUnreachable:
			return path{}, ErrNetUnreach
		case RuleProhibit:
			return path{}, ErrAccess
		}
		if p, n, e := s.lookup(dst, w, r.Table); e != errNoResult && int32(n) > r.Suppress {
			return p, e
		}
	}
	return path{}, ErrNetUnreach
}

func unreach(e error) error {
	if e == errNoResult {
		return ErrNetUnreach
	}
	return e
}
