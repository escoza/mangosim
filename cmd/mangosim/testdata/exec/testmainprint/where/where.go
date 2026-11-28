package where

// TestInl is inlined at its one call (TestB), so the linker keeps no
// function TestInl: its name is in the Go function name table only as an
// inlined callee.
func TestInl(s string) string { return s + "!" }
