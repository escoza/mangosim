package host

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// CacheTrimAge is how old a compiled-module entry in a cache dir may be
// before TrimCacheDir deletes it: every rebuilt guest is a new entry and
// wazero never removes one, so without a bound the dir grows with every
// build of every guest a user has run (wall-clock age; a cache is not sim
// state, R12 does not apply).
const CacheTrimAge = 7 * 24 * time.Hour

// CacheMaxBytes is the default size cap of one versioned subdirectory of a
// cache dir (TrimCacheDir's maxBytes): a guest entry is tens of MB, and a test
// loop that rebuilds its binary writes a new one per build, so the age bound
// alone let a day of gate runs fill a 10 GB disk.
const CacheMaxBytes int64 = 2 << 30

// cacheTrimEvery is how often one cache dir is walked at most: the stamp
// file's mtime is the last trim, and a call within this of it returns at
// once, so a process that makes a Compiler per run does not walk the dir
// each time.
const cacheTrimEvery = 24 * time.Hour

// cacheTrimStamp is the stamp file TrimCacheDir keeps in the cache dir: empty,
// its mtime the last trim (mtime only, so there is nothing to parse).
const cacheTrimStamp = ".mangosim-trim"

// TrimCacheDir deletes from dir the compiled-module entries older than
// maxAge, then in each versioned subdirectory the oldest entries (by mtime,
// then name) until the entries left total at most maxBytes; the newest entry
// of a subdirectory is never deleted, so the one a run just wrote stays even
// alone above the cap. maxBytes below 1 is an error (there is no "no cap").
// It runs at most once a day: the first call walks the dir and stamps it
// (cacheTrimStamp), and a call less than a day after the last trim does
// nothing, whatever is in the dir. Only regular files directly inside
// wazero's versioned subdirectories of dir (wazero-<version>-GOARCH-GOOS)
// are entries: a file beside those subdirectories, or anything in a
// directory of another name, is the user's and stays. A file another
// process is reading can be deleted meanwhile (POSIX keeps its bytes for
// that reader), so no lock is taken. The error names the path that failed;
// the entries removed before it stay removed, and the stamp is not written,
// so the next call tries again.
func TrimCacheDir(dir string, maxAge time.Duration, maxBytes int64) error {
	return trimCacheDir(dir, maxAge, maxBytes, time.Now())
}

// trimCacheDir is TrimCacheDir at now (a test sets it to pin the boundaries).
func trimCacheDir(dir string, maxAge time.Duration, maxBytes int64, now time.Time) error {
	if maxBytes < 1 {
		return fmt.Errorf("host: trim cache: size cap %d, want 1 or more bytes", maxBytes)
	}
	stamp := filepath.Join(dir, cacheTrimStamp)
	if fi, err := os.Stat(stamp); err == nil {
		if now.Sub(fi.ModTime()) < cacheTrimEvery {
			return nil // trimmed today already
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("host: trim cache %s: %w", stamp, err)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("host: trim cache: %w", err)
	}
	cutoff := now.Add(-maxAge) // an entry modified strictly before this is older than maxAge
	for _, e := range ents {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), "wazero-") {
			continue
		}
		sub := filepath.Join(dir, e.Name())
		files, err := os.ReadDir(sub)
		if err != nil {
			return fmt.Errorf("host: trim cache: %w", err)
		}
		var left []fs.FileInfo // the entries the age trim keeps
		for _, f := range files {
			fi, err := f.Info()
			if err != nil {
				return fmt.Errorf("host: trim cache: %w", err)
			}
			if !fi.Mode().IsRegular() {
				continue
			}
			if !fi.ModTime().Before(cutoff) {
				left = append(left, fi)
				continue
			}
			if err := removeEntry(filepath.Join(sub, f.Name())); err != nil {
				return err
			}
		}
		if err := trimCacheSize(sub, left, maxBytes); err != nil {
			return err
		}
	}
	if err := os.WriteFile(stamp, nil, 0o644); err != nil {
		return fmt.Errorf("host: trim cache: %w", err)
	}
	// The stamp's mtime is now (the write's own clock, to a file system tick).
	if err := os.Chtimes(stamp, now, now); err != nil {
		return fmt.Errorf("host: trim cache: %w", err)
	}
	return nil
}

// trimCacheSize deletes from sub the oldest of its entries es (by mtime, then
// name) until the rest total at most maxBytes, and never the newest one.
func trimCacheSize(sub string, es []fs.FileInfo, maxBytes int64) error {
	var total int64
	for _, e := range es {
		total += e.Size()
	}
	slices.SortFunc(es, func(a, b fs.FileInfo) int {
		if c := a.ModTime().Compare(b.ModTime()); c != 0 {
			return c
		}
		return strings.Compare(a.Name(), b.Name())
	})
	for i := 0; total > maxBytes && i < len(es)-1; i++ {
		if err := removeEntry(filepath.Join(sub, es[i].Name())); err != nil {
			return err
		}
		total -= es[i].Size()
	}
	return nil
}

// removeEntry deletes one cache entry; one already gone (another process
// trimmed it) is no error.
func removeEntry(p string) error {
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("host: trim cache: %w", err)
	}
	return nil
}
