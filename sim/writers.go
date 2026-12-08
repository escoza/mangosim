// The four writers generated from Table: Register (flags), Args (the
// canonical flag words), RunID (the run-id JSON) and HostConfig (the host
// config of one seed). None lists an option by hand.

package sim

import (
	"bytes"
	"encoding"
	"encoding/json"
	"flag"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"go.escoza.com/mangosim/disk"
	"go.escoza.com/mangosim/host"
)

// Register defines every Table flag on fs, bound to o. Call the returned
// function after parsing: it resolves -mix, -args and -swarm-modes into o and
// validates the combination.
//
// Experimental: part of the raft sweep's option set (rows 5 and 6 of
// sim/SPEC.md Covers); it may change or be removed in any 0.x release
// (docs/compatibility.md).
func Register(fs *flag.FlagSet, o *RaftOptions) func() error {
	raw := map[string]*string{}
	for _, r := range Table {
		if r.Flag != "" {
			bind(fs, r, o, raw)
		}
	}
	return func() error { return resolve(o, raw) }
}

// Args are the flags that reproduce o's options (not the seed, the plan,
// -branch or output flags), canonical and in Table order.
//
// Experimental: part of the raft sweep's option set (rows 5 and 6 of
// sim/SPEC.md Covers); it may change or be removed in any 0.x release
// (docs/compatibility.md).
func Args(o RaftOptions) []string {
	var a []string
	for _, r := range Table {
		switch {
		case r.Flag == "":
		case r.Arg != nil:
			a = append(a, r.Arg(o)...)
		default:
			a = append(a, genericArg(r, o)...)
		}
	}
	return a
}

// RunID is the canonical JSON of every option that changes a seed's result,
// keys in RunPos order; nil if a value does not marshal.
//
// Experimental: part of the raft sweep's option set (rows 5 and 6 of
// sim/SPEC.md Covers); it may change or be removed in any 0.x release
// (docs/compatibility.md).
func RunID(o RaftOptions) json.RawMessage {
	var b bytes.Buffer
	b.WriteByte('{')
	for _, r := range runIDRows() {
		v := runValue(r, o)
		if r.Omit && jsonEmpty(reflect.ValueOf(v)) {
			continue
		}
		j, err := json.Marshal(v)
		if err != nil {
			return nil
		}
		if b.Len() > 1 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, "%q:", r.RunID)
		b.Write(j)
	}
	b.WriteByte('}')
	return b.Bytes()
}

// HostConfig is the host config of seed under o: the fixed fault window,
// every row's Host setter in Table order, then the guest command lines. A
// swarm o must be resolved first: HostConfig panics on o.Swarm.
//
// Experimental: part of the raft sweep's option set (rows 5 and 6 of
// sim/SPEC.md Covers); it may change or be removed in any 0.x release
// (docs/compatibility.md).
func HostConfig(seed uint64, o RaftOptions) host.Config {
	if o.Swarm {
		panic("sim.HostConfig: resolve a -swarm run first (scenario.Resolve with the guest)")
	}
	c := host.Config{RunSpec: host.RunSpec{Crash: host.CrashOff, Seed: seed, Net: host.DefaultNet(), FaultFrom: faultFrom, FaultTo: faultTo}}
	for _, r := range Table {
		if r.Host != nil {
			r.Host(o, &c)
		}
	}
	c.Args = guestArgs(o)
	return c
}

// bind defines r's flag on fs by the type of r's field.
func bind(fs *flag.FlagSet, r Option, o *RaftOptions, raw map[string]*string) {
	if r.Raw {
		raw[r.Flag] = fs.String(r.Flag, "", r.Doc)
		return
	}
	switch p := r.Ptr(o).(type) {
	case *int:
		fs.IntVar(p, r.Flag, *p, r.Doc)
	case *bool:
		fs.BoolVar(p, r.Flag, *p, r.Doc)
	case *string:
		fs.StringVar(p, r.Flag, *p, r.Doc)
	case *float64:
		fs.Float64Var(p, r.Flag, *p, r.Doc)
	case *time.Duration:
		fs.DurationVar(p, r.Flag, *p, r.Doc)
	case *uint32: // -yield: a percent, parsed by host.ParseYield
		fs.Func(r.Flag, r.Doc, func(v string) error {
			n, err := host.ParseYield(v)
			*p = n
			return err
		})
	case *[]host.DiskPick:
		fs.Func(r.Flag, r.Doc, host.PickFlag(p))
	case encoding.TextUnmarshaler:
		fs.TextVar(p, r.Flag, reflect.ValueOf(p).Elem().Interface().(encoding.TextMarshaler), r.Doc)
	default:
		panic(fmt.Sprintf("sim.Register: -%s: no binding for %T", r.Flag, p))
	}
}

// resolve parses the raw flags into o, then validates o.
func resolve(o *RaftOptions, raw map[string]*string) error {
	if mix := *raw["mix"]; mix != "" {
		o.MixSpec = mix
		if err := host.ParseMix(mix, &o.Mix); err != nil {
			return err
		}
	}
	if extra := *raw["args"]; extra != "" {
		o.ExtraArgs = strings.Fields(extra)
	}
	if err := validate(*o); err != nil {
		return err
	}
	if modes := *raw["swarm-modes"]; modes != "" {
		if !o.Swarm {
			return fmt.Errorf("-swarm-modes needs -swarm")
		}
		m, err := host.ParseSwarmModes(modes)
		if err != nil {
			return err
		}
		o.SwarmModes = m
	}
	return checkTorn(*o)
}

// validate refuses flag combinations that mean nothing, in the order
// Register checked them.
func validate(o RaftOptions) error {
	if _, _, err := host.ParseSched(o.Sched); err != nil {
		return fmt.Errorf("-schedmode: %w", err)
	}
	switch {
	case (o.LivenessAt != 0 || o.LivenessBound != 0) && !o.Liveness:
		return fmt.Errorf("-liveness-at and -liveness-bound need -liveness")
	case o.KeepAlive != 0 && o.PowerLoss != host.PowerLossSilent:
		return fmt.Errorf("-keepalive needs -netpower silent")
	case o.LivenessAt < 0 || o.LivenessBound < 0:
		return fmt.Errorf("-liveness-at and -liveness-bound must be >= 0")
	case (o.RestartDelay != 0 || o.RestartMax != 0 || o.RestartInterval != 0) && !o.RestartOnExit:
		return fmt.Errorf("-restart-delay, -restart-max and -restart-interval need -restart-on-exit")
	case o.RestartDelay < 0 || o.RestartMax < 0 || o.RestartInterval < 0:
		return fmt.Errorf("-restart-delay, -restart-max and -restart-interval must be >= 0")
	}
	return nil
}

// checkTorn refuses a torn profile with torn crashes off.
func checkTorn(o RaftOptions) error {
	if o.Torn {
		return nil
	}
	if o.TornProfile != disk.TornPosix {
		return fmt.Errorf("-tornprofile %v needs -torn: with -torn=false no crash tears", o.TornProfile)
	}
	if slices.Contains(o.SwarmModes, host.SwarmModeTornProfile) {
		return fmt.Errorf("-swarm-modes %s needs -torn: with -torn=false no crash tears", host.SwarmModeTornProfile)
	}
	return nil
}

// genericArg is r's words by the generic rule: a set bool is the bare flag;
// another value is "-flag value" when r is Always, or when it is > 0 (Pos)
// or non-zero.
func genericArg(r Option, o RaftOptions) []string {
	v := reflect.ValueOf(r.Ptr(&o)).Elem()
	set := !v.IsZero()
	if r.Pos {
		set = v.CanInt() && v.Int() > 0 || v.CanFloat() && v.Float() > 0
	}
	switch {
	case v.Kind() == reflect.Bool:
		return when(v.Bool(), "-"+r.Flag)
	case r.Always || set:
		return []string{"-" + r.Flag, fmt.Sprint(v.Interface())}
	}
	return nil
}

// runValue is r's run-id value under o.
func runValue(r Option, o RaftOptions) any {
	if r.RunVal != nil {
		return r.RunVal(o)
	}
	return reflect.ValueOf(r.Ptr(&o)).Elem().Interface()
}

// runIDRows are the Table rows with a run-id key, in RunPos order.
func runIDRows() []Option {
	var rows []Option
	for _, r := range Table {
		if r.RunID != "" {
			rows = append(rows, r)
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].RunPos < rows[j].RunPos })
	return rows
}

// jsonEmpty is encoding/json's omitempty test.
func jsonEmpty(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Invalid:
		return true
	case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
		return v.Len() == 0
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64, reflect.Interface, reflect.Pointer:
		return v.IsZero()
	}
	return false
}

// guestArgs is the command line of guest id: -id, -n, -read, the client
// role, -getput, -bug, the liveness phase's client stop, then -args.
func guestArgs(o RaftOptions) func(id int) []string {
	n := servers(o)
	var liveArgs []string // before ExtraArgs, so an explicit -args flag wins
	if live := livenessSpec(o); live != nil {
		end := (live.At + live.Bound).D()
		liveArgs = []string{"-client-stop", end.String(), "-dump", (end + time.Second).String()}
	}
	return func(id int) []string {
		a := []string{"-id", fmt.Sprint(id), "-n", fmt.Sprint(n), "-read", o.ReadMode}
		if id == n {
			a = append(a, "-role", "client")
		}
		a = append(a, when(o.GetPut, "-getput")...)
		a = append(a, when(o.Bugs != "", "-bug", o.Bugs)...)
		a = append(a, liveArgs...)
		return append(a, o.ExtraArgs...)
	}
}

// setLiveness sets c's liveness phase; the run then stops no earlier than
// the phase's end plus livenessTail.
func setLiveness(o RaftOptions, c *host.Config) {
	c.Liveness = livenessSpec(o)
	if c.Liveness != nil {
		c.StopAt = max(c.StopAt, (c.Liveness.At+c.Liveness.Bound).D()+livenessTail)
	}
}

// setNoNetFault turns the network's random delay spikes and drops off.
func setNoNetFault(o RaftOptions, c *host.Config) {
	if o.NoNetFault {
		c.Net.SlowProb, c.Net.DropProb = 0, 0
	}
}

// livenessSpec is o's liveness phase with the defaults applied, its core
// unpinned; nil when off. A plan's phase wins.
func livenessSpec(o RaftOptions) *host.LivenessSpec {
	if o.Plan != nil && o.Plan.Liveness != nil {
		l := *o.Plan.Liveness
		return &l
	}
	if !o.Liveness {
		return nil
	}
	l := host.LivenessSpec{At: host.Dur(defaultLivenessAt), Bound: host.Dur(defaultLivenessBound)}
	if o.LivenessAt > 0 {
		l.At = host.Dur(o.LivenessAt)
	}
	if o.LivenessBound > 0 {
		l.Bound = host.Dur(o.LivenessBound)
	}
	return &l
}

// supervisorSpec is o's restart policy with the defaults applied; nil when
// off. A plan's policy wins.
func supervisorSpec(o RaftOptions) *host.SupervisorSpec {
	if o.Plan != nil && o.Plan.Supervisor != nil {
		sp := *o.Plan.Supervisor
		return &sp
	}
	if !o.RestartOnExit {
		return nil
	}
	sp := host.SupervisorSpec{Delay: host.Dur(defaultRestartDelay), Max: defaultRestartMax}
	if o.RestartDelay > 0 {
		sp.Delay = host.Dur(o.RestartDelay)
	}
	if o.RestartMax > 0 {
		sp.Max = o.RestartMax
	}
	if o.RestartInterval > 0 {
		sp.Interval = host.Dur(o.RestartInterval)
	}
	return &sp
}

// when is w if cond holds, else nil.
func when(cond bool, w ...string) []string {
	if cond {
		return w
	}
	return nil
}

// servers is o's server count; 0 runs defaultServers.
func servers(o RaftOptions) int {
	if o.Servers == 0 {
		return defaultServers
	}
	return o.Servers
}

// stopAt is o's run length; 0 runs defaultStop.
func stopAt(o RaftOptions) time.Duration {
	if o.StopAt == 0 {
		return defaultStop
	}
	return o.StopAt
}

// posString is d as a run-id string when > 0, else "" (omitted).
func posString(d time.Duration) string {
	if d > 0 {
		return d.String()
	}
	return ""
}

// schedNonDefault reports whether v names a run-queue order other than the
// default ("" and "random").
func schedNonDefault(v string) bool { return v != "" && v != host.SchedRandom }

// schedOpt is v as a run-id value: the default order "random" is "" (omitted).
func schedOpt(v string) string {
	if v == host.SchedRandom {
		return ""
	}
	return v
}

// swarmModes is o's -swarm-modes, sorted, only when -swarm is on.
func swarmModes(o RaftOptions) []string {
	if !o.Swarm || len(o.SwarmModes) == 0 {
		return nil
	}
	m := slices.Clone(o.SwarmModes)
	sort.Strings(m)
	return m
}

// pickOpts are the -faultpick values, sorted (host.PickArgs); nil = none.
func pickOpts(p []host.DiskPick) []string {
	var v []string
	for i, a := range host.PickArgs(p) {
		if i%2 == 1 {
			v = append(v, a)
		}
	}
	return v
}
