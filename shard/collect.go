package shard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
)

// Range is an inclusive seed range.
type Range struct {
	A uint64 // first seed, inclusive
	B uint64 // last seed, inclusive
}

func canon(raw json.RawMessage) string {
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		return string(raw)
	}
	return b.String()
}

// Collect is CollectWithForks without the fork count: forks are skipped.
func Collect(ctx context.Context, bes []Backend, want *Range) ([]Record, error) {
	recs, _, err := CollectWithForks(ctx, bes, want)
	return recs, err
}

// CollectWithForks gathers the completed shards under the backends and returns
// their records sorted by seed, or an error listing every problem. Records of
// forks (Record.Fork, from mangosim replay -branch) are not seeds: they are left
// out of the checks and the result, and counted in forks. It accepts a
// result set only if it is complete and consistent:
//   - every shard directory has both shard.json and summary.jsonl;
//   - each summary covers exactly its declared range, with no errored seed and
//     no empty trace hash, and its records match the shard's identity;
//   - all shards share one target, image digest, guest sha and options;
//   - the ranges tile one interval with no gap and no overlap, and that
//     interval equals want when want is non-nil.
func CollectWithForks(ctx context.Context, bes []Backend, want *Range) (seeds []Record, forks int, err error) {
	type dirInfo struct {
		be      Backend // backend the shard directory was listed from
		dir     string  // shard directory key prefix (<target>/<image>/<shard-id>)
		hasMeta bool    // true once shard.json is seen in dir
		hasS    bool    // true once summary.jsonl is seen in dir
	}
	dirs := map[string]*dirInfo{}
	for i, be := range bes {
		keys, err := be.List(ctx, "")
		if err != nil {
			return nil, 0, err
		}
		for _, k := range keys {
			base := path.Base(k)
			if base != "shard.json" && base != "summary.jsonl" {
				continue
			}
			id := fmt.Sprintf("%d:%s", i, path.Dir(k))
			d := dirs[id]
			if d == nil {
				d = &dirInfo{be: be, dir: path.Dir(k)}
				dirs[id] = d
			}
			if base == "shard.json" {
				d.hasMeta = true
			} else {
				d.hasS = true
			}
		}
	}
	var errs []string
	bad := func(f string, a ...any) { errs = append(errs, fmt.Sprintf(f, a...)) }
	type shardData struct {
		meta Meta     // parsed shard.json
		recs []Record // parsed summary.jsonl records, by seed
		dir  string   // shard directory the data came from
	}
	var shards []shardData
	ids := make([]string, 0, len(dirs))
	for id := range dirs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		d := dirs[id]
		switch {
		case !d.hasMeta:
			bad("%s: incomplete shard: summary.jsonl without shard.json", d.dir)
			continue
		case !d.hasS:
			bad("%s: shard.json without summary.jsonl", d.dir)
			continue
		}
		mb, err := d.be.Get(ctx, d.dir+"/shard.json")
		var m Meta
		if err == nil {
			err = json.Unmarshal(mb, &m)
		}
		if err != nil {
			bad("%s: shard.json: %v", d.dir, err)
			continue
		}
		sb, err := d.be.Get(ctx, d.dir+"/summary.jsonl")
		var recs []Record
		if err == nil {
			recs, err = ReadSummary(sb)
			var nf int
			recs, nf = SeedRecords(recs)
			forks += nf
		}
		if err != nil {
			bad("%s: summary.jsonl: %v", d.dir, err)
			continue
		}
		if m.To < m.From || uint64(len(recs)) != m.To-m.From+1 || m.Runs != len(recs) {
			bad("%s: declares seeds %d:%d (runs=%d) but summary has %d records", d.dir, m.From, m.To, m.Runs, len(recs))
			continue
		}
		ok := true
		for i, r := range recs {
			switch {
			case r.Seed != m.From+uint64(i):
				bad("%s: record %d has seed %d, want %d (gap, duplicate or disorder)", d.dir, i, r.Seed, m.From+uint64(i))
				ok = false
			case r.Error != "":
				bad("%s: seed %d errored: %s", d.dir, r.Seed, r.Error)
				ok = false
			case r.TraceSHA256 == "":
				bad("%s: seed %d has an empty trace hash", d.dir, r.Seed)
				ok = false
			case r.Image != m.Image || r.GuestSHA256 != m.GuestSHA256 || canon(r.Options) != canon(m.Options) || r.Target != m.Target:
				bad("%s: seed %d record disagrees with its shard.json (image, guest sha, options or target)", d.dir, r.Seed)
				ok = false
			}
			if !ok {
				break
			}
		}
		if ok {
			shards = append(shards, shardData{m, recs, d.dir})
		}
	}
	if len(dirs) == 0 {
		bad("no shards found")
	}
	if len(shards) > 0 {
		f := shards[0]
		for _, s := range shards[1:] {
			if s.meta.Target != f.meta.Target {
				bad("mixed targets: %s has %q, %s has %q", f.dir, f.meta.Target, s.dir, s.meta.Target)
			}
			if s.meta.Image != f.meta.Image {
				bad("mixed image digests: %s has %s, %s has %s", f.dir, f.meta.Image, s.dir, s.meta.Image)
			}
			if s.meta.GuestSHA256 != f.meta.GuestSHA256 {
				bad("mixed guest shas: %s has %s, %s has %s", f.dir, f.meta.GuestSHA256, s.dir, s.meta.GuestSHA256)
			}
			if canon(s.meta.Options) != canon(f.meta.Options) {
				bad("mixed options: %s has %s, %s has %s", f.dir, canon(f.meta.Options), s.dir, canon(s.meta.Options))
			}
		}
		sort.Slice(shards, func(i, j int) bool { return shards[i].meta.From < shards[j].meta.From })
		for i := 1; i < len(shards); i++ {
			p, c := shards[i-1].meta, shards[i].meta
			switch {
			case c.From <= p.To:
				bad("duplicate seeds: %s (%d:%d) overlaps %s (%d:%d)", shards[i-1].dir, p.From, p.To, shards[i].dir, c.From, c.To)
			case c.From > p.To+1:
				bad("missing seeds %d:%d between %s and %s", p.To+1, c.From-1, shards[i-1].dir, shards[i].dir)
			}
		}
		if want != nil {
			lo, hi := shards[0].meta.From, shards[len(shards)-1].meta.To
			if lo != want.A || hi != want.B {
				bad("seeds %d:%d are present, want %d:%d", lo, hi, want.A, want.B)
			}
		}
	}
	if len(errs) > 0 {
		return nil, forks, errors.New(strings.Join(errs, "\n"))
	}
	var all []Record
	for _, s := range shards {
		all = append(all, s.recs...)
	}
	return all, forks, nil
}
