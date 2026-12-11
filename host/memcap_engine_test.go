package host

import "testing"

// TestMemCapEngineLimit: the cap of a guest instance on the compiler engine
// stops one wasm page under wazero's 65536, where wazevo reads a memory's
// length as 32 bits (an empty 4 GiB), and the grow that would reach the
// limit is refused and recorded like any other, without moving the peak.
// The interpreter, which reads the length in 64 bits, keeps the whole
// limit, and Config.MemPages below the limit is the cap on either engine.
// The grow to the limit through a real guest is cmd/mangosim's
// TestExecGrowToLimitIsMemoryCap.
//
// The compiler rows' want is the literal 65535, not engineMaxPages: a want
// read from the constant under test cannot see that constant move by one
// (review 4701, mutant maxPages-2), and the guest's own verdict at the cap
// is the same either way. The grow to exactly 65535 pages is accepted and
// one page more is refused, so the boundary is pinned on both sides. The
// accepted grow is a 4 GiB slice of address space, mostly untouched: the
// compiler engine's cap is the thing under test.
func TestMemCapEngineLimit(t *testing.T) {
	for _, c := range []struct {
		name  string
		set   func(Config) Config
		pages uint64
	}{
		{"default, compiler engine", func(c Config) Config { return c }, 65535},
		{"default, interpreter", func(c Config) Config { c.Interpreter = true; return c }, maxPages},
		{"MemPages 100, compiler engine", func(c Config) Config { c.MemPages = 100; return c }, 100},
		{"MemPages 100, interpreter", func(c Config) Config { c.MemPages = 100; c.Interpreter = true; return c }, 100},
		{"MemPages 65536, compiler engine", func(c Config) Config { c.MemPages = 65536; return c }, 65535},
		{"MemPages 65536, interpreter", func(c Config) Config { c.MemPages = 65536; c.Interpreter = true; return c }, maxPages},
	} {
		cfg := memCapBytes(c.set(Config{}))
		if cfg>>16 != c.pages || cfg&0xffff != 0 {
			t.Errorf("%s: cap %d bytes, want %d pages", c.name, cfg, c.pages)
		}
	}
	n := &node{}
	a := &capAlloc{n: n, cap: memCapBytes(Config{})}
	m := a.Allocate(1<<16, 0)
	if b := m.Reallocate(65535 << 16); b == nil || n.memCapHit || n.memPeak != 65535<<16 {
		t.Errorf("a grow to exactly 65535 pages: buffer nil %v, hit %v, peak %d pages; want accepted, no hit, peak 65535", b == nil, n.memCapHit, n.memPeak>>16)
	}
	if b := m.Reallocate(65536 << 16); b != nil || !n.memCapHit || n.memPeak != 65535<<16 {
		t.Errorf("a grow to 65536 pages: buffer nil %v, hit %v, peak %d pages; want refused (nil), recorded, peak still 65535", b == nil, n.memCapHit, n.memPeak>>16)
	}
}
