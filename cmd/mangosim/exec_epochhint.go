package main

import (
	"fmt"
	"strings"
	"time"

	"go.escoza.com/mangosim/host"
)

// execHint returns the one-line report hint for recs, or "" when none applies.
// Only non-passing records are inspected, and the missing-exec-set hint takes
// priority over the clock-epoch hint across all tests and seeds of the run.
func execHint(imp map[string]bool, o *execOpts, recs [][]execRecord) string {
	var epoch string
	checkNoExec := !hasExecSet(imp)
	for _, ts := range recs {
		for _, r := range ts {
			if r.Class == clsPass {
				continue
			}
			if checkNoExec && looksLikeNoExec(r.out) {
				return noExecHint
			}
			if epoch == "" {
				epoch = epochHint(r.out, o)
			}
		}
	}
	return epoch
}

// execRealtimeRange returns the run's realtime clock window: from the run's
// start (o.epoch, or host.DefaultEpoch() when unset) through start +
// host.ClockPhaseMax + virtual limit.
func execRealtimeRange(o *execOpts) (start, end time.Time) {
	start = host.DefaultEpoch()
	var vlimit time.Duration
	if o != nil {
		if !o.epoch.IsZero() {
			start = o.epoch.UTC()
		}
		if o.vlimit > 0 {
			vlimit = o.vlimit
		}
	}
	return start, start.Add(host.ClockPhaseMax).Add(vlimit)
}

// nextUTCMidnight returns the UTC midnight strictly after t.
func nextUTCMidnight(t time.Time) time.Time {
	u := t.UTC()
	return time.Date(u.Year(), u.Month(), u.Day()+1, 0, 0, 0, 0, time.UTC)
}

// epochHint returns the MANGOSIM_CLOCK_EPOCH hint when any line of out holds
// "current time <T> is before <NB>" with both times RFC3339, <T> inside the
// run's realtime range and before <NB>, and the suggested next UTC midnight in
// host's accepted epoch window [host.EpochMin, host.EpochMax). Otherwise "".
func epochHint(out []string, o *execOpts) string {
	start, end := execRealtimeRange(o)
	for _, line := range out {
		if nb, ok := parseNotBefore(line, start, end); ok {
			suggest := nextUTCMidnight(nb)
			if suggest.Before(host.EpochMin) || !suggest.Before(host.EpochMax) {
				continue
			}
			return fmt.Sprintf("the simulated clock starts at %s, before this certificate's notBefore %s; set MANGOSIM_CLOCK_EPOCH=%s",
				start.Format(clockEpochForm), nb.UTC().Format(clockEpochForm), suggest.Format(clockEpochForm))
		}
	}
	return ""
}

// parseNotBefore scans line for "current time <T> is before <NB>" where both
// timestamps parse as RFC3339, <T> lies in [start, end], and <T> is before
// <NB>. It returns <NB> and true on the first valid match.
func parseNotBefore(line string, start, end time.Time) (time.Time, bool) {
	const prefix = "current time "
	const mid = " is before "
	for s := line; ; {
		i := strings.Index(s, prefix)
		if i < 0 {
			return time.Time{}, false
		}
		after := s[i+len(prefix):]
		sp := strings.IndexByte(after, ' ')
		if sp <= 0 || !strings.HasPrefix(after[sp:], mid) {
			s = after
			continue
		}
		rawT := after[:sp]
		rest := after[sp+len(mid):]
		nbTok := rest
		if k := strings.IndexAny(rest, " \t\r\n,;\"')]}"); k >= 0 {
			nbTok = rest[:k]
		}
		nbTok = strings.TrimRight(nbTok, ".:")
		cur, errT := time.Parse(time.RFC3339, rawT)
		nb, errNB := time.Parse(time.RFC3339, nbTok)
		if errT == nil && errNB == nil && !cur.Before(start) && !cur.After(end) && cur.Before(nb) {
			return nb, true
		}
		s = after
	}
}
