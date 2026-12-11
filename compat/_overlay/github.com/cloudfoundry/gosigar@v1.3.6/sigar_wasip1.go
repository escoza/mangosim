// mangosim build overlay (compat, reach fix G): gosigar has one file per
// platform and none of them builds for wasip1, so the seven methods the
// untagged files call (concrete_sigar.go's Cpu.Get, LoadAverage.Get, Mem.Get,
// Mem.GetIgnoringCGroups, Swap.Get and FileSystemUsage.Get, and
// sigar_shared.go's (*ProcTime).Get) have no definition. Upstream ships no
// stub for a platform without a sigar backend; sigar_windows.go returns
// ErrNotImplemented from the methods it cannot answer, and this file is that
// answer for wasip1. Nothing is invented: every call returns gosigar's own
// ErrNotImplemented.

//go:build wasip1

package sigar

func (self *Cpu) Get() error {
	return ErrNotImplemented
}

func (self *LoadAverage) Get() error {
	return ErrNotImplemented
}

func (self *Mem) Get() error {
	return ErrNotImplemented
}

func (self *Mem) GetIgnoringCGroups() error {
	return ErrNotImplemented
}

func (self *Swap) Get() error {
	return ErrNotImplemented
}

func (self *FileSystemUsage) Get(path string) error {
	return ErrNotImplemented
}

func (self *ProcTime) Get(pid int) error {
	return ErrNotImplemented
}
