// Package sysinfo calls a linux syscall that wasip1 does not have.
package sysinfo

import "syscall"

// Uptime reads the system information.
func Uptime() (int64, error) {
	var info syscall.Sysinfo_t
	err := syscall.Sysinfo(&info)
	return int64(info.Uptime), err
}
