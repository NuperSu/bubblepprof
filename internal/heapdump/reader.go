package heapdump

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/NuperSu/bubblepprof/internal/heapsnapshot"
)

// reader is a primitive stream reader for the heap dump binary format.
// All integer fields in the dump are encoded as uvarints, strings and
// memory ranges are length-prefixed by uvarints, and bools are 0/1
// uvarints. See runtime/heapdump.go for the source of truth.
type reader struct {
	ctx     context.Context
	r       *bufio.Reader
	limits  Limits
	offset  int64
	scratch []byte
}

// Limits configures conservative safety bounds for length-prefixed fields.
// A zero value disables the corresponding limit.
type Limits struct {
	MaxStringBytes  uint64
	MaxMemRangeSize uint64
}

func newReader(src io.Reader, limits Limits) *reader {
	if br, ok := src.(*bufio.Reader); ok {
		return &reader{r: br, limits: limits}
	}
	return &reader{r: bufio.NewReader(src), limits: limits}
}

// Offset returns the approximate byte offset of the next byte to be read.
// It is best-effort and intended for error messages.
func (r *reader) Offset() int64 { return r.offset }

func (r *reader) readByte() (byte, error) {
	if r.ctx != nil {
		if err := r.ctx.Err(); err != nil {
			return 0, err
		}
	}
	b, err := r.r.ReadByte()
	if err == nil {
		r.offset++
	}
	return b, err
}

func (r *reader) readFull(buf []byte) error {
	if r.ctx != nil {
		if err := r.ctx.Err(); err != nil {
			return err
		}
	}
	n, err := io.ReadFull(r.r, buf)
	r.offset += int64(n)
	return err
}

// Uvarint reads a variable-length unsigned integer.
func (r *reader) Uvarint() (uint64, error) {
	var x uint64
	var shift uint
	for i := 0; i < 10; i++ {
		b, err := r.readByte()
		if err != nil {
			if err == io.EOF && i > 0 {
				return 0, io.ErrUnexpectedEOF
			}
			return 0, err
		}
		if b < 0x80 {
			if i == 9 && b > 1 {
				return 0, errors.New("uvarint overflow")
			}
			return x | uint64(b)<<shift, nil
		}
		x |= uint64(b&0x7f) << shift
		shift += 7
	}
	return 0, errors.New("uvarint overflow")
}

// Bool reads a single boolean encoded as a 0/1 uvarint.
func (r *reader) Bool() (bool, error) {
	v, err := r.Uvarint()
	if err != nil {
		return false, err
	}
	switch v {
	case 0:
		return false, nil
	case 1:
		return true, nil
	default:
		return false, fmt.Errorf("invalid bool value %d", v)
	}
}

// Bytes reads a length-prefixed byte slice (used for strings and memory
// ranges). The returned slice is always a freshly allocated copy.
func (r *reader) Bytes() ([]byte, error) {
	buf, _, err := r.bytesWithFileOffset()
	return buf, err
}

// bytesWithFileOffset reads a length-prefixed byte slice and additionally
// reports the byte offset (within the stream consumed by this reader) at
// which the payload starts — i.e. immediately after the uvarint length
// prefix. ParseLazyContents uses this to seed a ContentResolver so the
// payload bytes can be re-fetched from the underlying file on demand.
func (r *reader) bytesWithFileOffset() ([]byte, int64, error) {
	n, err := r.memoryRangeLength()
	if err != nil {
		return nil, 0, err
	}
	payloadOff := r.offset
	if n == 0 {
		return nil, payloadOff, nil
	}
	buf, err := r.readPayload(n)
	if err != nil {
		return nil, 0, err
	}
	return buf, payloadOff, nil
}

func (r *reader) memoryRangeLength() (uint64, error) {
	n, err := r.Uvarint()
	if err != nil {
		return 0, err
	}
	if r.limits.MaxMemRangeSize != 0 && n > r.limits.MaxMemRangeSize {
		return 0, fmt.Errorf("memory range length %d exceeds limit %d", n, r.limits.MaxMemRangeSize)
	}
	if n > uint64(^uint(0)>>1) {
		return 0, fmt.Errorf("memory range length %d exceeds platform allocation bound", n)
	}
	if r.offset < 0 || n > uint64(math.MaxInt64-r.offset) {
		return 0, fmt.Errorf("memory range file offset overflows int64")
	}
	return n, nil
}

// lazyBytes retains small memory ranges and drains larger ones with bounded
// storage, preserving the payload size and file offset in either case.
func (r *reader) lazyBytes() ([]byte, uint64, int64, error) {
	n, err := r.memoryRangeLength()
	if err != nil {
		return nil, 0, 0, err
	}
	off := r.offset
	if n <= 64<<10 {
		contents, err := r.readPayload(n)
		return contents, n, off, err
	}
	if r.scratch == nil {
		r.scratch = make([]byte, 64<<10)
	}
	for left := n; left > 0; {
		part := r.scratch[:min(left, uint64(len(r.scratch)))]
		if err := r.readFull(part); err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return nil, 0, 0, err
		}
		left -= uint64(len(part))
	}
	return nil, n, off, nil
}

// String reads a length-prefixed UTF-8 string.
func (r *reader) String() (string, error) {
	n, err := r.Uvarint()
	if err != nil {
		return "", err
	}
	if r.limits.MaxStringBytes != 0 && n > r.limits.MaxStringBytes {
		return "", fmt.Errorf("string length %d exceeds limit %d", n, r.limits.MaxStringBytes)
	}
	if n == 0 {
		return "", nil
	}
	if n > uint64(^uint(0)>>1) {
		return "", fmt.Errorf("string length %d exceeds platform allocation bound", n)
	}
	buf, err := r.readPayload(n)
	if err != nil {
		return "", err
	}
	return string(buf), nil
}

// readPayload grows only as bytes arrive, never from an untrusted prefix alone.
func (r *reader) readPayload(n uint64) ([]byte, error) {
	const chunkSize = 64 << 10
	chunk := make([]byte, min(n, chunkSize))
	var buf []byte
	for n > 0 {
		part := chunk[:min(n, chunkSize)]
		if err := r.readFull(part); err != nil {
			if err == io.EOF {
				err = io.ErrUnexpectedEOF
			}
			return nil, err
		}
		if n <= chunkSize && len(buf) == 0 {
			return part, nil
		}
		buf = append(buf, part...)
		n -= uint64(len(part))
	}
	return buf, nil
}

// FieldList reads a heap dump field list terminated by FieldKindEol.
func (r *reader) FieldList() ([]heapsnapshot.Field, error) {
	var fields []heapsnapshot.Field
	for {
		kind, err := r.Uvarint()
		if err != nil {
			return nil, err
		}
		k := heapsnapshot.FieldKind(kind)
		if k == heapsnapshot.FieldKindEol {
			return fields, nil
		}
		off, err := r.Uvarint()
		if err != nil {
			return nil, err
		}
		fields = append(fields, heapsnapshot.Field{Kind: k, Offset: off})
	}
}

// readLine reads until the next '\n' (inclusive) and returns the line
// excluding the newline. It is used for the heap dump header which is
// not uvarint-encoded.
func (r *reader) readLine() (string, error) {
	// The format signature is short. Bound malformed input without ReadString's
	// unbounded allocation when a file has no newline.
	line := make([]byte, 0, 32)
	for len(line) < 1024 {
		b, err := r.readByte()
		if err != nil {
			if err == io.EOF && len(line) > 0 {
				err = io.ErrUnexpectedEOF
			}
			return "", err
		}
		if b == '\n' {
			return string(line), nil
		}
		line = append(line, b)
	}
	return "", fmt.Errorf("heap dump header exceeds 1024 bytes")
}
