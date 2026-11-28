package host

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"go.escoza.com/mangosim/disk"
)

// A header is refused as newer when its version, or its embedded plan's, is
// above what this release reads, before any other check; a negative version
// is a bad header; absent, 0 and 1 read as version 1. Each row runs through
// ParseTraceFile and through CheckTraceVersion on the line alone.
func TestTraceVersionRows(t *testing.T) {
	const base = `"guest_sha256":"g","host":"h1","go":"go1","seed":1,"args":null`
	newer := "recorded by a newer mangosim (header version "
	for _, tc := range []struct {
		name, json, want string // want: "" accepted, else a substring of the error
	}{
		{"absent", `{` + base + `}`, ""},
		{"version -1", `{"version":-1,` + base + `}`, "bad trace header: version -1"},
		{"version 0", `{"version":0,` + base + `}`, ""},
		{"version 1", `{"version":1,` + base + `}`, ""},
		{"version 2", `{"version":2,` + base + `}`, newer + "2, this one reads up to 1); replay it with the release that recorded it (host h1)"},
		{"version 3", `{"version":3,` + base + `}`, newer + "3,"},
		// Far above: a guard that refuses only the next few versions fails
		// these. 2^63 overflows int, so the loose decode fails: a bad header.
		{"version 1000", `{"version":1000,` + base + `}`, newer + "1000, this one reads up to 1)"},
		{"version MaxInt64", `{"version":9223372036854775807,` + base + `}`, newer + "9223372036854775807,"},
		{"version 2^63", `{"version":9223372036854775808,` + base + `}`, "bad trace header: json: cannot unmarshal number 9223372036854775808"},
		{"version 2, unknown disk model", `{"version":2,` + base + `,"disk":"zfs+linux"}`, newer + "2,"},
		{"version 2, unknown key", `{"version":2,` + base + `,"newkey":{"a":1}}`, newer + "2,"},
		{"version 1, unknown disk model", `{"version":1,` + base + `,"disk":"zfs+linux"}`, "bad trace header (written by another mangosim?)"},
		{"plan version 2", `{` + base + `,"plan":{"format":"mangosim-fault-plan","version":2,"seed":1,"faults":[]}}`, "recorded by a newer mangosim (embedded plan version 2, this one reads up to 1)"},
		{"header 1, plan version 2", `{"version":1,` + base + `,"plan":{"format":"mangosim-fault-plan","version":2,"seed":1,"faults":[]}}`, "embedded plan version 2,"},
		{"plan version 3", `{` + base + `,"plan":{"format":"mangosim-fault-plan","version":3,"seed":1,"faults":[]}}`, "embedded plan version 3,"},
		{"plan version 1000", `{` + base + `,"plan":{"format":"mangosim-fault-plan","version":1000,"seed":1,"faults":[]}}`, "embedded plan version 1000, this one reads up to 1)"},
		{"plan version MaxInt64", `{` + base + `,"plan":{"format":"mangosim-fault-plan","version":9223372036854775807,"seed":1,"faults":[]}}`, "embedded plan version 9223372036854775807,"},
		{"plan version 2^63", `{` + base + `,"plan":{"format":"mangosim-fault-plan","version":9223372036854775808,"seed":1,"faults":[]}}`, "bad trace header: json: cannot unmarshal number 9223372036854775808"},
		{"plan version 1", `{` + base + `,"plan":{"format":"mangosim-fault-plan","version":1,"seed":1,"faults":[]}}`, ""},
		{"plan version 0", `{` + base + `,"plan":{"seed":1,"faults":[]}}`, ""},
		{"plan null", `{` + base + `,"plan":null}`, ""},
		{"version a string", `{"version":"2",` + base + `}`, "bad trace header: "},
		{"version a float", `{"version":2.5,` + base + `}`, "bad trace header: "},
		{"not JSON", `version 2`, "bad trace header: "},
		{"CRLF", `{"version":2,` + base + "}\r", newer + "2,"},
		{"trailing space", `{"version":1,` + base + `} `, ""},
		{"trailing comment", `{"version":1,` + base + `} # c`, "bad trace header: "},
		{"two objects", `{"version":1,` + base + `} {"version":2}`, "bad trace header: "},
	} {
		_, _, err := ParseTraceFile(headerLine(tc.json))
		line := []byte(headerPrefix + tc.json)
		got := map[string]error{"ParseTraceFile": err, "CheckTraceVersion": CheckTraceVersion(line)}
		if strings.Contains(tc.want, "another mangosim") && got["CheckTraceVersion"] == nil {
			delete(got, "CheckTraceVersion") // the disk model is ParseTraceFile's check, after the version
		}
		for name, e := range got {
			switch {
			case tc.want == "" && e != nil:
				t.Errorf("%s: %s: %v, want accepted", tc.name, name, e)
			case tc.want != "" && (e == nil || !strings.Contains(e.Error(), tc.want)):
				t.Errorf("%s: %s: %v, want %q", tc.name, name, e, tc.want)
			}
		}
	}
	for _, l := range []string{"", "#mangosim-trace-header {}", "# MANGOSIM-TRACE-HEADER {}", "0.000000000 sim x"} {
		if err := CheckTraceVersion([]byte(l)); err == nil || !strings.Contains(err.Error(), "header line") {
			t.Errorf("CheckTraceVersion(%q) = %v, want the no-header error", l, err)
		}
	}
}

// A plan of this format with a version above PlanVersion is refused as
// newer whatever keys it holds; every other plan goes through the strict
// decode as before. Rows: format {this, other, absent} x version {0, 1, 2},
// with and without an unknown key.
func TestPlanVersionRows(t *testing.T) {
	newer := "fault plan: written by a newer mangosim (plan version "
	for _, tc := range []struct {
		format, extra string // format: the "format" member, "" for none
		version       string // the version as written in the JSON
		want          string // "" accepted, else a substring of the error
	}{
		{`"format":"mangosim-fault-plan",`, "", "0", "version 0, this host reads version 1"},
		{`"format":"mangosim-fault-plan",`, "", "1", ""},
		{`"format":"mangosim-fault-plan",`, "", "2", newer + "2, this one reads up to 1)"},
		{`"format":"mangosim-fault-plan",`, "", "3", newer + "3,"},
		{`"format":"mangosim-fault-plan",`, "", "1000", newer + "1000, this one reads up to 1)"},
		{`"format":"mangosim-fault-plan",`, "", "9223372036854775807", newer + "9223372036854775807,"},
		{`"format":"mangosim-fault-plan",`, "", "9223372036854775808", "fault plan: json: cannot unmarshal number 9223372036854775808"},
		{`"format":"mangosim-fault-plan",`, `,"newkey":1`, "1000", newer + "1000,"},
		{`"format":"mangosim-fault-plan",`, `,"newkey":1`, "9223372036854775807", newer + "9223372036854775807,"},
		{`"format":"mangosim-fault-plan",`, `,"newkey":1`, "9223372036854775808", "fault plan: json: cannot unmarshal number 9223372036854775808"},
		{`"format":"mangosim-fault-plan",`, `,"newkey":1`, "0", "unknown field"},
		{`"format":"mangosim-fault-plan",`, `,"newkey":1`, "1", "unknown field"},
		{`"format":"mangosim-fault-plan",`, `,"newkey":1`, "2", newer + "2,"},
		{`"format":"mangosim-fault-plan",`, `,"faults":"later"`, "2", newer + "2,"},
		{`"format":"other",`, "", "0", `format "other"`},
		{`"format":"other",`, "", "1", `format "other"`},
		{`"format":"other",`, "", "2", `format "other"`},
		{`"format":"other",`, `,"newkey":1`, "2", "unknown field"},
		{``, "", "1", `format ""`},
		{``, "", "2", `format ""`},
		{`"format":"mangosim-fault-plan2",`, "", "2", `format "mangosim-fault-plan2"`},
		{`"format":"mangosim-fault-pla",`, "", "2", `format "mangosim-fault-pla"`},
	} {
		b := `{` + tc.format + `"version":` + tc.version + `,"seed":3`
		if !strings.Contains(tc.extra, `"faults"`) {
			b += `,"faults":[]`
		}
		b += tc.extra + `}`
		_, err := ParsePlan([]byte(b))
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v, want accepted", b, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: %v, want %q", b, err, tc.want)
		}
	}
	// A version that is not a number fails the loose decode and goes to
	// the strict one.
	if _, err := ParsePlan([]byte(`{"format":"mangosim-fault-plan","version":"2","seed":3,"faults":[]}`)); err == nil || strings.Contains(err.Error(), "newer") {
		t.Errorf("string version: %v, want a decode error", err)
	}
}

// Marshal writes no "version" key at version 1, even when the caller set
// Version, so every trace file keeps its bytes; with a table whose hard key
// is from version 2 it writes "version":2 in a header that uses that key,
// and this release refuses the file it wrote.
func TestHeaderMarshalVersion(t *testing.T) {
	topKeys := func(file []byte) map[string]json.RawMessage {
		t.Helper()
		line, _, _ := bytes.Cut(file, []byte("\n"))
		var m map[string]json.RawMessage
		if err := json.Unmarshal(line[len(headerPrefix):], &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	body := []byte("0.000000000 sim x\n")
	h := NewHeader([]byte("w"), 1, []string{"-x"}, disk.Linux)
	h.Plan = &Plan{Format: PlanFormat, Version: PlanVersion, Seed: 1}
	for _, v := range []int{0, 1, 2} {
		h.Version = v
		if _, ok := topKeys(h.Marshal(body))["version"]; ok {
			t.Errorf("Version %d: Marshal wrote a version key", v)
		}
	}
	// At version 1 the bytes are the writer's before the version key: the
	// header with its body sha256, as JSON, after the prefix.
	h.Version = 0
	old := h
	sum := sha256.Sum256(body)
	old.TraceSHA256 = hex.EncodeToString(sum[:])
	j, _ := json.Marshal(old)
	if want := append(append([]byte(headerPrefix), j...), append([]byte("\n"), body...)...); !bytes.Equal(h.Marshal(body), want) {
		t.Errorf("Marshal = %q, want %q", h.Marshal(body), want)
	}
	rows := append([]headerKey(nil), headerKeys...)
	for i := range rows {
		if rows[i].key == "disk" {
			rows[i].since = 2
		}
	}
	file := h.marshal(body, rows)
	if string(topKeys(file)["version"]) != "2" {
		t.Fatalf("a since-2 hard key in use: %s", file)
	}
	if _, _, err := ParseTraceFile(file); err == nil || !strings.Contains(err.Error(), "header version 2") {
		t.Errorf("ParseTraceFile of a version 2 file: %v", err)
	}
	h.Disk = ""
	if _, ok := topKeys(h.marshal(body, rows))["version"]; ok {
		t.Error("the since-2 key empty: Marshal wrote a version key")
	}
	if !bytes.Equal(h.marshal(body, headerKeys), h.Marshal(body)) {
		t.Error("marshal with headerKeys differs from Marshal")
	}
}

// headerVersion is the highest since among the hard keys present, 1 when
// none is higher; a soft key never raises it.
func TestHeaderVersionFunc(t *testing.T) {
	rows := []headerKey{{"a", true, 1}, {"new", true, 2}, {"newer", true, 3}, {"soft", false, 4}}
	for _, tc := range []struct {
		present []string
		want    int
	}{
		{nil, 1},
		{[]string{"a"}, 1},
		{[]string{"a", "new"}, 2},
		{[]string{"new"}, 2},
		{[]string{"a", "newer", "new"}, 3},
		{[]string{"a", "soft"}, 1},
		{[]string{"new", "soft"}, 2},
		{[]string{"unknown"}, 1},
	} {
		m := map[string]json.RawMessage{}
		for _, k := range tc.present {
			m[k] = json.RawMessage(`1`)
		}
		if got := headerVersion(rows, m); got != tc.want {
			t.Errorf("present %v: %d, want %d", tc.present, got, tc.want)
		}
	}
}

// headerKeys has exactly one row per JSON key of Header, in field order,
// each from a version this release reads (A3).
func TestHeaderKeysTable(t *testing.T) {
	var want []string
	ty := reflect.TypeOf(Header{})
	for i := 0; i < ty.NumField(); i++ {
		name, _, _ := strings.Cut(ty.Field(i).Tag.Get("json"), ",")
		want = append(want, name)
	}
	var got []string
	for _, r := range headerKeys {
		got = append(got, r.key)
		if r.since < 1 || r.since > HeaderVersion {
			t.Errorf("row %q: since %d, want 1..%d", r.key, r.since, HeaderVersion)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("headerKeys keys %v, want Header's JSON keys %v", got, want)
	}
}
