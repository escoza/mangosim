// Package mangosim is what a guest imports to tell the checkers what happened.
//
// Event writes one structured line to stdout. The host timestamps it with the
// node, the incarnation and the virtual time, like any other guest output, so
// the trace line looks like
//
//	1.250000000 n2.0  | EV effect id=c1-pay-0
//
// and checker.CheckKit (also run by checker.Check and, for every scenario, by
// sim.Run) turns those lines into verdicts. See checker/KIT.md for the
// event kinds the kit understands.
//
// The package imports only the standard library, so it builds for wasip1 and
// natively. It is also the planned home of the coverage counters (milestone
// Q2): the line format is the contract, and a later version of Event may count
// kinds without changing it.
package mangosim

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Prefix starts the text of every event line (after the host's "<time> <node> | ").
const Prefix = "EV "

// Event records a fact: kind says what happened and kv are alternating field
// names and values.
//
//	mangosim.Event("effect", "id", key)
//	mangosim.Event("lease.acquire", "lease", "db-leader", "holder", id, "ttl", 150*time.Millisecond, "token", tok)
//
// Values are formatted with fmt.Sprint and quoted when they hold spaces or
// quotes. An odd trailing name gets an empty value. Event never blocks and
// never fails; the line is written with a single write (prefixed with ASCII RS
// under wasip1 so the host ends any pending partial line first and strips the
// marker before tracing).
func Event(kind string, kv ...any) {
	os.Stdout.WriteString(eventLead + Format(kind, kv...) + "\n")
}

// Format returns the line Event writes, without the newline.
func Format(kind string, kv ...any) string {
	var b strings.Builder
	b.WriteString(Prefix)
	b.WriteString(name(kind))
	for i := 0; i < len(kv); i += 2 {
		b.WriteByte(' ')
		b.WriteString(name(fmt.Sprint(kv[i])))
		b.WriteByte('=')
		var v string
		if i+1 < len(kv) {
			v = fmt.Sprint(kv[i+1])
		}
		if v == "" || strings.ContainsAny(v, " \t\r\n\"\\") || !printable(v) {
			v = strconv.Quote(v)
		}
		b.WriteString(v)
	}
	return b.String()
}

// name makes a kind or field name safe: no spaces, no "=".
func name(s string) string {
	if s == "" {
		return "_"
	}
	return strings.Map(func(r rune) rune {
		if r <= ' ' || r == '=' || r == '"' || r == 0x7f {
			return '_'
		}
		return r
	}, s)
}

func printable(s string) bool {
	for _, r := range s {
		if !strconv.IsPrint(r) {
			return false
		}
	}
	return true
}
