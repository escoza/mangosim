package host

import (
	"bytes"
	"testing"
)

// TestWatchGrowFits: the guests the host runs fit the rewrite, and a module
// that does not (a declared maximum, an imported global, no or two
// runtime.growMemory bodies, not wasm)
// is returned unchanged, so it runs as before.
func TestWatchGrowFits(t *testing.T) {
	w := memhogWasm(t)
	out, err := watchGrowErr(w)
	if err != nil {
		t.Fatalf("memhog does not fit: %v", err)
	}
	if _, err := rewriteGoWasm(out, 1); err != nil {
		t.Fatalf("the watched module does not rewrite: %v", err)
	}
	if n := bytes.Count(w, goGrowBody); n != 1 {
		t.Fatalf("goGrowBody found %d times in memhog", n)
	}
	if bytes.Contains(out, goGrowBody) {
		t.Fatal("the watched module still holds the unwatched body")
	}
	if !bytes.Contains(out, []byte(growRefusedExport)) {
		t.Fatal("the watched module does not export the global")
	}
	for name, m := range map[string][]byte{
		"declared max":    withSection(t, w, 5, func(pl []byte) []byte { return append(append([]byte{1, 1}, pl[2:]...), 0x80, 0x80, 0x04) }), // max 65536
		"imported global": withSection(t, w, 2, func(pl []byte) []byte { return withOneMore(t, pl, []byte{1, 'm', 1, 'g', 3, 0x7f, 0}) }),
		// a second function (type 0) whose body is goGrowBody, so the
		// function and code section counts still agree
		"two bodies": withSection(t, withSection(t, w, 3, func(pl []byte) []byte { return withOneMore(t, pl, []byte{0}) }), 10, func(pl []byte) []byte {
			return withOneMore(t, pl, append(appendULEB(nil, uint64(len(goGrowBody))), goGrowBody...))
		}),
		"no body":  bytes.Replace(w, goGrowBody, append(append([]byte(nil), goGrowBody[:14]...), append([]byte{0x01, 0x01}, goGrowBody[16:]...)...), 1),
		"not wasm": w[1:],
	} {
		if got, added := watchGrow(m); !bytes.Equal(got, m) || added != 0 {
			t.Errorf("%s: watchGrow changed a module that does not fit", name)
		}
	}
}

// withSection is w with section id's payload replaced by edit(payload), the
// section size changed to match.
func withSection(t *testing.T, w []byte, id byte, edit func([]byte) []byte) []byte {
	t.Helper()
	for p := 8; p < len(w); {
		q := p + 1
		n, err := readULEB(w, &q)
		if err != nil {
			t.Fatal(err)
		}
		if w[p] == id {
			pl := edit(append([]byte(nil), w[q:q+int(n)]...))
			out := appendULEB(append(append([]byte(nil), w[:p]...), id), uint64(len(pl)))
			return append(append(out, pl...), w[q+int(n):]...)
		}
		p = q + int(n)
	}
	t.Fatalf("no section %d", id)
	return nil
}

// withOneMore is a vector payload pl (a LEB count, then the entries) with
// entry appended and the count raised by one.
func withOneMore(t *testing.T, pl, entry []byte) []byte {
	t.Helper()
	q := 0
	n, err := readULEB(pl, &q)
	if err != nil {
		t.Fatal(err)
	}
	return append(append(appendULEB(nil, n+1), pl[q:]...), entry...)
}
