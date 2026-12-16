package crashtest

import (
	"errors"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
)

type apiRun struct {
	m    *KVModel          // exported model under test
	mark int64             // fake crash mark: candidates so far
	vals map[string][]byte // last written value per store key name
}

func newAPIRun(atSync bool, c *Crash) *apiRun {
	a := &apiRun{vals: map[string][]byte{}}
	a.m = newKVModelAPI(&Crash{}, func() uint64 { return 7 }, func() int64 { return a.mark }, atSync)
	if c != nil {
		a.m = NewKVModel(c, atSync)
	}
	return a
}
func (a *apiRun) done(op *Op, at int64, err error) *apiRun {
	a.mark = at
	op.Done(err)
	return a
}
func (a *apiRun) put(key uint32, at int64, err error) *apiRun {
	op, k, v := a.m.Put(key, 64)
	a.vals[string(k)] = v
	return a.done(op, at, err)
}
func (a *apiRun) del(key uint32, at int64, err error) *apiRun {
	op, _ := a.m.Delete(key)
	return a.done(op, at, err)
}
func (a *apiRun) sync(at int64, err error) *apiRun { return a.done(a.m.Sync(), at, err) }
func (a *apiRun) get(keep string, foreign bool) func([]byte) ([]byte, bool, error) {
	return func(k []byte) ([]byte, bool, error) {
		if foreign {
			return []byte("not-a-model-value"), true, nil
		}
		return a.vals[keep], string(k) == keep, nil
	}
}
func runCheck(fn func(r *recorder)) *recorder {
	r, done := &recorder{}, make(chan struct{})
	go func() {
		defer close(done)
		fn(r)
	}()
	<-done
	return r
}

// vacNoOps and vacSync are the exact vacuous fatals: the why clause must
// name the durability mode, so an atSync flip cannot pass as any vacuous
// text. Hand-built runs run on seed 7, NewKVModel runs on the native seed 1.
const (
	vacNoOps = "crashtest: vacuous run: the workload acked no operation, so nothing was checked (no operation returned nil) (seed=7)"
	vacSync  = "crashtest: vacuous run: the workload acked no operation, so nothing was checked (no Sync returned nil after a call that did) (seed=1)"
)

// TestKVModelCheck exercises KVModel with hand-built marks (except the
// atSync rows, which run on NewKVModel's real mark, 0 natively): all data
// rules, atSync, errored Done, return-time mark, vacuity, get errors, and
// log capping.
func TestKVModelCheck(t *testing.T) {
	crash := func(k int64) *Crash { return &Crash{crashed: true, k: k} }
	k0, k1 := string(kvKeyName(0)), string(kvKeyName(1))
	for _, tc := range []struct {
		name    string  // subcase label
		c       *Crash  // crash cut passed to Check
		want    string  // expected verdict (rule id, or "" = pass); vacuous rows hold the exact fatal
		a       *apiRun // model after ops
		keep    string  // store key returned with its last value; "" = all absent
		foreign bool    // true: return non-model bytes for every key
	}{
		{"put acked, key absent", crash(2), RuleAckedSurvives, newAPIRun(false, nil).put(1, 2, nil), "", false},
		{"delete acked, old value read", crash(2), RuleNoResurrection, newAPIRun(false, nil).put(1, 1, nil).del(1, 2, nil), k1, false},
		{"foreign bytes", crash(1), RulePrefixConsistency, newAPIRun(false, nil).put(1, 1, nil), "", true},
		{"atSync, Put returned, no Sync (crash)", crash(5), "", newAPIRun(true, crash(5)).put(0, 1, nil).sync(2, nil).put(1, 3, nil), k0, false},
		{"atSync, Put returned, no Sync (no crash)", &Crash{}, "", newAPIRun(true, &Crash{}).put(0, 1, nil).sync(2, nil).put(1, 3, nil), k0, false},
		{"errored Done is never acked", crash(2), "", newAPIRun(false, nil).put(0, 1, nil).put(1, 2, errStore), k0, false},
		{"Done mark at return, crash mid-call passes", crash(1), "", newAPIRun(false, nil).put(0, 0, nil).put(1, 2, nil), k0, false},
		{"Done mark at return, crash at return fails", crash(2), RuleAckedSurvives, newAPIRun(false, nil).put(0, 0, nil).put(1, 2, nil), k0, false},
		{"nothing acked (no ops)", crash(1), vacNoOps, newAPIRun(false, nil), "", false},
		{"nothing acked (errored Put)", crash(1), vacNoOps, newAPIRun(false, nil).put(1, 1, errStore), "", false},
		{"nothing acked (atSync without Sync)", crash(1), vacSync, newAPIRun(true, crash(1)).put(1, 1, nil), "", false},
		{"violation beats vacuous", crash(1), RulePrefixConsistency, newAPIRun(false, nil).put(1, 1, errStore), "", true},
		{"nothingWritten fails vacuous", &Crash{wroteNothing: true}, "vacuous", newAPIRun(false, nil).put(1, 1, nil), k1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// vacuous rows pin the exact fatal; rule rows pin the verdict only.
			r := runCheck(func(r *recorder) { tc.a.m.Check(r, tc.c, tc.a.get(tc.keep, tc.foreign)) })
			if verdict(r) != tc.want && (len(r.fatal) != 1 || r.fatal[0] != tc.want) {
				t.Fatalf("verdict %q (%q), want %q", verdict(r), r.fatal, tc.want)
			}
		})
	}
	a := newAPIRun(false, nil)
	for k := range uint32(12) {
		a.put(11-k, 1, nil)
	}
	// A get error at a crashed cut is readable-after-crash of the key, its
	// detail scrubbed of the directory; with no crash it stays the plain
	// failure naming the key.
	if r := runCheck(func(r *recorder) {
		a.m.Check(r, &Crash{Dir: "/tmp/d", crashed: true, k: 1}, func([]byte) ([]byte, bool, error) { return nil, false, errors.New("read /tmp/d/log: eio") })
	}); len(r.fatal) != 1 || !strings.HasPrefix(r.fatal[0], RuleReadableAfterCrash+": key k000000: read $DIR/log: eio; crash after candidate 1 (seed=7)") {
		t.Fatalf("crashed get error fatal = %q, want the rule of the key", r.fatal)
	}
	if r := runCheck(func(r *recorder) {
		a.m.Check(r, &Crash{}, func([]byte) ([]byte, bool, error) { return nil, false, errors.New("read /log: eio") })
	}); len(r.fatal) != 1 || !strings.Contains(r.fatal[0], "Get(k000000)") || !strings.Contains(r.fatal[0], "no crash") {
		t.Fatalf("no-crash get error fatal = %q, want the plain failure naming the key", r.fatal)
	}
	if r := runCheck(func(r *recorder) { a.m.Check(r, crash(1), a.get("", false)) }); len(r.logs) != maxLoggedViolations+1 || r.logs[maxLoggedViolations] != "crashtest: and 2 more violations" || !strings.Contains(r.logs[0], "key k000000") {
		t.Fatalf("logs = %q", r.logs)
	}
}

// TestKVModelNilAndConcurrent checks Check's and NewKVModel's nil refusals
// (R22), native seed 1, and -race.
func TestKVModelNilAndConcurrent(t *testing.T) {
	func() {
		defer func() {
			if s, _ := recover().(string); !strings.Contains(s, "Crash") {
				t.Fatalf("NewKVModel(nil) panic = %q", s)
			}
		}()
		NewKVModel(nil, false)
	}()
	c, m, called := &Crash{}, NewKVModel(&Crash{}, false), false
	if r := runCheck(func(r *recorder) {
		m.Check(r, nil, func([]byte) ([]byte, bool, error) {
			called = true
			return nil, false, nil
		})
	}); m.m.seed != 1 || len(r.fatal) != 1 || !strings.Contains(r.fatal[0], "Crash") || called {
		t.Fatalf("nil Crash: seed=%d fatal=%q called=%v", m.m.seed, r.fatal, called)
	}
	if r := runCheck(func(r *recorder) { m.Check(r, c, nil) }); len(r.fatal) != 1 || !strings.Contains(r.fatal[0], "get") {
		t.Fatalf("nil get: fatal=%q", r.fatal)
	}
	for _, km := range []*KVModel{nil, {}} {
		called := false
		if r := runCheck(func(r *recorder) {
			km.Check(r, c, func([]byte) ([]byte, bool, error) { called = true; return nil, false, nil })
		}); len(r.fatal) != 1 || r.fatal[0] != "crashtest: KVModel.Check: KVModel is nil" || called {
			t.Fatalf("nil KVModel: fatal=%q called=%v", r.fatal, called)
		}
	}
	var vals [4][]byte
	var wg sync.WaitGroup
	for g := range uint32(4) {
		wg.Go(func() {
			for range 8 {
				op, _, v := m.Put(g, 64)
				vals[g] = v
				op.Done(nil)
			}
		})
	}
	wg.Wait()
	m.Check(t, c, func(key []byte) ([]byte, bool, error) {
		n, _ := strconv.Atoi(string(key[1:]))
		return vals[n], true, nil
	})
}

// TestKVModelOpDonePanics pins Done's boundary (R21): a second Done on a
// recorded op (nil first, errored first, either second, and under atSync),
// and a nil or zero Op, panic with the sentinel message.
func TestKVModelOpDonePanics(t *testing.T) {
	must := func(label, want string, fn func()) {
		t.Helper()
		t.Run(label, func(t *testing.T) {
			defer func() {
				if s, ok := recover().(string); !ok || s != want {
					t.Fatalf("panic = %v, want %q", s, want)
				}
			}()
			fn()
		})
	}
	a := newAPIRun(false, nil)
	op, _, _ := a.m.Put(1, 64)
	op.Done(nil)
	must("second Done(nil)", "crashtest: Op.Done called twice", func() { op.Done(nil) })
	op, _, _ = a.m.Put(2, 64)
	op.Done(nil)
	must("Done(nil) then Done(err)", "crashtest: Op.Done called twice", func() { op.Done(errStore) })
	op, _, _ = a.m.Put(3, 64)
	op.Done(errStore)
	must("Done(err) then Done(nil)", "crashtest: Op.Done called twice", func() { op.Done(nil) })
	s := newAPIRun(true, nil).m.Sync()
	s.Done(nil)
	must("second Sync Done", "crashtest: Op.Done called twice", func() { s.Done(nil) })
	must("nil Op", "crashtest: Op.Done on nil Op", func() { (*Op)(nil).Done(nil) })
	must("zero Op", "crashtest: Op.Done on nil Op", func() { (&Op{}).Done(nil) })
}

func TestKVModelReportSiteChild(t *testing.T) {
	kind := os.Getenv("CRASHTEST_KV_MODEL_SITE")
	if kind == "" {
		t.Skip("run by TestKVModelReportSites")
	}
	a, c := newAPIRun(false, nil), &Crash{crashed: true, k: 2}
	switch kind {
	case RuleReadableAfterCrash:
		a.put(1, 1, nil).m.Check(t, c, func([]byte) ([]byte, bool, error) { return nil, false, errStore })
	case RulePrefixConsistency:
		a.put(1, 1, nil).m.Check(t, c, a.get("", true))
	case RuleAckedSurvives:
		a.put(1, 1, nil).m.Check(t, c, a.get("", false))
	case RuleNoResurrection:
		a.put(1, 1, nil).del(1, 2, nil).m.Check(t, c, a.get(string(kvKeyName(1)), false))
	case "vacuous":
		a.m.Check(t, c, a.get("", false))
	}
}

// TestKVModelReportSites pins Check's reporting sites as distinct file:line.
func TestKVModelReportSites(t *testing.T) {
	seen := map[string]string{}
	for _, tc := range []struct {
		kind, prefix, file string // child selector, expected failure prefix, expected source file
	}{
		{RuleReadableAfterCrash, RuleReadableAfterCrash + ": ", "rules.go"},
		{RulePrefixConsistency, RulePrefixConsistency + ": ", "rules.go"},
		{RuleAckedSurvives, RuleAckedSurvives + ": ", "rules.go"},
		{RuleNoResurrection, RuleNoResurrection + ": ", "rules.go"},
		{"vacuous", "crashtest: vacuous run: ", "kv_model_api.go"},
	} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestKVModelReportSiteChild$", "-test.v", "-test.count=1")
		cmd.Env = append(os.Environ(), "CRASHTEST_KV_MODEL_SITE="+tc.kind)
		b, err := cmd.CombinedOutput()
		m := regexp.MustCompile(`(?m)^\s+(\S+\.go):(\d+): ` + regexp.QuoteMeta(tc.prefix)).FindStringSubmatch(string(b))
		if err == nil || m == nil {
			t.Fatalf("%s: err=%v, want %q:\n%s", tc.kind, err, tc.prefix, b)
		}
		loc := m[1] + ":" + m[2]
		n, _ := strconv.Atoi(m[2])
		src, _ := os.ReadFile(m[1])
		if lines := strings.Split(string(src), "\n"); m[1] != tc.file || n < 1 || n > len(lines) || !strings.Contains(lines[n-1], "t.Fatalf(") {
			t.Errorf("%s: reported at %s, want t.Fatalf in %s", tc.kind, loc, tc.file)
		}
		if other, dup := seen[loc]; dup {
			t.Errorf("%s and %s share site %s", other, tc.kind, loc)
		}
		seen[loc] = tc.kind
	}
}
