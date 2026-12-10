package deflate64

import (
	"bytes"
	"io"
	"math/rand"
	"testing"
)

// bitWriter writes a DEFLATE bit stream (LSB-first, Huffman codes MSB-first).
type bitWriter struct {
	buf  bytes.Buffer
	acc  uint64
	nacc uint
}

func (w *bitWriter) bits(v uint64, n uint) { // extra bits, LSB first
	w.acc |= v << w.nacc
	w.nacc += n
	for w.nacc >= 8 {
		w.buf.WriteByte(byte(w.acc))
		w.acc >>= 8
		w.nacc -= 8
	}
}

func (w *bitWriter) code(c uint64, n uint) { // Huffman code, MSB first
	var r uint64
	for i := uint(0); i < n; i++ {
		r = r<<1 | (c>>i)&1
	}
	w.bits(r, n)
}

func (w *bitWriter) flush() []byte {
	if w.nacc > 0 {
		w.buf.WriteByte(byte(w.acc))
	}
	return w.buf.Bytes()
}

// fixed Huffman literal/length symbol
func (w *bitWriter) sym(v int) {
	switch {
	case v < 144:
		w.code(uint64(0x30+v), 8)
	case v < 256:
		w.code(uint64(0x190+v-144), 9)
	case v < 280:
		w.code(uint64(v-256), 7)
	default:
		w.code(uint64(0xC0+v-280), 8)
	}
}

// TestDeflate64Features hand-encodes a fixed-Huffman block that uses the two
// things plain DEFLATE cannot express: a distance beyond 32 KiB (code 30) and
// a long match via length code 285 with 16 extra bits.
func TestDeflate64Features(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	lits := make([]byte, 40000)
	rng.Read(lits)

	var w bitWriter
	w.bits(1, 1) // BFINAL
	w.bits(1, 2) // BTYPE=01 fixed Huffman
	for _, b := range lits {
		w.sym(int(b))
	}
	// length 1000: code 285 = base 3 + 16 extra bits (997)
	w.sym(285)
	w.bits(997, 16)
	// distance 33000: code 30 = base 32769 + 14 extra bits (231)
	w.code(30, 5)
	w.bits(231, 14)
	// now history = 41000; add 9000 more literals -> 50000, then distance 49200
	more := make([]byte, 9000)
	rng.Read(more)
	for _, b := range more {
		w.sym(int(b))
	}
	// length 65538 (the maximum), distance 49200: code 31 = base 49153 + 47
	w.sym(285)
	w.bits(65535, 16)
	w.code(31, 5)
	w.bits(47, 14)
	w.sym(256)
	stream := w.flush()

	want := append([]byte{}, lits...)
	copyMatch := func(length, dist int) {
		start := len(want) - dist
		for i := 0; i < length; i++ {
			want = append(want, want[start+i])
		}
	}
	copyMatch(1000, 33000)
	want = append(want, more...)
	copyMatch(65538, 49200)

	got, err := io.ReadAll(NewReader(bytes.NewReader(stream)))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("mismatch: got %d bytes, want %d", len(got), len(want))
	}
}

// Plain DEFLATE streams that stay within the shared subset decode identically.
func TestDeflate64PlainSubset(t *testing.T) {
	var w bitWriter
	w.bits(1, 1)
	w.bits(1, 2)
	for _, b := range []byte("hello hello hello") {
		w.sym(int(b))
	}
	w.sym(256)
	got, err := io.ReadAll(NewReader(bytes.NewReader(w.flush())))
	if err != nil || string(got) != "hello hello hello" {
		t.Fatalf("got %q, %v", got, err)
	}
}
