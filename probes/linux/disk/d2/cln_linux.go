//go:build linux

package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"go.escoza.com/mangosim/probes/linux/probe"
)

// prepareCln makes the D17 variants' durable starting names (the caller's sync -f, quiet wait
// and setup mark follow): the rename variants' base/x and base/a, two 4 KiB files of 'A' each
// written and fsynced, and the create variants' base/d1 and base/d2, two empty fsynced
// directories. base is fsynced after them, so every starting name is durable before the ops the
// row asks about.
func prepareCln(base, variant string) error {
	if probe.IsClnRename(variant) {
		for _, n := range []string{"x", "a"} {
			p := filepath.Join(base, n)
			f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
			if err != nil {
				return err
			}
			_, we := f.Write(bytes.Repeat([]byte{'A'}, 4096))
			se := f.Sync()
			f.Close()
			if err := we; err != nil {
				return err
			}
			if err := se; err != nil {
				return err
			}
		}
	} else {
		for _, n := range []string{"d1", "d2"} {
			p := filepath.Join(base, n)
			if err := os.Mkdir(p, 0o755); err != nil {
				return err
			}
			if err := fsyncPath(p, syscall.O_RDONLY|syscall.O_DIRECTORY); err != nil {
				return err
			}
		}
	}
	return fsyncPath(base, syscall.O_RDONLY|syscall.O_DIRECTORY)
}

// clnOps is the D17 variants' ops after the setup mark: one name change nothing has committed
// yet — rename(x, y), or the create, write and file-only fsync of d1/f — next to one fsync of an
// unrelated, clean inode (the durable file a for the rename variants, the untouched directory d2
// for the create one); the controls dirty a with 1 byte first (dirty_file_fsync_rename), fsync
// d1, the directory the create changed, instead (dirty_dir_fsync_create), or drop the fsync
// (nofsync_rename). Every op is one raw syscall with its result on its own line; a failed op
// fails the probe (row D21 measures where a name is durable, and an op that did not happen says
// nothing about that). The done mark follows at once, the late mark probe.ClnLateSecs after the
// ops began, past the next periodic commit.
func clnOps(base, variant string, t0 time.Time, mark func(string) error) error {
	emit := func(op string, kv ...any) {
		args := append([]any{"variant", variant, "op", op}, kv...)
		probe.Emit(id, args...)
	}
	if probe.IsClnRename(variant) {
		re := syscall.Rename(filepath.Join(base, "x"), filepath.Join(base, "y"))
		emit("rename", "file", "x", "to", "y", "err", errName(re))
		if re != nil {
			return re
		}
		if variant == probe.ClnNofsync {
			return clnMarks(t0, mark, variant)
		}
		fd, oe := syscall.Open(filepath.Join(base, "a"), syscall.O_WRONLY, 0)
		emit("open", "file", "a", "err", errName(oe))
		if oe != nil {
			return oe
		}
		if variant == probe.ClnDirtyRename {
			w, pe := syscall.Pwrite(fd, []byte{probe.ClnByte}, 0)
			emit("pwrite", "file", "a", "off", 0, "n", 1, "w", w, "err", errName(pe), "size", fstatSize(fd))
			if pe != nil {
				syscall.Close(fd)
				return pe
			}
		}
		se := syscall.Fsync(fd)
		emit("fsync", "file", "a", "err", errName(se))
		syscall.Close(fd)
		if se != nil {
			return se
		}
		return clnMarks(t0, mark, variant)
	}
	fd, oe := syscall.Open(filepath.Join(base, "d1", "f"), syscall.O_CREAT|syscall.O_EXCL|syscall.O_WRONLY, 0o644)
	emit("open", "file", "f", "dir", "d1", "err", errName(oe))
	if oe != nil {
		return oe
	}
	w, pe := syscall.Pwrite(fd, bytes.Repeat([]byte{'A'}, 4096), 0)
	emit("pwrite", "file", "f", "dir", "d1", "off", 0, "n", 4096, "w", w, "err", errName(pe), "size", fstatSize(fd))
	if pe != nil {
		syscall.Close(fd)
		return pe
	}
	se := syscall.Fsync(fd)
	emit("fsync", "file", "f", "dir", "d1", "err", errName(se), "size", fstatSize(fd))
	syscall.Close(fd)
	if se != nil {
		return se
	}
	dir := "d2"
	if variant == probe.ClnDirtyCreate {
		dir = "d1" // the control: the directory the create changed, not a clean one
	}
	if err := fsyncDirEmit(base, dir, emit); err != nil {
		return err
	}
	return clnMarks(t0, mark, variant)
}

// clnMarks takes the D17 marks: done at once, late probe.ClnLateSecs after the ops began, each
// with the probe's mark line (elapsed_ms since the setup mark).
func clnMarks(t0 time.Time, mark func(string) error, variant string) error {
	for _, m := range []struct {
		name string        // the mark's name: done or late
		at   time.Duration // the mark's offset from the setup mark
	}{{probe.ClnDoneMark, 0}, {probe.ClnLateMark, probe.ClnLateSecs * time.Second}} {
		if d := time.Until(t0.Add(m.at)); d > 0 {
			time.Sleep(d)
		}
		if err := mark(m.name); err != nil {
			return err
		}
		probe.Emit(id, "variant", variant, "mark", m.name, "elapsed_ms", time.Since(t0).Milliseconds())
	}
	return nil
}

// fsyncDirEmit opens base/<name> as a directory and fsyncs it, emitting both raw ops' results
// (the D17 measured dir fsync, or a prepare plumbing one when silent would do — but every op of
// the measured sequence is on its own line, so the dir fsync is too).
func fsyncDirEmit(base, name string, emit func(string, ...any)) error {
	p := filepath.Join(base, name)
	fd, oe := syscall.Open(p, syscall.O_RDONLY|syscall.O_DIRECTORY, 0)
	emit("open", "file", name, "err", errName(oe))
	if oe != nil {
		return oe
	}
	se := syscall.Fsync(fd)
	emit("fsync", "file", name, "err", errName(se))
	syscall.Close(fd)
	return se
}

// fsyncPath opens path with flags and fsyncs it (prepare plumbing: making the starting names
// durable, not a measured op).
func fsyncPath(path string, flags int) error {
	fd, err := syscall.Open(path, flags, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	if err := syscall.Fsync(fd); err != nil {
		return fmt.Errorf("fsync %s: %w", path, err)
	}
	return nil
}

// fstatSize is fd's file size by fstat, -1 if that fails.
func fstatSize(fd int) int64 {
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		return -1
	}
	return st.Size
}
