// Package gitpack writes Git pack files.
package gitpack

import (
	"bytes"
	"compress/zlib"
	"crypto/sha1"
	"encoding/binary"
	"io"
)

// A Type is the type of a pack entry.
type Type byte

// The entry types of whole objects.
const (
	Commit Type = 1
	Tree   Type = 2
	Blob   Type = 3
)

var types = map[string]Type{"commit": Commit, "tree": Tree, "blob": Blob}

// TypeOf returns the entry type of objects of kind, or 0 for a kind a pack
// entry cannot hold.
func TypeOf(kind string) Type { return types[kind] }

// Header begins a version 2 pack of count entries. A writer that learns the
// count only at the end writes 0 and lets Finish fill it in.
func Header(count uint32) []byte {
	return binary.BigEndian.AppendUint32([]byte("PACK\x00\x00\x00\x02"), count)
}

// EntryHeader is the type and size header of a pack entry: the type in bits 4
// to 6 of the first byte, the size in its low 4 bits and 7 bits of each
// following byte, the high bit set on every byte but the last.
func EntryHeader(t Type, size int) []byte {
	h := []byte{byte(t)<<4 | byte(size&0x0f)}
	for size >>= 4; size > 0; size >>= 7 {
		h[len(h)-1] |= 0x80
		h = append(h, byte(size&0x7f))
	}
	return h
}

// An Encoder makes pack entries of whole objects, reusing its compressor. Use
// one per goroutine.
type Encoder struct {
	buf bytes.Buffer
	z   *zlib.Writer
}

// Entry returns the pack entry of an object of type t with body: its header
// and the zlib-compressed body. The entry is valid until the next call.
func (e *Encoder) Entry(t Type, body []byte) ([]byte, error) {
	e.buf.Reset()
	e.buf.Write(EntryHeader(t, len(body)))
	if e.z == nil {
		e.z = zlib.NewWriter(&e.buf)
	} else {
		e.z.Reset(&e.buf)
	}
	e.z.Write(body)
	if err := e.z.Close(); err != nil {
		return nil, err
	}
	return e.buf.Bytes(), nil
}

// Finish writes count into the header of the pack in f and appends its
// trailer, the SHA-1 of everything before it, then rewinds f.
func Finish(f interface {
	io.ReadWriteSeeker
	io.WriterAt
}, count uint32) error {
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], count)
	if _, err := f.WriteAt(n[:], 8); err != nil {
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	h := sha1.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if _, err := f.Write(h.Sum(nil)); err != nil {
		return err
	}
	_, err := f.Seek(0, io.SeekStart)
	return err
}
