package rardecode

import (
	"encoding/binary"
	"io"
	"math/bits"
)

type bitReader interface {
	readBits(n uint8) (int, error) // read n bits of data
	unreadBits(n uint8)            // revert the reading of the last n bits read
}

// rar5BitReader is a bitReader that reads bytes from a byteReader and stops with io.EOF after l bits.
//
// Gobble: bytes are fetched from the underlying reader in bulk into buf
// instead of one ReadByte call (through several interfaces) per byte. Bulk
// reads never go past the end of the current block, so the underlying
// reader is left exactly where the original byte-at-a-time code left it.
type rar5BitReader struct {
	r   byteReader
	v   int   // cache of bits read from r
	l   int   // number of bits (not cached) that can be read from r
	n   uint8 // number of unread bits in v
	buf []byte
	pos int // next unread byte in buf
	err error
}

func (r *rar5BitReader) unreadBits(n uint8) { r.n += n }

// ReadByte reads and returns a single byte. If no byte is available, returns an error.
func (r *rar5BitReader) ReadByte() (byte, error) {
	if r.n == 0 {
		if r.pos < len(r.buf) {
			c := r.buf[r.pos]
			r.pos++
			return c, nil
		}
		return r.r.ReadByte()
	}
	b, err := r.readBits(8)
	return byte(b), err
}

func (r *rar5BitReader) reset(br byteReader) {
	r.r = br
	r.buf = r.buf[:0]
	r.pos = 0
	r.err = nil
}

// setLimit sets the maximum bit count that can be read.
func (r *rar5BitReader) setLimit(n int) {
	r.l = n
	r.n = 0
}

// refill fetches more of the current block into buf.
func (r *rar5BitReader) refill() error {
	if r.err != nil {
		return r.err
	}
	want := (r.l + 7) / 8 // bytes left in the block
	if want > 1<<16 {
		want = 1 << 16
	}
	if cap(r.buf) < 1<<16 {
		r.buf = make([]byte, 0, 1<<16)
	}
	for i := 0; i < 100; i++ {
		n, err := r.r.Read(r.buf[:want])
		if n > 0 {
			r.buf, r.pos = r.buf[:n], 0
			r.err = err // returned once buf is used up
			if r.err == io.EOF {
				r.err = ErrDecoderOutOfData
			}
			return nil
		}
		if err != nil {
			if err == io.EOF {
				err = ErrDecoderOutOfData
			}
			return err
		}
	}
	return io.ErrNoProgress
}

// readBits returns n bits from the underlying byteReader.
// n must be less than integer size - 8.
func (r *rar5BitReader) readBits(n uint8) (int, error) {
	if n > r.n {
		if err := r.fill(n); err != nil {
			return 0, err
		}
	}
	r.n -= n
	return (r.v >> r.n) & ((1 << n) - 1), nil
}

// fill caches at least n bits, or returns io.EOF at the end of the block.
func (r *rar5BitReader) fill(n uint8) error {
	for n > r.n {
		if r.l == 0 {
			// reached bits limit
			return io.EOF
		}
		if r.pos == len(r.buf) {
			if err := r.refill(); err != nil {
				return err
			}
		}
		// Fast path: top the cache up with one 8-byte load.
		if r.l >= 64 && r.pos+8 <= len(r.buf) {
			k := (63 - r.n) >> 3 // whole bytes that fit
			x := binary.BigEndian.Uint64(r.buf[r.pos:])
			r.v = r.v<<(k*8) | int(x>>(64-uint(k)*8))
			r.pos += int(k)
			r.n += k * 8
			r.l -= int(k) * 8
			continue
		}
		// take as many bytes as fit (keeps fewer calls on the hot path)
		for r.n <= 56 && r.l > 0 && r.pos < len(r.buf) {
			r.v = r.v<<8 | int(r.buf[r.pos])
			r.pos++
			r.n += 8
			r.l -= 8
		}
		if r.l < 0 {
			// overshot, discard the extra bits
			bits := uint8(-r.l)
			r.l = 0
			r.v >>= bits
			r.n -= bits
		}
	}
	return nil
}

// rarBitReader wraps an io.ByteReader to perform various bit and byte
// reading utility functions used in RAR file processing.
type rarBitReader struct {
	r byteReader
	v int
	n uint8
}

func (r *rarBitReader) reset(br byteReader) {
	r.r = br
	r.n = 0
	r.v = 0
}

// readBits returns n bits from the underlying byteReader.
// n must be less than integer size - 8.
func (r *rarBitReader) readBits(n uint8) (int, error) {
	for n > r.n {
		b, err := r.r.ReadByte()
		if err != nil {
			return 0, err
		}
		r.v = r.v<<8 | int(b)
		r.n += 8
	}
	r.n -= n
	return (r.v >> r.n) & ((1 << n) - 1), nil
}

func (r *rarBitReader) unreadBits(n uint8) {
	r.n += n
}

// alignByte aligns the current bit reading input to the next byte boundary.
func (r *rarBitReader) alignByte() {
	r.n -= r.n % 8
}

// readUint32 reads a RAR V3 encoded uint32
func (r *rarBitReader) readUint32() (uint32, error) {
	n, err := r.readBits(2)
	if err != nil {
		return 0, err
	}
	if n != 1 {
		if bits.UintSize == 32 {
			if n == 3 {
				// 32bit platforms may not be able to read 32 bits as r.v
				// will need up to 7 extra bits for overflow from reading a byte.
				// Split it into two reads.
				n, err = r.readBits(16)
				if err != nil {
					return 0, err
				}
				m := uint32(n) << 16
				n, err = r.readBits(16)
				return m | uint32(n), err
			}
		}
		n, err = r.readBits(4 << uint(n))
		return uint32(n), err
	}
	n, err = r.readBits(4)
	if err != nil {
		return 0, err
	}
	if n == 0 {
		n, err = r.readBits(8)
		n |= -1 << 8
		return uint32(n), err
	}
	nlow, err := r.readBits(4)
	n = n<<4 | nlow
	return uint32(n), err
}

func (r *rarBitReader) ReadByte() (byte, error) {
	if r.n == 0 {
		return r.r.ReadByte()
	}
	b, err := r.readBits(8)
	return byte(b), err
}

func (r *rarBitReader) Read(p []byte) (int, error) {
	if r.n == 0 {
		return r.r.Read(p)
	}
	for i := range p {
		b, err := r.readBits(8)
		if err != nil {
			return i, err
		}
		p[i] = byte(b)
	}
	return len(p), nil
}

func newRarBitReader(r byteReader) *rarBitReader {
	return &rarBitReader{r: r}
}
