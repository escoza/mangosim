//go:build !linux

package main

import "errors"

// fill is Linux only (fallocate); see fill_linux.go.
func fill(string) (int64, int, string, error) {
	return 0, 0, "", errors.New("trunc_up_full needs Linux")
}
