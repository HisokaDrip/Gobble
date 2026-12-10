package zipr

import (
	"bufio"
	"bytes"
	"compress/bzip2"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"io"

	"github.com/HisokaDrip/Gobble/internal/deflate64"
	"github.com/klauspost/compress/flate"
	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"
	"github.com/ulikunitz/xz/lzma"
)

var (
	ErrChecksum       = errors.New("checksum mismatch: the archive is damaged")
	ErrPassword       = errors.New("wrong password")
	ErrNeedPassword   = errors.New("this archive is password protected")
	ErrUnsupported    = errors.New("unsupported compression method")
	ErrSizeMismatch   = errors.New("file size doesn't match the archive: the archive is damaged")
	ErrAuthentication = errors.New("AES authentication failed: wrong password or damaged archive")
)

// MethodName names a compression method for messages.
func MethodName(m uint16) string {
	switch m {
	case Store:
		return "Store"
	case Deflate:
		return "Deflate"
	case Deflate64:
		return "Deflate64"
	case BZip2:
		return "BZip2"
	case LZMA:
		return "LZMA"
	case Zstd:
		return "Zstandard"
	case XZ:
		return "XZ"
	case 98:
		return "PPMd"
	}
	return fmt.Sprintf("method %d", m)
}

// Supported reports whether Gobble can decompress the method.
func Supported(m uint16) bool {
	switch m {
	case Store, Deflate, Deflate64, BZip2, LZMA, Zstd, XZ:
		return true
	}
	return false
}

// Counter is told how many raw archive bytes have been consumed so far.
type Counter interface{ Consumed(n int64) }

// Open returns a reader that yields the entry's contents and, at EOF,
// verifies the CRC/size (and the AES authentication code). Reading stops
// with an error if anything doesn't match. dataOffset comes from
// LocalDataOffset. If counter is non-nil it is updated as raw bytes are read.
func Open(r io.ReaderAt, e *Entry, dataOffset int64, password string, counter Counter) (io.ReadCloser, error) {
	if e.IsDir {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	var raw io.Reader = &countingSection{r: io.NewSectionReader(r, dataOffset, e.CSize), c: counter}
	payload := e.CSize
	var mac *aesMAC

	if e.Encrypted {
		if password == "" {
			return nil, ErrNeedPassword
		}
		if e.AESStrength != 0 {
			var err error
			raw, mac, payload, err = aesReader(raw, e, password)
			if err != nil {
				return nil, err
			}
		} else {
			var err error
			raw, err = zipCryptoReader(raw, e, password)
			if err != nil {
				return nil, err
			}
			payload -= 12
		}
	}

	br := bufio.NewReaderSize(io.LimitReader(raw, payload), 256<<10)
	var dec io.Reader
	var closer func()
	switch e.Method {
	case Store:
		dec = br
	case Deflate:
		fr := flate.NewReader(br)
		dec, closer = fr, func() { fr.Close() }
	case Deflate64:
		fr := deflate64.NewReader(br)
		dec, closer = fr, func() { fr.Close() }
	case BZip2:
		dec = bzip2.NewReader(br)
	case LZMA:
		lr, err := zipLZMA(br, e)
		if err != nil {
			return nil, err
		}
		dec = lr
	case Zstd:
		zr, err := zstd.NewReader(br, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(1<<31))
		if err != nil {
			return nil, err
		}
		dec, closer = zr, zr.Close
	case XZ:
		xr, err := xz.NewReader(br)
		if err != nil {
			return nil, err
		}
		dec = xr
	default:
		return nil, fmt.Errorf("%w (%s) for %q", ErrUnsupported, MethodName(e.Method), e.Name)
	}
	checkCRC := !(e.AESStrength != 0 && e.AESVersion == 2)
	return &verifier{r: dec, e: e, crc: crc32.NewIEEE(), checkCRC: checkCRC, mac: mac, closer: closer}, nil
}

type countingSection struct {
	r *io.SectionReader
	c Counter
	n int64
}

func (s *countingSection) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if n > 0 && s.c != nil {
		s.n += int64(n)
		s.c.Consumed(s.n)
	}
	return n, err
}

type verifier struct {
	r        io.Reader
	e        *Entry
	crc      hash.Hash32
	checkCRC bool
	mac      *aesMAC
	n        int64
	done     bool
	err      error
	closer   func()
}

func (v *verifier) Read(p []byte) (int, error) {
	if v.err != nil {
		return 0, v.err
	}
	if v.done {
		return 0, io.EOF
	}
	// Never produce more than the declared size.
	if rem := v.e.USize - v.n; int64(len(p)) > rem+1 {
		p = p[:rem+1]
	}
	n, err := v.r.Read(p)
	if n > 0 {
		v.n += int64(n)
		v.crc.Write(p[:n])
		if v.n > v.e.USize {
			v.err = ErrSizeMismatch
			return n, v.err
		}
	}
	if err == io.EOF {
		if v.n != v.e.USize {
			v.err = ErrSizeMismatch
			return n, v.err
		}
		if v.checkCRC && v.crc.Sum32() != v.e.CRC {
			v.err = ErrChecksum
			return n, v.err
		}
		if v.mac != nil {
			if err := v.mac.verify(); err != nil {
				v.err = err
				return n, err
			}
		}
		v.done = true
		return n, io.EOF
	}
	if err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			err = fmt.Errorf("%w (%v)", ErrChecksum, err)
		}
		v.err = err
	}
	return n, err
}

func (v *verifier) Close() error {
	if v.closer != nil {
		v.closer()
		v.closer = nil
	}
	return nil
}

// --- LZMA (method 14) -------------------------------------------------------

func zipLZMA(r io.Reader, e *Entry) (io.Reader, error) {
	// 2 bytes SDK version, 2 bytes properties size, then the properties.
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, fmt.Errorf("%w: LZMA header", ErrChecksum)
	}
	psize := int(binary.LittleEndian.Uint16(hdr[2:]))
	if psize != 5 {
		return nil, fmt.Errorf("%w: LZMA properties size %d", ErrUnsupported, psize)
	}
	props := make([]byte, 5)
	if _, err := io.ReadFull(r, props); err != nil {
		return nil, fmt.Errorf("%w: LZMA header", ErrChecksum)
	}
	// Rebuild a classic .lzma header: props + 8-byte uncompressed size.
	classic := make([]byte, 13)
	copy(classic, props)
	if e.Flags&0x2 != 0 { // end-of-stream marker present: size unknown
		binary.LittleEndian.PutUint64(classic[5:], ^uint64(0))
	} else {
		binary.LittleEndian.PutUint64(classic[5:], uint64(e.USize))
	}
	cfg := lzma.ReaderConfig{DictCap: lzma.MinDictCap}
	return cfg.NewReader(io.MultiReader(bytes.NewReader(classic), r))
}

// --- ZipCrypto ("traditional PKWARE encryption") ---------------------------

type zipCrypto struct{ k0, k1, k2 uint32 }

func newZipCrypto(pw []byte) *zipCrypto {
	z := &zipCrypto{0x12345678, 0x23456789, 0x34567890}
	for _, b := range pw {
		z.update(b)
	}
	return z
}

func (z *zipCrypto) update(b byte) {
	z.k0 = crc32.IEEETable[byte(z.k0)^b] ^ (z.k0 >> 8)
	z.k1 = (z.k1+(z.k0&0xff))*134775813 + 1
	z.k2 = crc32.IEEETable[byte(z.k2)^byte(z.k1>>24)] ^ (z.k2 >> 8)
}

func (z *zipCrypto) decryptByte(c byte) byte {
	t := uint16(z.k2) | 2
	p := c ^ byte((uint32(t)*uint32(t^1))>>8)
	z.update(p)
	return p
}

type zipCryptoStream struct {
	r io.Reader
	z *zipCrypto
}

func (s *zipCryptoStream) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	for i := 0; i < n; i++ {
		p[i] = s.z.decryptByte(p[i])
	}
	return n, err
}

func zipCryptoReader(r io.Reader, e *Entry, password string) (io.Reader, error) {
	z := newZipCrypto([]byte(password))
	var hdr [12]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, fmt.Errorf("%w: encryption header", ErrChecksum)
	}
	for i := range hdr {
		hdr[i] = z.decryptByte(hdr[i])
	}
	check := byte(e.CRC >> 24)
	if e.HasDataDescriptor() {
		// With a data descriptor the check byte is the high byte of the DOS time.
		check = dosTimeHigh(e)
		if hdr[11] != check && hdr[11] != byte(e.CRC>>24) {
			return nil, ErrPassword
		}
	} else if hdr[11] != check {
		return nil, ErrPassword
	}
	return &zipCryptoStream{r: r, z: z}, nil
}

func dosTimeHigh(e *Entry) byte {
	t := e.Modified
	if t.IsZero() {
		return 0
	}
	t = t.Local()
	v := uint16(t.Hour()<<11 | t.Minute()<<5 | t.Second()>>1)
	return byte(v >> 8)
}

// --- WinZip AES (AE-1 / AE-2) ------------------------------------------------

type aesMAC struct {
	h    hash.Hash
	tail *tailReader
}

func (m *aesMAC) verify() error {
	if subtle.ConstantTimeCompare(m.h.Sum(nil)[:10], m.tail.tail()) != 1 {
		return ErrAuthentication
	}
	return nil
}

// tailReader passes through everything except the last n bytes, which it
// holds back (the AES authentication code at the end of the data).
type tailReader struct {
	r          io.Reader
	n          int
	buf        []byte
	start, end int
	eof        bool
}

func (t *tailReader) Read(p []byte) (int, error) {
	if t.buf == nil {
		t.buf = make([]byte, 256<<10)
	}
	for !t.eof && t.end-t.start <= t.n {
		if t.start > 0 {
			copy(t.buf, t.buf[t.start:t.end])
			t.end -= t.start
			t.start = 0
		}
		k, err := t.r.Read(t.buf[t.end:])
		t.end += k
		if err == io.EOF {
			t.eof = true
		} else if err != nil {
			return 0, err
		}
	}
	avail := t.end - t.start - t.n
	if avail <= 0 {
		if t.eof {
			return 0, io.EOF
		}
		return 0, nil
	}
	n := copy(p, t.buf[t.start:t.start+avail])
	t.start += n
	return n, nil
}

func (t *tailReader) tail() []byte {
	if t.end-t.start < t.n {
		return make([]byte, t.n)
	}
	return t.buf[t.end-t.n : t.end]
}

// ctrLE is AES-CTR with WinZip's little-endian counter starting at 1.
type ctrLE struct {
	b       cipher.Block
	counter [16]byte
	ks      [16]byte
	pos     int
}

func (c *ctrLE) XORKeyStream(dst, src []byte) {
	for i := range src {
		if c.pos == 16 {
			for j := 0; j < 16; j++ {
				c.counter[j]++
				if c.counter[j] != 0 {
					break
				}
			}
			c.b.Encrypt(c.ks[:], c.counter[:])
			c.pos = 0
		}
		dst[i] = src[i] ^ c.ks[c.pos]
		c.pos++
	}
}

func aesReader(r io.Reader, e *Entry, password string) (io.Reader, *aesMAC, int64, error) {
	keyLen := map[uint8]int{1: 16, 2: 24, 3: 32}[e.AESStrength]
	if keyLen == 0 {
		return nil, nil, 0, fmt.Errorf("%w: AES strength %d", ErrUnsupported, e.AESStrength)
	}
	saltLen := keyLen / 2
	overhead := int64(saltLen + 2 + 10)
	if e.CSize < overhead {
		return nil, nil, 0, fmt.Errorf("%w: AES data too short", ErrChecksum)
	}
	head := make([]byte, saltLen+2)
	if _, err := io.ReadFull(r, head); err != nil {
		return nil, nil, 0, fmt.Errorf("%w: AES header", ErrChecksum)
	}
	salt, verify := head[:saltLen], head[saltLen:]
	dk, err := pbkdf2.Key(sha1.New, password, salt, 1000, 2*keyLen+2)
	if err != nil {
		return nil, nil, 0, err
	}
	if subtle.ConstantTimeCompare(dk[2*keyLen:], verify) != 1 {
		return nil, nil, 0, ErrPassword
	}
	block, err := aes.NewCipher(dk[:keyLen])
	if err != nil {
		return nil, nil, 0, err
	}
	payload := e.CSize - overhead
	tr := &tailReader{r: io.LimitReader(r, payload+10), n: 10}
	mac := &aesMAC{h: hmac.New(sha1.New, dk[keyLen:2*keyLen]), tail: tr}
	ctr := &ctrLE{b: block, pos: 16}
	return &aesStream{r: tr, mac: mac.h, ctr: ctr}, mac, payload, nil
}

type aesStream struct {
	r   io.Reader
	mac hash.Hash
	ctr *ctrLE
}

func (s *aesStream) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if n > 0 {
		s.mac.Write(p[:n])
		s.ctr.XORKeyStream(p[:n], p[:n])
	}
	return n, err
}
