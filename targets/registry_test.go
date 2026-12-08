package targets

import (
	"flag"
	"fmt"
	"slices"
	"strings"
	"testing"

	"go.escoza.com/mangosim/artifactreg"
	"go.escoza.com/mangosim/knownbug"
	"go.escoza.com/mangosim/shard"
	"go.escoza.com/mangosim/sim"
)

// reg is a registry as problems judges it: the real tables, or the fakes
// TestRegistryProblems builds.
type reg struct {
	// all is the entries (All); an entry's Family names the entry it runs under.
	all []sim.Target
	// pkgs is the targets/<name>/ directories holding a target.go, sorted.
	pkgs []string
	// rows is knownbug.Targets.
	rows []knownbug.TargetInfo
	// arts is artifactreg.Targets.
	arts []artifactreg.TargetInfo
	// hash says whether scripts/targethash/<name>.txt exists and is not empty.
	hash func(name string) bool
	// judgeFile says whether a knownbug judge file exists (relative to mangosim/).
	judgeFile func(path string) bool
}

// problems lists what is wrong with the registry, sorted: a half-filled
// entry, a missing step 0 hash file, an entry that is neither a
// targets/<name>/target.go package nor a family of a registered target, a
// package missing from the table, a knownbug row that is missing, or names
// another judge than the entry's own target.go (a family's: its runner's), a
// judge file that does not exist, an artifactreg row whose Dir
// is not targets/<name> (a family's: adapters/<name>), and names that are
// unsorted or repeat.
func (g reg) problems() []string {
	var out, own []string
	entryOf := func(name string) *sim.Target {
		for i := range g.all {
			if g.all[i].Name == name {
				return &g.all[i]
			}
		}
		return nil
	}
	row := func(name string) string {
		for _, k := range g.rows {
			if k.Name == name {
				return k.Judge
			}
		}
		return ""
	}
	for _, tg := range g.all {
		n, family := tg.Name, tg.Family != ""
		if n == "" || tg.Summary == "" || tg.Guest == "" || tg.WASM == "" || tg.Flags == nil || tg.Seed == nil {
			out = append(out, fmt.Sprintf("All entry %+v: Name, Summary, Guest, WASM, Flags and Seed must all be set", tg))
		}
		if !g.hash(n) {
			out = append(out, fmt.Sprintf("target %q: no step 0 hash file scripts/targethash/%s.txt", n, n))
		}
		switch {
		case slices.Contains(g.pkgs, n):
			own = append(own, n)
		case family:
			// a kit guest a runner registers under its own name
		default:
			out = append(out, fmt.Sprintf("registry entry %q is neither a targets/<name>/target.go package nor a raft family", n))
		}
		if family && entryOf(tg.Family) == nil {
			out = append(out, fmt.Sprintf("registry entry %q is a family of %q, which the registry does not hold", n, tg.Family))
		}
		judge, want := row(n), "targets/"+n+"/target.go"
		if family {
			want = "targets/" + tg.Family + "/target.go"
		}
		if judge == "" {
			out = append(out, fmt.Sprintf("target %q has no knownbug.Targets row (want judge %s)", n, want))
		}
		if judge != "" && judge != want {
			out = append(out, fmt.Sprintf("target %q: knownbug judge %q, want %q", n, judge, want))
		}
		if judge != "" && !g.judgeFile(judge) {
			out = append(out, fmt.Sprintf("target %q: knownbug judge file %s does not exist", n, judge))
		}
		for _, a := range g.arts {
			if a.Name != n {
				continue
			}
			dir := "targets/" + n
			if family {
				dir = "adapters/" + n
			}
			if a.Dir != dir {
				out = append(out, fmt.Sprintf("target %q: artifactreg Dir %q, want %s", n, a.Dir, dir))
			}
		}
	}
	slices.Sort(own)
	if !slices.Equal(own, g.pkgs) {
		out = append(out, fmt.Sprintf("registry entries with a package %v, want one per target.go directory %v", own, g.pkgs))
	}
	names := make([]string, len(g.all))
	for i, t := range g.all {
		names[i] = t.Name
	}
	if !slices.IsSorted(names) {
		out = append(out, fmt.Sprintf("Names() %v is not sorted", names))
	}
	if len(slices.Compact(slices.Clone(names))) != len(names) {
		out = append(out, fmt.Sprintf("Names() %v holds duplicates", names))
	}
	slices.Sort(out)
	return out
}

// problemRow is one wrong registry: its name, the problem it must raise and
// the edit that makes it wrong.
type problemRow struct {
	// name and want are the case's name and the problem it must raise.
	name, want string
	// edit makes the clean registry wrong.
	edit func(*reg)
}

// TestRegistryProblems judges faked registries, so every failure path of
// problems has an input: a clean one (a package target that is also the
// family runner, and two families of it, each with a knownbug row naming the
// runner's judge) raises nothing, and each edit below raises the problem it
// names, an entry that is first, last and in the middle of the table alike.
func TestRegistryProblems(t *testing.T) {
	entry := func(name, family string) sim.Target {
		flags := func(*flag.FlagSet) (*sim.RaftOptions, func() error) { return nil, nil }
		seed := func(sim.SeedSpec) shard.Target { return nil }
		return sim.Target{Name: name, Summary: "s", Guest: "./g", WASM: name + ".wasm", Flags: flags, Seed: seed, Family: family}
	}
	good := reg{}
	good.all = []sim.Target{entry("f", "p"), entry("h", "p"), entry("p", "")}
	good.pkgs = []string{"p"}
	krow := func(name string) knownbug.TargetInfo {
		return knownbug.TargetInfo{Name: name, Doc: "d", Judge: "targets/p/target.go"}
	}
	good.rows = []knownbug.TargetInfo{krow("f"), krow("h"), krow("p")}
	good.arts = []artifactreg.TargetInfo{{Name: "f", Dir: "adapters/f", Doc: "d"}, {Name: "h", Dir: "adapters/h", Doc: "d"}, {Name: "p", Dir: "targets/p", Doc: "d"}}
	good.hash = func(string) bool { return true }
	good.judgeFile = func(string) bool { return true }
	if got := good.problems(); len(got) != 0 {
		t.Fatalf("a clean registry raises problems:\n%s", strings.Join(got, "\n"))
	}
	otherArt := func(name, dir string) func(*reg) {
		return func(g *reg) {
			g.arts = slices.Clone(g.arts)
			for i, a := range g.arts {
				if a.Name == name {
					g.arts[i].Dir = dir
				}
			}
		}
	}
	// withoutRow drops name's knownbug row.
	withoutRow := func(name string) func(*reg) {
		return func(g *reg) {
			g.rows = slices.DeleteFunc(slices.Clone(g.rows), func(k knownbug.TargetInfo) bool {
				return k.Name == name
			})
		}
	}
	noRow := func(name string) string {
		return fmt.Sprintf("target %q has no knownbug.Targets row (want judge targets/p/target.go)", name)
	}
	// withJudge gives name's row another judge, in place.
	withJudge := func(name, judge string) func(*reg) {
		return func(g *reg) {
			g.rows = slices.Clone(g.rows)
			for i, k := range g.rows {
				if k.Name == name {
					g.rows[i].Judge = judge
				}
			}
		}
	}
	row := func(name, want string, edit func(*reg)) problemRow { return problemRow{name, want, edit} }
	for _, c := range []problemRow{
		row("a family without a row (the first entry)", noRow("f"), withoutRow("f")),
		row("a family without a row (the middle entry)", noRow("h"), withoutRow("h")),
		row("a package target without a row (the last entry)", noRow("p"), withoutRow("p")),
		row("no rows at all: every entry is named, first, middle and last", noRow("f")+"\n"+noRow("h")+"\n"+noRow("p"), func(g *reg) { g.rows = nil }),
		row("a family whose row names another judge", `target "h": knownbug judge "adapters/h/check", want "targets/p/target.go"`, withJudge("h", "adapters/h/check")),
		row("a family's row names the family's own package (not its runner's)", `target "f": knownbug judge "targets/f/target.go", want "targets/p/target.go"`, withJudge("f", "targets/f/target.go")),
		row("an entry whose family names no registered target", `registry entry "y" is a family of "nosuch", which the registry does not hold`, func(g *reg) {
			g.all = append(slices.Clone(g.all), entry("y", "nosuch"))
		}),
		row("an entry that is neither a package nor a family (the last one)", `registry entry "z" is neither`, func(g *reg) { g.all = append(slices.Clone(g.all), entry("z", "")) }),
		row("an entry that is neither a package nor a family (the middle one)", `registry entry "g" is neither`, func(g *reg) {
			g.all = append(append(slices.Clone(g.all[:1]), entry("g", "")), g.all[1:]...)
		}),
		row("an entry that is neither a package nor a family (the first one)", `registry entry "a" is neither`, func(g *reg) { g.all = append([]sim.Target{entry("a", "")}, g.all...) }),
		row("a package with no entry", `registry entries with a package [p], want one per target.go directory [p q]`, func(g *reg) { g.pkgs = []string{"p", "q"} }),
		row("a half-filled entry (the middle one)", `All entry {Name:h Summary: Guest:./g`, func(g *reg) {
			g.all = slices.Clone(g.all)
			g.all[1].Summary = ""
		}),
		row("no hash file (the first entry)", `target "f": no step 0 hash file scripts/targethash/f.txt`, func(g *reg) { g.hash = func(n string) bool { return n != "f" } }),
		row("no hash file (the last entry)", `target "p": no step 0 hash file scripts/targethash/p.txt`, func(g *reg) { g.hash = func(n string) bool { return n != "p" } }),
		row("the artifactreg Dir of a package target (the last row walked)", `target "p": artifactreg Dir "adapters/p", want targets/p`, otherArt("p", "adapters/p")),
		row("the artifactreg Dir of a family", `target "h": artifactreg Dir "targets/h", want adapters/h`, otherArt("h", "targets/h")),
		row("a judge file that does not exist", `target "p": knownbug judge file targets/p/target.go does not exist`, func(g *reg) {
			g.judgeFile = func(string) bool { return false }
		}),
		row("unsorted names", `Names() [p f h] is not sorted`, func(g *reg) { g.all = []sim.Target{entry("p", ""), entry("f", "p"), entry("h", "p")} }),
		row("a repeated name", `Names() [f f h p] holds duplicates`, func(g *reg) { g.all = []sim.Target{entry("f", "p"), entry("f", "p"), entry("h", "p"), entry("p", "")} }),
	} {
		g := good
		c.edit(&g)
		got := strings.Join(g.problems(), "\n")
		if !strings.Contains(got, c.want) {
			t.Errorf("%s: problems lack %q; got:\n%s", c.name, c.want, got)
		}
	}
}
