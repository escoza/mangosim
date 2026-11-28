package fastpath

import (
	"crypto/sha256"
	"encoding"
	"encoding/binary"
	"hash"
	"hash/crc32"
)

// Poly values of the mangosim.crc32_update import (the polynomials themselves).
const (
	IEEE       = crc32.IEEE
	Castagnoli = crc32.Castagnoli
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

// CRC32Update is crc32.Update(crc, MakeTable(poly), p) for poly IEEE or
// Castagnoli; ok is false for any other poly.
func CRC32Update(poly, crc uint32, p []byte) (uint32, bool) {
	switch poly {
	case IEEE:
		return crc32.Update(crc, crc32.IEEETable, p), true
	case Castagnoli:
		return crc32.Update(crc, castagnoli, p), true
	}
	return 0, false
}

// SHA256 is scratch space for SHA256Block. Its contents never carry from one
// call to the next (every call overwrites the whole digest state), so one
// per goroutine can be reused for any number of calls.
type SHA256 struct {
	d   hash.Hash             // reusable sha256 digest; nil until the first call
	buf [4 + 32 + 64 + 8]byte // the crypto/sha256 marshaled state
}

const shaMagic = "sha\x03"

// Block runs the SHA-256 compression function over the whole 64-byte blocks
// of p starting from state h, and stores the new state in h: what Go's
// blockGeneric(dig, p) does to dig.h. A trailing partial block is ignored,
// as blockGeneric ignores it.
//
// The native compression (SHA-NI or AVX2 on amd64) is reached through
// crypto/sha256's documented state marshaling: a digest is set to state h
// with a block-aligned length, fed whole blocks, and read back.
func (s *SHA256) Block(h *[8]uint32, p []byte) {
	p = p[:len(p)&^63]
	if len(p) == 0 {
		return
	}
	if s.d == nil {
		s.d = sha256.New()
	}
	b := s.buf[:0]
	b = append(b, shaMagic...)
	for _, w := range h {
		b = binary.BigEndian.AppendUint32(b, w)
	}
	b = append(b, make([]byte, 64+8)...) // empty buffer, length 0
	if err := s.d.(encoding.BinaryUnmarshaler).UnmarshalBinary(b); err != nil {
		panic("fastpath: sha256 state: " + err.Error())
	}
	s.d.Write(p)
	st, err := s.d.(encoding.BinaryAppender).AppendBinary(s.buf[:0])
	if err != nil || len(st) != len(s.buf) || string(st[:4]) != shaMagic {
		panic("fastpath: sha256 state readback")
	}
	for i := range h {
		h[i] = binary.BigEndian.Uint32(st[4+4*i:])
	}
}
