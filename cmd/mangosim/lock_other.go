//go:build !unix

package main

// lockDir is a no-op where flock is unavailable.
func lockDir(dir string) (func(), error) { return func() {}, nil }

// lockFile is a no-op where flock is unavailable.
func lockFile(path string) (func(), error) { return func() {}, nil }
