package host

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// The swarm draw is integer-only, so seed -> configuration is identical on
// every GOOS/GOARCH by construction. These tests pin it: a golden file for
// ten seeds (readable), and a hash over 20000 seeds. Run on another
// architecture (TestSwarmDrawCrossArch, or GOARCH=386 go test), they prove
// the claim rather than assume it.

func swarmGoldenLine(modes string, seed uint64) string {
	sp := DefaultSwarmSpace()
	switch modes {
	case "all":
		// The modes that predate "sched": their lines (and the corpus hash
		// over them) must not move when a mode is added.
		sp.Modes = []string{SwarmModeFsyncErr, SwarmModeTornProfile, SwarmModePersistent}
	case "sched":
		sp.Modes = []string{SwarmModeSched}
	}
	j, err := json.Marshal(SwarmDraw(seed, sp))
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("%s\t%d\t%s", modes, seed, j)
}

// testdata/swarm-draw.golden holds SwarmDraw for seeds 1-10, without modes
// ("none"), with the three modes that predate sched ("all") and with the
// sched mode alone ("sched"). Adding sched left the "none" and "all" lines
// and the corpus hash as they were. It changes only when the space or the
// draw order changes on purpose: that changes what every swarm seed means.
func TestSwarmDrawGolden(t *testing.T) {
	b, err := os.ReadFile("testdata/swarm-draw.golden")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 30 {
		t.Fatalf("golden has %d lines, want 30", len(lines))
	}
	for _, l := range lines {
		f := strings.SplitN(l, "\t", 3)
		seed, err := strconv.ParseUint(f[1], 10, 64)
		if err != nil || len(f) != 3 {
			t.Fatalf("bad golden line %q", l)
		}
		if got := swarmGoldenLine(f[0], seed); got != l {
			t.Errorf("seed %d (%s modes): draw changed\n got %s\nwant %s", seed, f[0], got, l)
		}
	}
}

// swarmCorpusSHA256 is sha256 over the golden lines of seeds 1..n for both
// mode sets.
func swarmCorpusSHA256(n uint64) string {
	h := sha256.New()
	for _, modes := range []string{"none", "all"} {
		for seed := uint64(1); seed <= n; seed++ {
			fmt.Fprintln(h, swarmGoldenLine(modes, seed))
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// The hash moved when btrfs became an alias of linux: the draws are the
// same, only the label of the former btrfs slice now reads linux.
const swarmCorpusHash = "04158d66706cedaaa57f16e71ede91156475825db8cb61c4511cfb5dc07e970f"

func TestSwarmDrawCorpusHash(t *testing.T) {
	if got := swarmCorpusSHA256(20000); got != swarmCorpusHash {
		t.Fatalf("sha256 of the draws of seeds 1-20000 (none, all modes) = %s, want %s", got, swarmCorpusHash)
	}
}

// swarmMantissa is round(100*10^(j/100)): the table stands in for math.Pow,
// which the draw must not call.
func TestSwarmMantissaTable(t *testing.T) {
	for j, m := range swarmMantissa {
		if want := 100 * math.Pow(10, float64(j)/100); math.Abs(float64(m)-want) > 0.5+1e-9 {
			t.Errorf("swarmMantissa[%d] = %d, want round(%v)", j, m, want)
		}
		if j > 0 && m <= swarmMantissa[j-1] {
			t.Errorf("swarmMantissa not increasing at %d", j)
		}
	}
	// Every grid step is a short decimal: its 3-digit text parses back to itself.
	for _, minExp := range []int{-4, -3} {
		for i := 0; i < 200; i++ {
			v := swarmRate(minExp, i)
			s := strconv.FormatFloat(v, 'g', 3, 64)
			if back, _ := strconv.ParseFloat(s, 64); back != v {
				t.Fatalf("step %d minExp %d: %v is not the 3-digit decimal %s", i, minExp, v, s)
			}
		}
	}
	if swarmRate(-4, 0) != 1e-4 || swarmRate(-4, 100) != 1e-3 || swarmRate(-4, 199) != 9.77e-3 {
		t.Fatalf("grid ends: %v %v %v", swarmRate(-4, 0), swarmRate(-4, 100), swarmRate(-4, 199))
	}
}

// The draw must stay integer-only. Not a proof (the golden and the corpus
// hash across architectures are), but it catches the obvious regression.
func TestSwarmDrawNoFloatMath(t *testing.T) {
	b, err := os.ReadFile("swarm.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(b), "\n") {
		code := strings.TrimSpace(line)
		if i := strings.Index(code, "//"); i >= 0 {
			code = code[:i]
		}
		for _, bad := range []string{"math.", "Float64()", "Float32()", "NormFloat", "ExpFloat", "float32(", "float64("} {
			if strings.Contains(code, bad) {
				t.Errorf("swarm.go uses %q: %s", bad, strings.TrimSpace(line))
			}
		}
	}
}

// MANGOSIM_XARCH=386,arm64 (comma-separated GOARCHes) runs the golden and the
// corpus hash on each architecture and requires them to pass: the same
// seeds give the same configurations on every architecture. A foreign
// architecture needs MANGOSIM_XARCH_EXEC (for example qemu-aarch64) unless the
// kernel runs it (386 does on amd64 Linux). Skipped by default: it builds the
// package once per architecture.
func TestSwarmDrawCrossArch(t *testing.T) {
	archs := os.Getenv("MANGOSIM_XARCH")
	if archs == "" {
		t.Skip("set MANGOSIM_XARCH=386,arm64 to run the draw on other architectures")
	}
	for _, arch := range strings.Split(archs, ",") {
		t.Run(arch, func(t *testing.T) {
			args := []string{"test", "-count=1", "-run", "TestSwarmDrawGolden|TestSwarmDrawCorpusHash|TestSwarmMantissaTable", "-v"}
			if x := os.Getenv("MANGOSIM_XARCH_EXEC"); x != "" && arch != "386" {
				args = append(args, "-exec", x)
			}
			cmd := exec.Command("go", append(args, ".")...)
			cmd.Env = append(os.Environ(), "GOARCH="+arch, "CGO_ENABLED=0")
			var out bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &out
			if err := cmd.Run(); err != nil {
				t.Fatalf("GOARCH=%s: %v\n%s", arch, err, out.String())
			}
			for _, name := range []string{"TestSwarmDrawGolden", "TestSwarmDrawCorpusHash"} {
				if !strings.Contains(out.String(), "--- PASS: "+name) {
					t.Fatalf("GOARCH=%s: %s did not run and pass\n%s", arch, name, out.String())
				}
			}
		})
	}
}
