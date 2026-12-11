package main

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"go.escoza.com/mangosim/host"
)

// reportWith runs execPlan.report on synthetic records and returns the exit
// code, printed summary output, and the filled report.
func reportWith(t *testing.T, imp map[string]bool, o *execOpts, tests []string, recs [][]execRecord) (int, string, *execReport) {
	t.Helper()
	opts := &execOpts{vlimit: time.Hour}
	if o != nil {
		*opts = *o
	}
	if opts.out == "" {
		opts.out = t.TempDir()
	}
	rep := &execReport{
		Package:     "example.com/epochhint",
		GuestSHA256: strings.Repeat("0", 64),
		Seeds:       "1:1",
		Faults:      "none",
		Timeout:     "1m0s",
		Net:         "in-guest fake, no faults",
		StdSets:     "none",
		Sched:       "none",
		Compat:      "none",
	}
	x := &execPlan{o: opts, imp: imp, rep: rep}
	var so bytes.Buffer
	rc, err := x.report(tests, recs, &so)
	if err != nil {
		t.Fatalf("execPlan.report: %v", err)
	}
	return rc, so.String(), rep
}

// TestExecEpochHint checks the MANGOSIM_CLOCK_EPOCH report hint across edge
// cases through execPlan.report (the end-to-end fixture run lives in
// TestExecClockEpochCert):
//   - passing records never emit a hint (even with not-yet-valid output);
//   - non-matching x509 errors (expired "is after", unknown authority, equal or
//     reversed timestamps) emit no hint;
//   - <T> must lie within the run's realtime range [start, start +
//     host.ClockPhaseMax + virtual limit];
//   - <T> and <NB> must both parse as RFC3339, and every terminator in the
//     <NB> stop and trim-right sets ends <NB>;
//   - <NB> is rounded strictly up to the next UTC midnight (never at or before
//     notBefore, accepted on the inside edge of host.EpochMax, omitted past it,
//     and a past-EpochMax line does not stop later valid lines from matching);
//   - across multiple failing records the first valid epoch hint wins regardless
//     of record order;
//   - the missing-exec-set hint keeps priority over the epoch hint;
//   - the hint is report text only: class, rollup and exit code are unchanged.
func TestExecEpochHint(t *testing.T) {
	defStart := host.DefaultEpoch()
	defStartStr := defStart.Format(clockEpochForm)
	defEnd := defStart.Add(host.ClockPhaseMax).Add(time.Hour)
	sampleNB := defStart.Add(host.ClockPhaseMax).Add(16*24*time.Hour + 4*time.Hour + 9*time.Minute)
	sampleNBStr := sampleNB.Format(clockEpochForm)
	sampleDay := time.Date(sampleNB.Year(), sampleNB.Month(), sampleNB.Day(), 0, 0, 0, 0, time.UTC)
	sampleSuggest := sampleDay.AddDate(0, 0, 1).Format(clockEpochForm)
	notBeforeLine := fmt.Sprintf("    clockepoch_test.go:41: verify at %s: x509: certificate has expired or is not yet valid: current time %s is before %s", defStartStr, defStartStr, sampleNBStr)
	wantDefaultHnt := fmt.Sprintf("the simulated clock starts at %s, before this certificate's notBefore %s; set MANGOSIM_CLOCK_EPOCH=%s", defStartStr, sampleNBStr, sampleSuggest)
	withExecSet := map[string]bool{host.ImportModule + ".proc_spawn": true}

	t.Run("pass_record_ignored", func(t *testing.T) {
		rc, out, rep := reportWith(t, withExecSet, nil, []string{"TestPass"}, [][]execRecord{{
			{Test: "TestPass", Seed: 1, Class: clsPass, out: []string{notBeforeLine}},
		}})
		if rc != 0 || rep.Hint != "" || strings.Contains(out, "mangosim exec: hint:") {
			t.Errorf("passing record with not-yet-valid output: rc %d, hint %q, want 0 and empty\n%s", rc, rep.Hint, out)
		}
	})

	t.Run("non_matching_x509", func(t *testing.T) {
		for _, tc := range []struct {
			name string // test case label
			line string // synthetic guest output line
		}{
			{"expired_is_after", "x509: certificate has expired or is not yet valid: current time " + defStartStr + " is after " + defStart.Add(-169*24*time.Hour).Format(clockEpochForm)},
			{"unknown_authority", "x509: certificate signed by unknown authority"},
			{"hostname_mismatch", "x509: certificate is valid for a.example, not b.example"},
			{"equal_timestamps", "x509: certificate has expired or is not yet valid: current time " + defStartStr + " is before " + defStartStr},
			{"notbefore_earlier_than_cur", "x509: certificate has expired or is not yet valid: current time " + defStart.Add(24*time.Hour).Format(clockEpochForm) + " is before " + defStartStr},
			{"ordinary_fail", "    foo_test.go:10: expected 1, got 2"},
		} {
			_, _, rep := reportWith(t, withExecSet, nil, []string{"TestX"}, [][]execRecord{{
				{Test: "TestX", Seed: 1, Class: clsFail, out: []string{tc.line}},
			}})
			if rep.Hint != "" {
				t.Errorf("%s: got hint %q, want empty", tc.name, rep.Hint)
			}
		}
	})

	t.Run("range_check", func(t *testing.T) {
		customEpoch := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
		customEnd := customEpoch.Add(host.ClockPhaseMax).Add(2 * time.Hour)
		customNB := customEnd.Add(70*time.Hour + 9*time.Minute)
		customNBStr := customNB.Format(clockEpochForm)
		customSuggest := time.Date(customNB.Year(), customNB.Month(), customNB.Day()+1, 0, 0, 0, 0, time.UTC).Format(clockEpochForm)
		wantCustomHnt := fmt.Sprintf("the simulated clock starts at %s, before this certificate's notBefore %s; set MANGOSIM_CLOCK_EPOCH=%s",
			customEpoch.Format(clockEpochForm), customNBStr, customSuggest)
		for _, tc := range []struct {
			name     string        // test case label
			epoch    time.Time     // run's MANGOSIM_CLOCK_EPOCH; zero = host.DefaultEpoch()
			vlimit   time.Duration // run's MANGOSIM_VIRTUAL_LIMIT
			cur      string        // <T> in the synthetic x509 line
			nb       string        // <NB> in the synthetic x509 line
			wantHint string        // expected rep.Hint; "" = no hint
		}{
			{"at_default_start", time.Time{}, time.Hour, defStartStr, sampleNBStr, wantDefaultHnt},
			{"at_default_start_with_offset", time.Time{}, time.Hour, defStart.In(time.FixedZone("plus2", 2*3600)).Format(time.RFC3339), sampleNBStr, wantDefaultHnt},
			{"at_default_end", time.Time{}, time.Hour, defEnd.Format(clockEpochForm), sampleNBStr, wantDefaultHnt},
			{"before_default_start", time.Time{}, time.Hour, defStart.Add(-time.Second).Format(clockEpochForm), sampleNBStr, ""},
			{"after_default_end", time.Time{}, time.Hour, defEnd.Add(time.Second).Format(clockEpochForm), sampleNBStr, ""},
			{"far_future_host_time", time.Time{}, time.Hour, defEnd.Add(185 * 24 * time.Hour).Format(clockEpochForm), defEnd.Add(365 * 24 * time.Hour).Format(clockEpochForm), ""},
			{"custom_before_start", customEpoch, 2 * time.Hour, customEpoch.Add(-151 * 24 * time.Hour).Format(clockEpochForm), customNBStr, ""},
			{"custom_at_start", customEpoch, 2 * time.Hour, customEpoch.Format(clockEpochForm), customNBStr, wantCustomHnt},
			{"custom_at_end", customEpoch, 2 * time.Hour, customEnd.Format(clockEpochForm), customNBStr, wantCustomHnt},
			{"custom_after_end", customEpoch, 2 * time.Hour, customEnd.Add(time.Second).Format(clockEpochForm), customNBStr, ""},
		} {
			line := "x509: certificate has expired or is not yet valid: current time " + tc.cur + " is before " + tc.nb
			_, _, rep := reportWith(t, withExecSet, &execOpts{epoch: tc.epoch, vlimit: tc.vlimit}, []string{"TestRange"}, [][]execRecord{{
				{Test: "TestRange", Seed: 1, Class: clsFail, out: []string{line}},
			}})
			if rep.Hint != tc.wantHint {
				t.Errorf("%s: hint = %q, want %q", tc.name, rep.Hint, tc.wantHint)
			}
		}
	})

	t.Run("non_rfc3339", func(t *testing.T) {
		for _, tc := range []struct {
			name     string // test case label
			line     string // synthetic guest output line
			wantHint string // expected rep.Hint; "" = no hint
		}{
			{"cur_date_only", "current time " + defStart.Format(time.DateOnly) + " is before " + sampleNBStr, ""},
			{"cur_no_tz", "current time " + defStart.Format("2006-01-02T15:04:05") + " is before " + sampleNBStr, ""},
			{"cur_garbage", "current time now is before " + sampleNBStr, ""},
			{"cur_trailing_junk", "current time " + defStartStr + "foo is before " + sampleNBStr, ""},
			{"nb_date_only", "current time " + defStartStr + " is before " + sampleNB.Format(time.DateOnly), ""},
			{"nb_no_tz", "current time " + defStartStr + " is before " + sampleNB.Format("2006-01-02T15:04:05"), ""},
			{"nb_garbage", "current time " + defStartStr + " is before tomorrow", ""},
			{"nb_trailing_junk", "current time " + defStartStr + " is before " + sampleNBStr + "foo", ""},
			{"nb_empty", "current time " + defStartStr + " is before ", ""},
			{"wrapped_in_quotes", `err="x509: current time ` + defStartStr + ` is before ` + sampleNBStr + `"`, wantDefaultHnt},
			{"wrapped_in_parens", "tls (current time " + defStartStr + " is before " + sampleNBStr + "): retry", wantDefaultHnt},
			{"trailing_period", "current time " + defStartStr + " is before " + sampleNBStr + ".", wantDefaultHnt},
			{"second_occurrence_valid", "current time bad is before bad; current time " + defStartStr + " is before " + sampleNBStr, wantDefaultHnt},
		} {
			_, _, rep := reportWith(t, withExecSet, nil, []string{"TestParse"}, [][]execRecord{{
				{Test: "TestParse", Seed: 1, Class: clsFail, out: []string{tc.line}},
			}})
			if rep.Hint != tc.wantHint {
				t.Errorf("%s: hint = %q, want %q", tc.name, rep.Hint, tc.wantHint)
			}
		}
	})

	t.Run("terminators", func(t *testing.T) {
		for _, ch := range []byte(nbStop) {
			line := "current time " + defStartStr + " is before " + sampleNBStr + string(ch) + "retrying"
			_, _, rep := reportWith(t, withExecSet, nil, []string{"TestTerm"}, [][]execRecord{{
				{Test: "TestTerm", Seed: 1, Class: clsFail, out: []string{line}},
			}})
			if rep.Hint != wantDefaultHnt {
				t.Errorf("stop %q: hint = %q, want %q", ch, rep.Hint, wantDefaultHnt)
			}
		}
		for _, ch := range []byte(nbTrim) {
			line := "current time " + defStartStr + " is before " + sampleNBStr + string(ch)
			_, _, rep := reportWith(t, withExecSet, nil, []string{"TestTrim"}, [][]execRecord{{
				{Test: "TestTrim", Seed: 1, Class: clsFail, out: []string{line}},
			}})
			if rep.Hint != wantDefaultHnt {
				t.Errorf("trim %q: hint = %q, want %q", ch, rep.Hint, wantDefaultHnt)
			}
		}

		// The floor: nbStop and nbTrim keep every byte of these literals. This
		// is the one allowed copy of the sets; a byte removed from either
		// source constant fails here.
		for _, ch := range []byte(" \t\r\n,;\"')]}") {
			if strings.IndexByte(nbStop, ch) < 0 {
				t.Errorf("nbStop %q: floor byte %q is missing", nbStop, ch)
			}
		}
		for _, ch := range []byte(".:") {
			if strings.IndexByte(nbTrim, ch) < 0 {
				t.Errorf("nbTrim %q: floor byte %q is missing", nbTrim, ch)
			}
		}
		// The alphabet: a stop byte inside an RFC3339 timestamp would cut the
		// timestamp inside its own text.
		for _, ch := range []byte(nbStop) {
			if strings.IndexByte("0123456789-:TZtz+.", ch) >= 0 {
				t.Errorf("nbStop %q: byte %q occurs in the RFC3339 alphabet", nbStop, ch)
			}
		}
		// The end: a trim byte an RFC3339 value can end with would trim the
		// timestamp itself.
		for _, ch := range []byte(nbTrim) {
			if strings.IndexByte("0123456789Zz", ch) >= 0 {
				t.Errorf("nbTrim %q: byte %q can end an RFC3339 value", nbTrim, ch)
			}
		}
		// The edge: both sets must be non-empty.
		if len(nbStop) == 0 || len(nbTrim) == 0 {
			t.Errorf("empty set: nbStop %q, nbTrim %q; both must be non-empty", nbStop, nbTrim)
		}
	})

	t.Run("rounding_next_midnight", func(t *testing.T) {
		yearEnd := time.Date(sampleNB.Year(), 12, 31, 12, 0, 0, 0, time.UTC)
		nbPlus5 := time.Date(sampleNB.Year(), sampleNB.Month(), sampleNB.Day(), 4, 9, 0, 0, time.FixedZone("plus5", 5*3600))
		inMax := host.EpochMax.Add(-36 * time.Hour)
		for _, tc := range []struct {
			name        string // test case label
			nb          string // <NB> in the synthetic x509 line
			wantNB      string // formatted <NB> in the hint; "" when no hint expected
			wantSuggest string // expected MANGOSIM_CLOCK_EPOCH value; "" when no hint expected
		}{
			{"mid_day", sampleNBStr, sampleNBStr, sampleSuggest},
			{"exact_midnight", sampleDay.Format(clockEpochForm), sampleDay.Format(clockEpochForm), sampleDay.AddDate(0, 0, 1).Format(clockEpochForm)},
			{"one_second_before_midnight", sampleDay.Add(24*time.Hour - time.Second).Format(clockEpochForm), sampleDay.Add(24*time.Hour - time.Second).Format(clockEpochForm), sampleDay.AddDate(0, 0, 1).Format(clockEpochForm)},
			{"year_rollover", yearEnd.Format(clockEpochForm), yearEnd.Format(clockEpochForm), time.Date(sampleNB.Year()+1, 1, 1, 0, 0, 0, 0, time.UTC).Format(clockEpochForm)},
			{"non_utc_offset", nbPlus5.Format(time.RFC3339), nbPlus5.UTC().Format(clockEpochForm), sampleDay.Format(clockEpochForm)},
			{"inside_epoch_max", inMax.Format(clockEpochForm), inMax.Format(clockEpochForm), host.EpochMax.Add(-24 * time.Hour).Format(clockEpochForm)},
			{"past_epoch_max_omitted", host.EpochMax.Add(-12 * time.Hour).Format(clockEpochForm), "", ""},
		} {
			line := "x509: certificate has expired or is not yet valid: current time " + defStartStr + " is before " + tc.nb
			_, _, rep := reportWith(t, withExecSet, nil, []string{"TestRound"}, [][]execRecord{{
				{Test: "TestRound", Seed: 1, Class: clsFail, out: []string{line}},
			}})
			if tc.wantSuggest == "" {
				if rep.Hint != "" {
					t.Errorf("%s: got hint %q, want empty", tc.name, rep.Hint)
				}
				continue
			}
			want := "the simulated clock starts at " + defStartStr + ", before this certificate's notBefore " + tc.wantNB + "; set MANGOSIM_CLOCK_EPOCH=" + tc.wantSuggest
			if rep.Hint != want {
				t.Errorf("%s: hint = %q, want %q", tc.name, rep.Hint, want)
			}
			sug, err := parseClockEpoch(tc.wantSuggest)
			if err != nil {
				t.Fatalf("%s: parseClockEpoch(%q): %v", tc.name, tc.wantSuggest, err)
			}
			nbParsed, err := time.Parse(time.RFC3339, tc.nb)
			if err != nil {
				t.Fatalf("%s: time.Parse(%q): %v", tc.name, tc.nb, err)
			}
			if !sug.After(nbParsed) {
				t.Errorf("%s: suggested %s is not strictly after notBefore %s", tc.name, sug, nbParsed)
			}
		}
	})

	t.Run("out_of_window_then_valid", func(t *testing.T) {
		for _, tc := range []struct {
			name string // test case label
			line string // first line whose suggestion is >= host.EpochMax
		}{
			{"at_epoch_max", "x509: certificate has expired or is not yet valid: current time " + defStartStr + " is before " + host.EpochMax.Add(-12*time.Hour).Format(clockEpochForm)},
			{"past_2100", "x509: certificate has expired or is not yet valid: current time " + defStartStr + " is before " + host.EpochMax.Add(151*24*time.Hour).Format(clockEpochForm)},
		} {
			_, _, rep := reportWith(t, withExecSet, nil, []string{"TestSkip"}, [][]execRecord{{
				{Test: "TestSkip", Seed: 1, Class: clsFail, out: []string{tc.line, notBeforeLine}},
			}})
			if rep.Hint != wantDefaultHnt {
				t.Errorf("%s: hint = %q, want %q", tc.name, rep.Hint, wantDefaultHnt)
			}
		}
	})

	t.Run("record_order", func(t *testing.T) {
		ordinaryLine := "    other_test.go:10: expected 1, got 2"
		laterNBLine := fmt.Sprintf("    clockepoch_test.go:41: verify at %s: x509: certificate has expired or is not yet valid: current time %s is before %s", defStartStr, defStartStr, sampleNB.Add(47*24*time.Hour).Format(clockEpochForm))
		for _, tc := range []struct {
			name  string         // test case label
			tests []string       // test names in report order
			recs  [][]execRecord // records per test
		}{
			{
				"cert_then_ordinary",
				[]string{"TestCert", "TestOther"},
				[][]execRecord{
					{{Test: "TestCert", Seed: 1, Class: clsFail, out: []string{notBeforeLine}}},
					{{Test: "TestOther", Seed: 1, Class: clsFail, out: []string{ordinaryLine}}},
				},
			},
			{
				"ordinary_then_cert",
				[]string{"TestOther", "TestCert"},
				[][]execRecord{
					{{Test: "TestOther", Seed: 1, Class: clsFail, out: []string{ordinaryLine}}},
					{{Test: "TestCert", Seed: 1, Class: clsFail, out: []string{notBeforeLine}}},
				},
			},
			{
				"two_certs_first_wins",
				[]string{"TestCert1", "TestCert2"},
				[][]execRecord{
					{{Test: "TestCert1", Seed: 1, Class: clsFail, out: []string{notBeforeLine}}},
					{{Test: "TestCert2", Seed: 1, Class: clsFail, out: []string{laterNBLine}}},
				},
			},
		} {
			_, _, rep := reportWith(t, withExecSet, nil, tc.tests, tc.recs)
			if rep.Hint != wantDefaultHnt {
				t.Errorf("%s: hint = %q, want %q", tc.name, rep.Hint, wantDefaultHnt)
			}
		}
	})

	t.Run("no_exec_priority", func(t *testing.T) {
		noExecLine := `    exec_test.go:12: exec: "echo": executable file not found in $PATH`
		// Both failures in one record, without exec set: no-exec hint wins.
		_, _, rep := reportWith(t, nil, nil, []string{"TestBoth"}, [][]execRecord{{
			{Test: "TestBoth", Seed: 1, Class: clsFail, out: []string{notBeforeLine, noExecLine}},
		}})
		if rep.Hint != noExecHint {
			t.Errorf("same record without exec set: hint = %q, want noExecHint", rep.Hint)
		}
		// Earlier test has cert not-yet-valid, later test has no-exec failure:
		// no-exec hint still wins across tests.
		_, _, rep = reportWith(t, nil, nil, []string{"TestCert", "TestExec"}, [][]execRecord{
			{{Test: "TestCert", Seed: 1, Class: clsFail, out: []string{notBeforeLine}}},
			{{Test: "TestExec", Seed: 1, Class: clsFail, out: []string{noExecLine}}},
		})
		if rep.Hint != noExecHint {
			t.Errorf("across tests without exec set: hint = %q, want noExecHint", rep.Hint)
		}
		// With the exec set present, noExecHint does not apply so epoch hint is shown.
		_, _, rep = reportWith(t, withExecSet, nil, []string{"TestBoth"}, [][]execRecord{{
			{Test: "TestBoth", Seed: 1, Class: clsFail, out: []string{notBeforeLine, noExecLine}},
		}})
		if rep.Hint != wantDefaultHnt {
			t.Errorf("with exec set: hint = %q, want %q", rep.Hint, wantDefaultHnt)
		}
	})

	t.Run("report_preserves_verdict", func(t *testing.T) {
		rcPlain, _, repPlain := reportWith(t, withExecSet, nil, []string{"TestV"}, [][]execRecord{{
			{Test: "TestV", Seed: 1, Class: clsFail, Reason: "exit 1", out: []string{"    v_test.go:5: boom"}},
		}})
		rcHint, _, repHint := reportWith(t, withExecSet, nil, []string{"TestV"}, [][]execRecord{{
			{Test: "TestV", Seed: 1, Class: clsFail, Reason: "exit 1", out: []string{notBeforeLine}},
		}})
		if rcHint != rcPlain || repHint.Exit != repPlain.Exit {
			t.Errorf("exit changed: plain %d/%d vs hint %d/%d", rcPlain, repPlain.Exit, rcHint, repHint.Exit)
		}
		if repHint.Tests[0].Rollup != repPlain.Tests[0].Rollup || repHint.Tests[0].Seeds[0].Class != repPlain.Tests[0].Seeds[0].Class {
			t.Errorf("verdict changed: plain %s/%s vs hint %s/%s",
				repPlain.Tests[0].Rollup, repPlain.Tests[0].Seeds[0].Class,
				repHint.Tests[0].Rollup, repHint.Tests[0].Seeds[0].Class)
		}
		if repPlain.Hint != "" || repHint.Hint != wantDefaultHnt {
			t.Errorf("hints: plain %q, hint %q; want empty and %q", repPlain.Hint, repHint.Hint, wantDefaultHnt)
		}
	})
}
