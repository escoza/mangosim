package scenario

import (
	"flag"
	"reflect"
	"testing"

	"go.escoza.com/mangosim/sim"
)

// ScanFlags finds -plan (and any named flag) without touching the real set,
// in each spelling and past bool flags and repeatable picks.
func TestScanFlags(t *testing.T) {
	o := sim.Defaults()
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	sim.Register(fs, &o)
	fs.String("plan", "", "")
	fs.Bool("prof", false, "")
	fs.String("trace", "", "")
	for _, tc := range []struct {
		args []string
		want string
		ok   bool
	}{
		{nil, "", true},
		{[]string{"-plan", "a.json"}, "a.json", true},
		{[]string{"--plan=a.json", "-prof"}, "a.json", true},
		{[]string{"-faultpick", "n1:5=ok", "-prof", "-plan", "b.json", "-faultpick", "n1:6=ok"}, "b.json", true},
		{[]string{"-trace", "-plan", "-plan", "c.json"}, "c.json", true}, // -plan as the value of -trace
		{[]string{"-no-such-flag", "-plan", "a.json"}, "", false},
		{[]string{"-plan"}, "", false},
	} {
		v, ok := ScanFlags(fs, tc.args, "plan")
		if ok != tc.ok || v["plan"] != tc.want {
			t.Errorf("ScanFlags(%q) = %q, %v; want %q, %v", tc.args, v["plan"], ok, tc.want, tc.ok)
		}
	}
	// Nothing was parsed into the real set or the options.
	if !reflect.DeepEqual(o, sim.Defaults()) {
		t.Errorf("options changed by the scan: %+v", o)
	}
	fs.Visit(func(f *flag.Flag) { t.Errorf("flag %s was set by the scan", f.Name) })
}
