package viewer

import (
	"reflect"
	"sort"
	"testing"
)

// TestReportFreeTextIsACopy: ReportFreeText names the four free-text paths
// and hands out a fresh map each call, so a caller that edits its copy (a
// test dropping a path, say) cannot widen or narrow the exemption DecodeReport
// applies to every later document.
func TestReportFreeTextIsACopy(t *testing.T) {
	want := []string{"analysis", "output.head", "output.tail", "reason"}
	m := ReportFreeText()
	var got []string
	for k := range m {
		got = append(got, k)
	}
	sort.Strings(got)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ReportFreeText paths = %v, want %v", got, want)
	}
	m["header.args"] = true
	delete(m, "reason")
	m2 := ReportFreeText()
	if len(m2) != 4 || !m2["reason"] || m2["header.args"] {
		t.Errorf("an edit of one copy reached the next: %v", m2)
	}
}
