package codecheck

// License files: LICENSE and NOTICE at the root of mangosim/ are what the
// public repository publishes, so both are pinned byte for byte. LICENSE is
// the Apache License 2.0 text (11358 bytes), pinned by its sha256; NOTICE is
// two lines, the product name and the copyright line, pinned as text.
// TestLicenseFiles reads the two files of the tree and fails on any
// difference, so an edit to either file fails go test; TestLicenseProblems
// holds one row per shape each file can take.

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// licenseFile and noticeFile are the two files, by name relative to mangosim/.
const (
	licenseFile = "LICENSE"
	noticeFile  = "NOTICE"
)

// licenseSHA256 is the sha256 of the Apache License 2.0 text.
const licenseSHA256 = "cfc7749b96f63bd31c3c42b5c471bf756814053e847c10f3eb003417bc523d30"

// noticeText is the whole of NOTICE: the product name, then the copyright line.
const noticeText = "mangosim\nCopyright 2026 Andrey Petrov\n"

// licenseFileBytes returns the bytes of name under root (mangosim/). A missing
// file, or a directory in its place, is an error: neither reads as empty bytes.
func licenseFileBytes(root, name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(root, name))
}

// licenseProblems returns one message per way the bytes of LICENSE and NOTICE
// differ from the published texts, each naming its file; an empty file is a
// difference like any other.
func licenseProblems(license, notice []byte) []string {
	var msgs []string
	if sum := fmt.Sprintf("%x", sha256.Sum256(license)); sum != licenseSHA256 {
		msgs = append(msgs, fmt.Sprintf("%s: sha256 %s, want %s", licenseFile, sum, licenseSHA256))
	}
	if string(notice) != noticeText {
		msgs = append(msgs, fmt.Sprintf("%s: %q, want %q", noticeFile, notice, noticeText))
	}
	return msgs
}

// TestLicenseFiles checks the two files of the tree: each is read from
// mangosim/ (a missing file, or a directory in its place, ends the test) and
// must give no problem.
func TestLicenseFiles(t *testing.T) {
	root := filepath.Join("..", "..")
	license, err := licenseFileBytes(root, licenseFile)
	if err != nil {
		t.Fatalf("read %s: %v", licenseFile, err)
	}
	notice, err := licenseFileBytes(root, noticeFile)
	if err != nil {
		t.Fatalf("read %s: %v", noticeFile, err)
	}
	for _, m := range licenseProblems(license, notice) {
		t.Error(m)
	}
}

// TestLicenseFileBytes checks the read fails closed: a file gives its bytes,
// and a missing file or a directory in a file's place is an error.
func TestLicenseFileBytes(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, licenseFile), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, noticeFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		file    string
		want    string // the bytes read; "" when wantErr is set
		wantErr bool
	}{
		{"file", licenseFile, "x", false},
		{"empty file", noticeFile, "", false},
		{"missing file", "missing", "", true},
		{"directory in its place", ".", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b, err := licenseFileBytes(dir, tt.file)
			if (err != nil) != tt.wantErr {
				t.Fatalf("read %s: error %v, wantErr %v", tt.file, err, tt.wantErr)
			}
			if !tt.wantErr && string(b) != tt.want {
				t.Errorf("read %s: %q, want %q", tt.file, b, tt.want)
			}
		})
	}
}

// TestLicenseProblems holds one row per shape each file can take: the exact
// bytes are clean, and every other shape names the file it came from and not
// the other one.
func TestLicenseProblems(t *testing.T) {
	apache, err := licenseFileBytes(filepath.Join("..", ".."), licenseFile)
	if err != nil {
		t.Fatalf("read %s: %v", licenseFile, err)
	}
	flip := func(i int) []byte { // apache with byte i changed
		b := append([]byte(nil), apache...)
		b[i] ^= 1
		return b
	}
	const line1, line2 = "mangosim\n", "Copyright 2026 Andrey Petrov\n"
	tests := []struct {
		name    string
		license []byte
		notice  string
		want    []string // the files a message must name, in order
	}{
		{"exact", apache, noticeText, nil},
		{"both files changed", flip(0), "", []string{licenseFile, noticeFile}},

		// LICENSE: any byte, or its length.
		{"first byte changed", flip(0), noticeText, []string{licenseFile}},
		{"middle byte changed", flip(len(apache) / 2), noticeText, []string{licenseFile}},
		{"last byte changed", flip(len(apache) - 1), noticeText, []string{licenseFile}},
		{"one byte more", append(append([]byte(nil), apache...), '\n'), noticeText, []string{licenseFile}},
		{"one byte less", apache[:len(apache)-1], noticeText, []string{licenseFile}},
		{"empty LICENSE", nil, noticeText, []string{licenseFile}},

		// NOTICE: each line, and the line breaks.
		{"first line changed", apache, "Mangosim\n" + line2, []string{noticeFile}},
		{"first line is a prefix of the word", apache, "man\n" + line2, []string{noticeFile}},
		{"first line extends the word", apache, "mangosims\n" + line2, []string{noticeFile}},
		{"two words on the first line", apache, "mangosim project\n" + line2, []string{noticeFile}},
		{"copyright year changed", apache, line1 + "Copyright 2025 Andrey Petrov\n", []string{noticeFile}},
		{"copyright owner changed", apache, line1 + "Copyright 2026 Someone Else\n", []string{noticeFile}},
		{"a word of the copyright line dropped", apache, line1 + "Copyright 2026 Petrov\n", []string{noticeFile}},
		{"one line only", apache, line1, []string{noticeFile}},
		{"trailing comment line", apache, noticeText + "# comment\n", []string{noticeFile}},
		{"empty line between", apache, line1 + "\n" + line2, []string{noticeFile}},
		{"empty line after", apache, noticeText + "\n", []string{noticeFile}},
		{"CRLF line ends", apache, "mangosim\r\nCopyright 2026 Andrey Petrov\r\n", []string{noticeFile}},
		{"trailing space", apache, line1 + "Copyright 2026 Andrey Petrov \n", []string{noticeFile}},
		{"no final newline", apache, "mangosim\nCopyright 2026 Andrey Petrov", []string{noticeFile}},
		{"empty NOTICE", apache, "", []string{noticeFile}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			for _, m := range licenseProblems(tt.license, []byte(tt.notice)) {
				got = append(got, strings.SplitN(m, ":", 2)[0])
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("flagged %q, want %q", got, tt.want)
			}
		})
	}
}
