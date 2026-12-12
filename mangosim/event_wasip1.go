//go:build wasip1

package mangosim

// eventLead is the ASCII record separator that Event prepends to its
// single-write line under wasip1 so the host ends any pending partial line
// first without guessing from plain text (host/node.go).
const eventLead = "\x1e"
