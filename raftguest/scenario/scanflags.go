package scenario

import (
	"flag"
	"io"
)

// scanValue is a no-op stand-in for a flag of the scanned set: it takes the
// same arguments (a bool flag takes none) and records nothing.
type scanValue struct {
	isBool bool // the scanned flag is a bool flag, so it takes no argument
}

func (scanValue) String() string     { return "" }
func (scanValue) Set(string) error   { return nil }
func (v scanValue) IsBoolFlag() bool { return v.isBool }

func isBoolFlag(v flag.Value) bool {
	b, ok := v.(interface{ IsBoolFlag() bool })
	return ok && b.IsBoolFlag()
}

// ScanFlags reads the values of the named flags out of args without touching
// fs: it parses args against a throwaway set that has every flag of fs (so
// the argument shapes are the same) and keeps the string value of names.
// A command that must know -plan before it applies the plan's args calls it,
// then parses its command line once, after the plan's args, so a repeatable
// flag such as -faultpick is not counted twice. ok is false when args do not
// parse; the caller then lets the real parse report the error.
func ScanFlags(fs *flag.FlagSet, args []string, names ...string) (vals map[string]string, ok bool) {
	pre := flag.NewFlagSet("scan", flag.ContinueOnError)
	pre.SetOutput(io.Discard)
	vals = map[string]string{}
	got := map[string]*string{}
	for _, n := range names {
		got[n] = pre.String(n, "", "")
	}
	fs.VisitAll(func(f *flag.Flag) {
		if got[f.Name] == nil {
			pre.Var(scanValue{isBoolFlag(f.Value)}, f.Name, "")
		}
	})
	if pre.Parse(args) != nil {
		return nil, false
	}
	for n, p := range got {
		vals[n] = *p
	}
	return vals, true
}
