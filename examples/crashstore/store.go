// Package crashstore is an append-only key store whose test,
// TestStoreSurvivesPowerLoss, checks with crashtest.CrashRecover that every
// key Put acknowledged survives a power loss.
//
// With syncOnPut the store keeps its contract: Open fsyncs the directory
// after it creates the log, and Put fsyncs the log before it returns. Without
// it (the planted bug, MANGOSIM_DEMO_BUG=1 in the test) Put returns as soon as
// the bytes are in the page cache, and a power loss under
// `go test -exec 'mangosim exec'` can lose acknowledged keys.
package crashstore

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
)

// Store is an append-only set of keys, one per line of the file "log".
type Store struct {
	f         *os.File        // the log, open for appending
	keys      map[string]bool // every complete line of the log, and every key Put since Open
	syncOnPut bool            // fsync before Put returns (false is the bug)
}

// Open opens the store in dir, creating its log if needed, and reads every
// complete line; a torn last line (no newline) is ignored.
func Open(dir string, syncOnPut bool) (*Store, error) {
	name := filepath.Join(dir, "log")
	_, statErr := os.Stat(name)
	f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	s := &Store{f: f, keys: map[string]bool{}, syncOnPut: syncOnPut}
	if os.IsNotExist(statErr) && syncOnPut { // a new file's name is durable only after a directory fsync
		if err := syncDir(dir); err != nil {
			f.Close()
			return nil, err
		}
	}
	r := bufio.NewReader(f)
	for {
		line, err := r.ReadString('\n')
		if err != nil { // io.EOF, after a torn last line or none
			break
		}
		s.keys[strings.TrimSuffix(line, "\n")] = true
	}
	return s, nil
}

// Put appends key; when it returns nil, key is acknowledged.
func (s *Store) Put(key string) error {
	if _, err := s.f.WriteString(key + "\n"); err != nil {
		return err
	}
	s.keys[key] = true
	if s.syncOnPut {
		return s.f.Sync()
	}
	return nil
}

// Has reports whether key is in the store.
func (s *Store) Has(key string) bool { return s.keys[key] }

// Close closes the log.
func (s *Store) Close() error { return s.f.Close() }

// syncDir fsyncs the directory dir.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
