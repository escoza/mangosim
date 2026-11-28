// Package probe is the one-line-per-observation format shared by the real-Linux
// probes under probes/linux and the sim tests that compare against their
// fixtures. Format: `PROBE <id> k=v k=v ...`, then `PROBE <id> OK` or
// `PROBE <id> FAIL <reason>`. See the plan document section 4
// and docs/grounding.md.
package probe

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
)

// Obs is one parsed PROBE line.
type Obs struct {
	// ID is the probe id (for example "d2"); never empty.
	ID string `json:"id"`
	// Status is "" for an observation line, "OK" or "FAIL" for a terminal line.
	Status string `json:"status,omitempty"`
	// KV holds the key=value pairs of an observation line; for FAIL the key
	// "reason" holds the text. Nil for OK lines.
	KV map[string]string `json:"kv,omitempty"`
}

// Emit writes an observation line to stdout. kv is alternating key, value;
// values are formatted with %v and quoted if they contain space, quote or '='.
func Emit(id string, kv ...any) { EmitTo(os.Stdout, id, kv...) }

// EmitTo is Emit onto w. It panics on a malformed call (odd kv, non-string key,
// space in id or key): a programmer error at the API boundary.
func EmitTo(w io.Writer, id string, kv ...any) {
	if id == "" || strings.ContainsAny(id, " \t\n") {
		panic("probe: bad id " + strconv.Quote(id))
	}
	if len(kv)%2 != 0 {
		panic("probe: odd kv for " + id)
	}
	var b strings.Builder
	b.WriteString("PROBE " + id)
	for i := 0; i < len(kv); i += 2 {
		k, ok := kv[i].(string)
		if !ok || k == "" || strings.ContainsAny(k, " \t\n=\"") {
			panic(fmt.Sprintf("probe: bad key %v for %s", kv[i], id))
		}
		b.WriteString(" " + k + "=" + quote(fmt.Sprint(kv[i+1])))
	}
	b.WriteString("\n")
	io.WriteString(w, b.String())
}

// Done writes the terminal OK line.
func Done(id string) { fmt.Printf("PROBE %s OK\n", id) }

// Fail writes the terminal FAIL line.
func Fail(id string, err error) {
	fmt.Printf("PROBE %s FAIL %s\n", id, strconv.Quote(err.Error()))
}

func quote(v string) string {
	if v == "" || strings.ContainsAny(v, " \t\n\"=") {
		return strconv.Quote(v)
	}
	return v
}

// Parse reads PROBE lines from r and ignores every other line. A malformed
// PROBE line is an error (fail closed), not skipped.
func Parse(r io.Reader) ([]Obs, error) {
	var out []Obs
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if line != "PROBE" && !strings.HasPrefix(line, "PROBE ") {
			continue
		}
		o, err := parseLine(strings.TrimPrefix(strings.TrimPrefix(line, "PROBE"), " "))
		if err != nil {
			return nil, fmt.Errorf("probe: line %d: %w", n, err)
		}
		out = append(out, o)
	}
	return out, sc.Err()
}

func parseLine(s string) (Obs, error) {
	id, rest, _ := strings.Cut(s, " ")
	if id == "" {
		return Obs{}, fmt.Errorf("empty id")
	}
	o := Obs{ID: id}
	rest = strings.TrimSpace(rest)
	switch {
	case rest == "OK":
		o.Status = "OK"
		return o, nil
	case rest == "FAIL" || strings.HasPrefix(rest, "FAIL "):
		o.Status = "FAIL"
		reason := strings.TrimSpace(strings.TrimPrefix(rest, "FAIL"))
		if u, err := strconv.Unquote(reason); err == nil {
			reason = u
		}
		o.KV = map[string]string{"reason": reason}
		return o, nil
	}
	o.KV = map[string]string{}
	for rest != "" {
		eq := strings.IndexByte(rest, '=')
		if eq <= 0 || strings.ContainsAny(rest[:eq], " \t\"") {
			return Obs{}, fmt.Errorf("bad key in %q", rest)
		}
		k := rest[:eq]
		rest = rest[eq+1:]
		var v string
		if strings.HasPrefix(rest, `"`) {
			q, err := strconv.QuotedPrefix(rest)
			if err != nil {
				return Obs{}, fmt.Errorf("bad quoted value for %s: %w", k, err)
			}
			v, _ = strconv.Unquote(q)
			rest = rest[len(q):]
		} else {
			v, rest, _ = strings.Cut(rest, " ")
		}
		if _, dup := o.KV[k]; dup {
			return Obs{}, fmt.Errorf("duplicate key %s", k)
		}
		o.KV[k] = v
		rest = strings.TrimLeft(rest, " ")
	}
	return o, nil
}

// Fixture is one committed real-Linux measurement: provenance plus the parsed
// observations. Fixtures live in probes/linux/testdata/*.json.
type Fixture struct {
	// Row is the grounding row id(s), comma separated (docs/grounding.md).
	Row string `json:"row"`
	// FS is the filesystem type measured.
	FS string `json:"fs"`
	// Kernel is `uname -r` of the machine the probe ran on.
	Kernel string `json:"kernel"`
	// Mkfs is the mkfs command line used.
	Mkfs string `json:"mkfs"`
	// Mount is the mount options as the kernel reports them in /proc/mounts.
	Mount string `json:"mount"`
	// Tool records tool versions (mkfs, dmsetup).
	Tool string `json:"tool"`
	// Date is the UTC date of the run.
	Date string `json:"date"`
	// Env holds the settings the observations depend on, as read on the
	// probe machine (key -> raw value; RequiredEnv lists the keys per FS).
	// Nil fails Validate.
	Env map[string]string `json:"env"`
	// Obs are the PROBE observations, in order.
	Obs []Obs `json:"obs"`
}

// Validate fails closed: a fixture without provenance, without observations, or
// with a FAIL line or a probe id lacking its terminal OK is not evidence.
func (f Fixture) Validate() error {
	for name, v := range map[string]string{"row": f.Row, "fs": f.FS, "kernel": f.Kernel, "mkfs": f.Mkfs, "mount": f.Mount, "date": f.Date} {
		if strings.TrimSpace(v) == "" {
			return fmt.Errorf("fixture: empty %s", name)
		}
	}
	need, err := RequiredEnv(f.FS)
	if err != nil {
		return err
	}
	for _, k := range need {
		if strings.TrimSpace(f.Env[k]) == "" {
			return fmt.Errorf("fixture: env %s not recorded", k)
		}
	}
	if len(f.Obs) == 0 {
		return fmt.Errorf("fixture: no observations")
	}
	seen, ok := map[string]bool{}, map[string]bool{}
	for _, o := range f.Obs {
		switch o.Status {
		case "":
			seen[o.ID] = true
		case "OK":
			ok[o.ID] = true
		default:
			return fmt.Errorf("fixture: probe %s reported %s %v", o.ID, o.Status, o.KV)
		}
	}
	for id := range seen {
		if !ok[id] {
			return fmt.Errorf("fixture: probe %s has observations but no terminal OK", id)
		}
	}
	return nil
}

// commonEnv are the settings every disk fixture records: what the timings of
// writeback and the drive-cache behaviour depend on.
var commonEnv = []string{
	"uname_v",                      // uname -v (kernel build)
	"proc_mounts",                  // the /proc/mounts line of the mount under test
	"vm.dirty_expire_centisecs",    // age at which dirty pages are written back
	"vm.dirty_writeback_centisecs", // flusher wake-up period
	"vm.dirty_ratio", "vm.dirty_background_ratio", "vm.dirty_bytes", "vm.dirty_background_bytes",
	"write_cache.dm", "write_cache.data_loop", "write_cache.log_loop", // /sys/block/*/queue/write_cache
	"fua.dm", // /sys/block/<dm>/queue/fua
}

// fsEnv are the extra settings per filesystem type. A type not listed here
// has no defined provenance and fails Validate.
var fsEnv = map[string][]string{
	"ext4": {"ext4_options", "dumpe2fs_h"},            // /proc/fs/ext4/<dev>/options; dumpe2fs -h of the fresh image
	"xfs":  {"fs.xfs.xfssyncd_centisecs", "xfs_info"}, // xfssyncd period; xfs_info of the mount
}

// RequiredEnv returns the Env keys a fixture of filesystem fs must record. An
// unknown fs is an error (fail closed).
func RequiredEnv(fs string) ([]string, error) {
	extra, ok := fsEnv[fs]
	if !ok {
		return nil, fmt.Errorf("fixture: no provenance rule for fs %q", fs)
	}
	return append(append([]string{}, commonEnv...), extra...), nil
}

// Keys returns the sorted keys of o.KV.
func (o Obs) Keys() []string {
	ks := make([]string, 0, len(o.KV))
	for k := range o.KV {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// AppendChunks and AppendByte are the content of the d2 probe's
// append_nofsync variant (row D3), shared with the replay tool that
// classifies it: chunk i is 4096 bytes of AppendByte(i), written i seconds
// after the start.
const AppendChunks = 40

func AppendByte(i int) byte { return byte('a' + i%26) }

// The B5 pilot (nutsdb bucket.Meta, ../disk/b5): the replay variant name, the two files it
// inspects, and the bytes written to bucket.Meta (B5MetaLen bytes of 'B': the size of nutsdb's
// two bucket entries "kv" and "j": 2*(10+8+2) + len("kv") + len("j")).
const (
	B5Variant  = "nutsdb_meta"
	B5MetaFile = "bucket.Meta"
	B5DatFile  = "0.dat"
	B5MetaLen  = 43
)

// B5Meta returns the bytes the b5 probe writes to bucket.Meta.
func B5Meta() []byte { return bytes.Repeat([]byte{'B'}, B5MetaLen) }

// The L1 litmus (../disk/l1): a file f of
// L1Prefix bytes is written and fsynced, then L1Tail bytes are appended with no fsync of f, and a
// journal commit is forced some other way. The replay variants are the three ways of forcing it.
const (
	L1Commit = "l1_commit" // fsync of an unrelated file g
	L1Wait   = "l1_wait"   // wait L1WaitSecs for the periodic commit (commit=5)
	L1Ctl    = "l1_ctl"    // control: the append is fsynced
	L1File   = "f"         // the file under test, in base/
	L1Other  = "g"         // the unrelated file of L1Commit, in base/

	L1Prefix   = 52664 // bytes written and fsynced before the append
	L1Tail     = 93    // bytes appended
	L1WaitSecs = 5.5   // L1Wait: seconds between the append and the mark "committed"
)

// IsL1 reports whether variant is one of the L1 variants.
func IsL1(variant string) bool {
	return variant == L1Commit || variant == L1Wait || variant == L1Ctl
}

// L1Data returns the L1Prefix+L1Tail bytes f ends up with: letters a-z by offset for the prefix,
// 'T' for the tail (so a zero or a stale byte in either part is told from written data).
func L1Data() []byte {
	b := make([]byte, L1Prefix+L1Tail)
	for i := range b {
		b[i] = byte('a' + i%26)
		if i >= L1Prefix {
			b[i] = 'T'
		}
	}
	return b
}

// ClassifyL1 names what f holds in litmus L1 (the data is L1Data: L1Prefix bytes, then L1Tail
// bytes of 'T'): "empty", "zeros" (all zero), "old" (exactly the fsynced prefix), "prefix" (a
// shorter correct prefix), "full" (all L1Prefix+L1Tail bytes), "zerotail" (the full size, the
// prefix right, the tail all zero: the sim's size-ahead state), "tailpart" (longer than the
// prefix, shorter than full, right data), "zeropart" (longer than the prefix, shorter than full,
// zero tail), "hole" (the prefix has zeros where data belongs and no other wrong byte; the tail is not looked at), "other".
func ClassifyL1(b []byte) string {
	want := L1Data()
	n := min(len(b), L1Prefix)
	switch {
	case len(b) == 0:
		return "empty"
	case bytes.Equal(b, make([]byte, len(b))):
		return "zeros"
	case len(b) > len(want):
		return "other"
	case !bytes.Equal(b[:n], want[:n]):
		for i, c := range b[:n] {
			if c != want[i] && c != 0 {
				return "other"
			}
		}
		return "hole"
	case len(b) <= L1Prefix:
		if len(b) == L1Prefix {
			return "old"
		}
		return "prefix"
	case bytes.Equal(b[L1Prefix:], want[L1Prefix:len(b)]):
		if len(b) == len(want) {
			return "full"
		}
		return "tailpart"
	case bytes.Equal(b[L1Prefix:], make([]byte, len(b)-L1Prefix)):
		if len(b) == len(want) {
			return "zerotail"
		}
		return "zeropart"
	}
	return "other"
}

// The D9 truncate probes (../disk/d2 variants trunc_*; docs/grounding.md row D9). A
// trunc_down_* file starts as TruncBlocks blocks of TruncData, written and durable before
// "setup"; it is then truncated to its smaller size (TruncSizes) with no fsync (trunc_down_part,
// trunc_down_block) or with an fsync after (trunc_down_fsync, the control). The trunc_up_full
// file starts as the first TruncUpStart bytes of TruncData, durable; the filesystem is then
// filled until a write fails with ENOSPC, and the file is grown to TruncUpSize with ftruncate.
const (
	TruncDownPart  = "trunc_down_part"  // to TruncPartSize (not block-aligned), no fsync
	TruncDownBlock = "trunc_down_block" // to TruncBlockSize (block-aligned), no fsync
	TruncDownFsync = "trunc_down_fsync" // to TruncPartSize, then fsync (control)
	TruncUpFull    = "trunc_up_full"    // fill the filesystem, then grow to TruncUpSize

	TruncBlocks    = 16           // 4096-byte blocks in a trunc_down_* file before the truncate
	TruncPartSize  = 5*4096 + 100 // a size inside block 5
	TruncBlockSize = 8 * 4096     // a block boundary
	TruncUpStart   = 4096         // trunc_up_full's size before the grow
	TruncUpSize    = 1 << 20      // trunc_up_full's size after the grow
)

// The D10 full-filesystem write probes (../disk/d2 variants spc_*; docs/grounding.md
// row D10). The filesystem is filled until a write fails with ENOSPC; the variant then pwrite()s
// at a chosen offset (the name-op variants instead create, mkdir, rename, link or unlink a name), first with the filesystem full (phase SpcZero), then, after SpcFreeLoose
// bytes are freed by shrinking the fill file (phase SpcSmall), on a second, identical file. A
// write's returned count and errno and the fsync after it are the measurement; the probe takes
// no timed marks, so the replay builds no crash state (row D10 makes no power-loss claim).
const (
	SpcOverwrite      = "spc_overwrite"       // pwrite SpcPwriteBytes at 0 of a durable 4-block file
	SpcOverwriteMulti = "spc_overwrite_multi" // pwrite SpcOverwriteSize at 0 of the same file
	SpcExtend         = "spc_extend"          // pwrite SpcPwriteBytes at the end of a durable 1-block file
	SpcCreate         = "spc_create"          // a new file's first pwrite of SpcPwriteBytes at 0
	SpcHole           = "spc_hole"            // pwrite SpcPwriteBytes into the hole of a durable SpcHoleSize sparse file
	SpcZerolen        = "spc_zerolen"         // pwrite 0 bytes at 0 and at the end of a durable 1-block file
	SpcTail           = "spc_tail"            // pwrite at the end of a durable SpcTailSize file (its last block is partly filled)
	SpcUnaligned      = "spc_unaligned"       // pwrite SpcPwriteBytes at SpcUnalignedOff of a durable SpcUnalignedOff-byte file

	// The name ops (no data written; every file they name is empty, so none frees or needs a
	// data block of its own): what a full filesystem does to the directory entry alone.
	SpcEmpty      = "spc_empty"       // open(O_CREAT|O_EXCL) a new empty file in base, then fsync it
	SpcMkdir      = "spc_mkdir"       // mkdir a new directory in base
	SpcRenameOver = "spc_rename_over" // rename an empty file onto an existing empty file in base
	SpcRenameNew  = "spc_rename_new"  // rename an empty file to a new name in base (its block has room)
	SpcRenameFull = "spc_rename_full" // rename an empty file from base to a new SpcLongName-byte name in a directory whose block is full
	SpcLink       = "spc_link"        // link an empty file to a new name in base
	SpcUnlink     = "spc_unlink"      // unlink an empty file in base
	SpcDirSize    = 4096              // the directory size spc_rename_full keeps its full directories at (one block)
	SpcLongName   = 255               // NAME_MAX: the length of every entry name in spc_rename_full's full directories

	SpcPwriteBytes   = 16384 // the write length of spc_extend, spc_create, spc_hole and spc_unaligned (spc_overwrite: 4096)
	SpcOverwriteSize = 16384 // spc_overwrite*'s durable file: 4 blocks
	SpcHoleSize      = 65536 // spc_hole's sparse file
	SpcZerolenSize   = 4096  // spc_zerolen's durable file: 1 block; its len-0 writes go at 0 and at this offset
	SpcTailSize      = 6000  // spc_tail's durable file: a full block plus 1904 bytes of the next
	SpcTailInBlock   = 1000  // spc_tail's zero-phase write: bytes at SpcTailSize, inside the last held block
	SpcTailCross     = 4000  // spc_tail's small-phase write: bytes at SpcTailSize, crossing into a new block
	SpcUnalignedOff  = 1000  // spc_unaligned's durable file size and its write's offset (not block-aligned)
	SpcFreeLoose     = 8192  // bytes freed for phase SpcSmall (2 filesystem blocks; 6 KiB is not block-sized)
	SpcZero          = "zero"
	SpcSmall         = "small"
)

// IsSpc reports whether variant is one of the D10 full-filesystem write variants.
func IsSpc(variant string) bool {
	switch variant {
	case SpcOverwrite, SpcOverwriteMulti, SpcExtend, SpcCreate, SpcHole, SpcZerolen, SpcTail, SpcUnaligned,
		SpcEmpty, SpcMkdir, SpcRenameOver, SpcRenameNew, SpcRenameFull, SpcLink, SpcUnlink:
		return true
	}
	return false
}

// The D17 clean-fsync probes (../disk/d2 variants clean_* and the two controls; docs/
// grounding.md row D21): the starting names are made durable, then the journal is waited out
// (ClnQuietSecs past the periodic commit: ext4's commit=5 and XFS's xfssyncd at 30 s), the setup
// mark is taken, and one name change that nothing has committed yet is left in the running
// transaction next to one fsync of an unrelated, CLEAN inode. The probe marks right after the
// ops (ClnDoneMark) and again ClnLateSecs later, past the next periodic commit (ClnLateMark).
const (
	ClnFileRename  = "clean_file_fsync_rename" // rename x->y, then fsync of the clean file base/a
	ClnDirCreate   = "clean_dir_fsync_create"  // create+write+fsync base/d1/f (d1 not fsynced), then fsync of the clean dir base/d2
	ClnDirtyRename = "dirty_file_fsync_rename" // control: as clean_file_fsync_rename, but 1 byte is written to a before its fsync
	ClnNofsync     = "nofsync_rename"          // control: as clean_file_fsync_rename, no fsync at all
	ClnDirtyCreate = "dirty_dir_fsync_create"  // control: as clean_dir_fsync_create, but fsync(d1), the directory that holds f

	ClnQuietSecs = 35 // waited after sync() before the setup mark: past ext4's 5 s commit and XFS's 30 s sync worker
	ClnLateSecs  = 40 // from the ops to the late mark: past the next periodic commit on both filesystems
	ClnDoneMark  = "done"
	ClnLateMark  = "late"

	ClnByte = 'B' // the 1 byte the dirty-rename control writes at offset 0 of a (which holds 'A's)
)

// IsCln reports whether variant is one of the D17 clean-fsync variants.
func IsCln(variant string) bool {
	switch variant {
	case ClnFileRename, ClnDirCreate, ClnDirtyRename, ClnNofsync, ClnDirtyCreate:
		return true
	}
	return false
}

// IsClnRename reports whether variant is one of the D17 variants whose name change is a rename
// in base (x to y); the others create d1/f.
func IsClnRename(variant string) bool {
	return variant == ClnFileRename || variant == ClnDirtyRename || variant == ClnNofsync
}

// IsTrunc reports whether variant is one of the D9 truncate variants.
func IsTrunc(variant string) bool {
	switch variant {
	case TruncDownPart, TruncDownBlock, TruncDownFsync, TruncUpFull:
		return true
	}
	return false
}

// TruncData returns the TruncBlocks*4096 bytes of a trunc_down_* file: block i is 4096 bytes of
// AppendByte(i), so a stale or misplaced block is told from the right one.
func TruncData() []byte {
	b := make([]byte, TruncBlocks*4096)
	for i := range b {
		b[i] = AppendByte(i / 4096)
	}
	return b
}

// TruncSizes returns a truncate variant's file size before and after the ftruncate; 0, 0 for a
// variant that is not a truncate one.
func TruncSizes(variant string) (from, to int) {
	switch variant {
	case TruncDownPart, TruncDownFsync:
		return TruncBlocks * 4096, TruncPartSize
	case TruncDownBlock:
		return TruncBlocks * 4096, TruncBlockSize
	case TruncUpFull:
		return TruncUpStart, TruncUpSize
	}
	return 0, 0
}

// ClassifyTrunc names what a truncate variant's file holds after a crash, with from and to its
// sizes before and after the ftruncate (TruncSizes) and lo = min(from, to): "empty"; "short" (a
// correct prefix shorter than lo: data both sizes keep is lost); "old" (size from, the bytes
// before the truncate); "new" (size to: for a shrink the first to bytes, for a grow the old bytes
// then zeros); "between" (a size strictly between from and to, the old bytes up to lo, then for a
// shrink the old bytes, for a grow zeros); for a shrink only, "zerotail" (a size past to, the old
// bytes up to to, all zeros after) and "holetail" (past to, after it a mix of old bytes and
// zeros); "other" for anything else (a wrong byte before lo, a size past both, a grow whose new
// part is not zeros, a variant that is not a truncate one).
func ClassifyTrunc(variant string, b []byte) string {
	from, to := TruncSizes(variant)
	if from == 0 {
		return "other"
	}
	want := TruncData()[:from]
	lo, hi := min(from, to), max(from, to)
	n := len(b)
	switch {
	case n == 0:
		return "empty"
	case n > hi:
		return "other"
	case n < lo:
		if bytes.Equal(b, want[:n]) {
			return "short"
		}
		return "other"
	case !bytes.Equal(b[:lo], want[:lo]):
		return "other"
	case n == lo && to < from:
		return "new"
	case n == lo:
		return "old"
	}
	tail := b[lo:]
	zero := bytes.Equal(tail, make([]byte, len(tail)))
	if to > from { // a grow: the new part reads as zeros
		switch {
		case !zero:
			return "other"
		case n == hi:
			return "new"
		}
		return "between"
	}
	switch {
	case bytes.Equal(tail, want[lo:n]) && n == hi:
		return "old"
	case bytes.Equal(tail, want[lo:n]):
		return "between"
	case zero:
		return "zerotail"
	}
	for i, c := range tail {
		if c != 0 && c != want[lo+i] {
			return "other"
		}
	}
	return "holetail"
}
