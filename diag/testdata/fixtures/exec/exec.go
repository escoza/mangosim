// Package exec starts a child process. It compiles for wasip1 and fails when it runs.
package exec

import osexec "os/exec"

func Echo(s string) ([]byte, error) { return osexec.Command("echo", s).Output() }
