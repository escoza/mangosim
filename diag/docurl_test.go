package diag

import "testing"

// TestDocLinkIsURL: every doc link the report prints is a full URL into the
// public repository, never a path that exists only inside a checkout (a user
// module that depends on mangosim has no docs/ directory). The literals are
// pinned, so a link that falls back to the repository path, loses its scheme
// or host, or drops the "/" between the base and the file fails here, not
// only where an output is compared with a link built from the same constants.
func TestDocLinkIsURL(t *testing.T) {
	if DocsFile != "docs/troubleshooting.md" || DocsBase != "https://github.com/escoza/mangosim/blob/main/" || DocsURL != DocsBase+DocsFile {
		t.Fatalf("DocsFile %q, DocsBase %q, DocsURL %q: want the page's repository path, the repository URL with its trailing slash, and their sum", DocsFile, DocsBase, DocsURL)
	}
	const page = "https://github.com/escoza/mangosim/blob/main/docs/troubleshooting.md"
	for _, r := range classes {
		if got, want := Doc(r.class), page+"#"+r.anchor; got != want {
			t.Errorf("Doc(%s) = %q, want %q", r.class, got, want)
		}
	}
	// A class without a row reads as other, link included.
	if got, want := Doc("no-such-class"), page+"#other"; got != want {
		t.Errorf("Doc of a class without a row = %q, want %q", got, want)
	}
}
