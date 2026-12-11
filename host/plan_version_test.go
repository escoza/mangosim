package host

import (
	"fmt"
	"testing"
)

// TestParsePlanVersionRows pins ParsePlan's answer for every form the version
// key takes: absent, 0, null, negative, one, maxPlanVersion and one above it,
// and a newer or null version with no format key. A version this host does not
// read is refused by the whole error string, so a changed message fails here.
// JSON null decoded into an int leaves it 0, so null is refused exactly as
// absent and 0 are.
func TestParsePlanVersionRows(t *testing.T) {
	const body = `"seed":1,"faults":[]`
	rangeErr := func(v int) string {
		return fmt.Sprintf("fault plan: version %d, this host reads versions 1 to %d", v, maxPlanVersion)
	}
	formatErr := fmt.Sprintf("fault plan: format %q, want %q", "", PlanFormat)
	for _, tc := range []struct {
		name        string
		in          string
		wantErr     string // "" accepted, else the whole error string
		wantVersion int
	}{
		{
			name:    "absent",
			in:      fmt.Sprintf(`{"format":%q,%s}`, PlanFormat, body),
			wantErr: rangeErr(0),
		},
		{
			name:    "zero",
			in:      fmt.Sprintf(`{"format":%q,"version":0,%s}`, PlanFormat, body),
			wantErr: rangeErr(0),
		},
		{
			name:    "null",
			in:      fmt.Sprintf(`{"format":%q,"version":null,%s}`, PlanFormat, body),
			wantErr: rangeErr(0),
		},
		{
			name:    "minus one",
			in:      fmt.Sprintf(`{"format":%q,"version":-1,%s}`, PlanFormat, body),
			wantErr: rangeErr(-1),
		},
		{
			name:        "one",
			in:          fmt.Sprintf(`{"format":%q,"version":1,%s}`, PlanFormat, body),
			wantVersion: 1,
		},
		{
			name:        "max",
			in:          fmt.Sprintf(`{"format":%q,"version":%d,%s}`, PlanFormat, maxPlanVersion, body),
			wantVersion: maxPlanVersion,
		},
		{
			name:    "newer",
			in:      fmt.Sprintf(`{"format":%q,"version":%d,%s}`, PlanFormat, maxPlanVersion+1, body),
			wantErr: fmt.Sprintf("fault plan: written by a newer mangosim (plan version %d, this one reads up to %d); run it with the release that wrote it", maxPlanVersion+1, maxPlanVersion),
		},
		{
			name:    "newer, no format",
			in:      fmt.Sprintf(`{"version":%d,%s}`, maxPlanVersion+1, body),
			wantErr: formatErr,
		},
		{
			name:    "null, no format",
			in:      fmt.Sprintf(`{"version":null,%s}`, body),
			wantErr: formatErr,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _, err := ParsePlan([]byte(tc.in))
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("ParsePlan(%s) = %+v, nil; want error %q", tc.in, p, tc.wantErr)
				}
				if got := err.Error(); got != tc.wantErr {
					t.Fatalf("ParsePlan(%s) error = %q, want %q", tc.in, got, tc.wantErr)
				}
				if p != nil {
					t.Fatalf("ParsePlan(%s) returned plan %+v with an error", tc.in, p)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParsePlan(%s) error = %v, want accepted", tc.in, err)
			}
			if p == nil || p.Version != tc.wantVersion {
				t.Fatalf("ParsePlan(%s) = %+v, want version %d", tc.in, p, tc.wantVersion)
			}
		})
	}
}
