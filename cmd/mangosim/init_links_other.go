//go:build !unix

package main

import "os"

// initLinkCount reports that this platform does not expose a hard-link count,
// so AGENTS.md with several links is not refused here.
func initLinkCount(info os.FileInfo) (uint64, bool) { return 0, false }
