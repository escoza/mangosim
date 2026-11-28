package checker

import (
	"sort"
	"sync"
	"time"

	"github.com/anishathalye/porcupine"
)

// LinResult is the verdict of a per-key linearizability check (checkLin).
type LinResult struct {
	// Result is Illegal if any key is Illegal, else Unknown if any key is
	// Unknown, else Ok. An Unknown key never turns into Ok, and it never
	// hides an Illegal one: each key has its own verdict.
	Result  porcupine.CheckResult
	Keys    int      // distinct keys checked
	Illegal []string // keys whose history is not linearizable, sorted
	Unknown []string // keys porcupine could not decide in time, sorted
}

// keyModel is kvModel without the partition: checkLin hands it one key's
// history at a time.
var keyModel = func() porcupine.Model {
	m := kvModel
	m.Partition = nil
	return m
}()

// linCheckKey decides the history of one key within timeout (0: no limit).
// A variable so that tests can force an Unknown key.
var linCheckKey = func(h []porcupine.Operation, timeout time.Duration) porcupine.CheckResult {
	return porcupine.CheckOperationsTimeout(keyModel, h, timeout)
}

// checkLin checks a KV history for linearizability one key at a time. The
// model is a set of independent registers, and linearizability is local
// (Herlihy and Wing 1990, Theorem 1): a history is linearizable iff each
// key's sub-history is. So partitioning loses no violation that spans two
// operations on one key, and finds none across keys that the whole-history
// search would not (TestLinDifferential checks both against a brute-force
// search of the whole history).
//
// The keys are checked concurrently, each under the same wall-clock budget
// (as porcupine's own partitioned check), so the check takes at most about
// timeout. Unlike porcupine's partitioned check, which returns one verdict
// for the whole history, the result says which keys are Illegal and which
// ran out of time.
func checkLin(h []porcupine.Operation, timeout time.Duration) LinResult {
	by := map[string][]porcupine.Operation{}
	var keys []string
	for _, o := range h {
		k := o.Input.(kvIn).key
		if _, ok := by[k]; !ok {
			keys = append(keys, k)
		}
		by[k] = append(by[k], o)
	}
	sort.Strings(keys)
	res := make([]porcupine.CheckResult, len(keys))
	var wg sync.WaitGroup
	for i, k := range keys {
		wg.Add(1)
		go func(i int, sub []porcupine.Operation) {
			defer wg.Done()
			res[i] = linCheckKey(sub, timeout)
		}(i, by[k])
	}
	wg.Wait()
	return linCombine(keys, res)
}

// linCombine folds per-key verdicts (keys sorted, res[i] the verdict of
// keys[i]) into one LinResult.
func linCombine(keys []string, res []porcupine.CheckResult) LinResult {
	l := LinResult{Result: porcupine.Ok, Keys: len(keys)}
	for i, k := range keys {
		switch res[i] {
		case porcupine.Ok:
		case porcupine.Illegal:
			l.Illegal = append(l.Illegal, k)
		default: // Unknown, or anything porcupine may add: never a pass
			l.Unknown = append(l.Unknown, k)
		}
	}
	switch {
	case len(l.Illegal) > 0:
		l.Result = porcupine.Illegal
	case len(l.Unknown) > 0:
		l.Result = porcupine.Unknown
	}
	return l
}
