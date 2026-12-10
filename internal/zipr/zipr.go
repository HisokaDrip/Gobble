// Package zipr reads zip archives for Gobble. Unlike archive/zip it exposes
// where every entry lives in the file (local header offset and the byte
// region it owns) so the extractor can free each region once that entry has
// been written out, and it can read entries straight from a saved plan after
// the central directory itself has been freed.
package zipr

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	sigLocal    = 0x04034b50
	sigCentral  = 0x02014b50
	sigEnd      = 0x06054b50
	sigEnd64    = 0x06064b50
	sigEnd64Loc = 0x07064b50

	// Methods
	Store     = 0
	Deflate   = 8
	Deflate64 = 9
	BZip2     = 12
	LZMA      = 14
	Zstd      = 93
	XZ        = 95
	AES       = 99
)

var (
	ErrFormat      = errors.New("not a valid zip file")
	ErrSplit       = errors.New("split/spanned zip archives (.z01, .z02...) are not supported")
	ErrStrongCrypt = errors.New("this zip uses PKWARE strong encryption, which isn't supported")
)

// Entry is one file or folder in the archive. It carries everything needed to
// read it back later without the central directory.
type Entry struct {
	Index        int       `json:"i"`
	Name         string    `json:"n"`
	Method       uint16    `json:"m"` // actual compression method (unwrapped for AES)
	Flags        uint16    `json:"f"`
	CRC          uint32    `json:"c"`
	CSize        int64     `json:"cs"` // bytes stored in the archive (incl. encryption overhead)
	USize        int64     `json:"us"`
	HeaderOffset int64     `json:"o"`  // absolute offset of the local header
	RegionEnd    int64     `json:"re"` // end of the bytes this entry owns
	Modified     time.Time `json:"t"`
	IsDir        bool      `json:"d,omitempty"`
	IsLink       bool      `json:"l,omitempty"`
	Encrypted    bool      `json:"e,omitempty"`
	AESStrength  uint8     `json:"as,omitempty"` // 1,2,3 = 128,192,256 bit
	AESVersion   uint16    `json:"av,omitempty"` // 1 = AE-1 (has CRC), 2 = AE-2 (no CRC)
	ReadOnly     bool      `json:"ro,omitempty"`
	Hidden       bool      `json:"h,omitempty"`
}

// HasDataDescriptor reports whether the CRC/sizes were written after the data
// (relevant for the ZipCrypto check byte).
func (e *Entry) HasDataDescriptor() bool { return e.Flags&0x8 != 0 }

// Archive is the parsed central directory.
type Archive struct {
	Size    int64
	Entries []*Entry // in central directory order
	CDStart int64    // absolute offset where the central directory starts
	Comment string
}

// Read parses the central directory of a zip that is size bytes long.
func Read(r io.ReaderAt, size int64) (*Archive, error) {
	eocdPos, eocd, err := findEnd(r, size)
	if err != nil {
		return nil, err
	}
	diskNum := binary.LittleEndian.Uint16(eocd[4:])
	cdDisk := binary.LittleEndian.Uint16(eocd[6:])
	total := uint64(binary.LittleEndian.Uint16(eocd[10:]))
	cdSize := uint64(binary.LittleEndian.Uint32(eocd[12:]))
	cdOff := uint64(binary.LittleEndian.Uint32(eocd[16:]))
	clen := int(binary.LittleEndian.Uint16(eocd[20:]))
	comment := ""
	if 22+clen <= len(eocd) {
		comment = string(eocd[22 : 22+clen])
	}
	cdEnd := eocdPos // actual position where the CD ends

	// A zip64 end record (written whenever any entry needed zip64, even if the
	// classic fields didn't overflow) sits between the directory and the end
	// record; when present its values are authoritative.
	z, pos, err := readEnd64(r, eocdPos)
	switch {
	case err == nil:
		diskNum = uint16(binary.LittleEndian.Uint32(z[16:]))
		cdDisk = uint16(binary.LittleEndian.Uint32(z[20:]))
		total = binary.LittleEndian.Uint64(z[32:])
		cdSize = binary.LittleEndian.Uint64(z[40:])
		cdOff = binary.LittleEndian.Uint64(z[48:])
		cdEnd = pos
	case err != errNoEnd64:
		return nil, err
	}
	if diskNum != 0 || cdDisk != 0 {
		return nil, ErrSplit
	}
	if cdSize > uint64(cdEnd) {
		return nil, fmt.Errorf("%w: central directory size is larger than the file", ErrFormat)
	}
	cdStart := cdEnd - int64(cdSize)
	base := cdStart - int64(cdOff) // bytes prepended before the zip (e.g. a self-extractor stub)
	if base < 0 {
		return nil, fmt.Errorf("%w: central directory offset out of range", ErrFormat)
	}
	if total > uint64(cdSize)/46+1 {
		return nil, fmt.Errorf("%w: entry count doesn't fit the central directory", ErrFormat)
	}

	cd := make([]byte, cdSize)
	if _, err := r.ReadAt(cd, cdStart); err != nil {
		return nil, fmt.Errorf("reading central directory: %w", err)
	}
	a := &Archive{Size: size, CDStart: cdStart, Comment: comment}
	a.Entries = make([]*Entry, 0, total)
	b := cd
	for len(b) >= 46 && binary.LittleEndian.Uint32(b) == sigCentral {
		e, n, err := parseCentral(b)
		if err != nil {
			return nil, err
		}
		e.Index = len(a.Entries)
		e.HeaderOffset += base
		if e.HeaderOffset < 0 || e.HeaderOffset >= cdStart {
			return nil, fmt.Errorf("%w: entry %q points outside the archive", ErrFormat, e.Name)
		}
		a.Entries = append(a.Entries, e)
		b = b[n:]
	}
	if uint64(len(a.Entries)) != total && total != 0xFFFF {
		// Some writers get the count wrong; trust what we parsed but require a sane end.
		if len(b) != 0 {
			return nil, fmt.Errorf("%w: central directory is damaged", ErrFormat)
		}
	}
	a.assignRegions()
	return a, nil
}

// assignRegions gives each entry the span from its local header up to the
// next entry's header (or the central directory).
func (a *Archive) assignRegions() {
	idx := make([]*Entry, len(a.Entries))
	copy(idx, a.Entries)
	sort.SliceStable(idx, func(i, j int) bool { return idx[i].HeaderOffset < idx[j].HeaderOffset })
	for i, e := range idx {
		if i+1 < len(idx) {
			e.RegionEnd = idx[i+1].HeaderOffset
		} else {
			e.RegionEnd = a.CDStart
		}
	}
}

// Overlapping reports whether two entries share a local header or their data
// can't fit in the space before the next entry (a "zip bomb" trick, or a
// damaged file). Freeing regions is unsafe for such archives.
func (a *Archive) Overlapping() bool {
	for _, e := range a.Entries {
		if e.RegionEnd-e.HeaderOffset < 30+e.CSize {
			return true
		}
	}
	return false
}

var errNoEnd64 = errors.New("no zip64 end record")

func findEnd(r io.ReaderAt, size int64) (int64, []byte, error) {
	if size < 22 {
		return 0, nil, ErrFormat
	}
	n := int64(65535 + 22)
	if n > size {
		n = size
	}
	buf := make([]byte, n)
	if _, err := r.ReadAt(buf, size-n); err != nil && err != io.EOF {
		return 0, nil, err
	}
	for i := len(buf) - 22; i >= 0; i-- {
		if binary.LittleEndian.Uint32(buf[i:]) != sigEnd {
			continue
		}
		clen := int(binary.LittleEndian.Uint16(buf[i+20:]))
		if i+22+clen > len(buf) {
			continue
		}
		return size - n + int64(i), buf[i:], nil
	}
	return 0, nil, ErrFormat
}

func readEnd64(r io.ReaderAt, eocdPos int64) ([]byte, int64, error) {
	if eocdPos < 20 {
		return nil, 0, errNoEnd64
	}
	loc := make([]byte, 20)
	if _, err := r.ReadAt(loc, eocdPos-20); err != nil {
		return nil, 0, errNoEnd64
	}
	if binary.LittleEndian.Uint32(loc) != sigEnd64Loc {
		return nil, 0, errNoEnd64
	}
	if binary.LittleEndian.Uint32(loc[16:]) > 1 {
		return nil, 0, ErrSplit
	}
	recorded := int64(binary.LittleEndian.Uint64(loc[8:]))
	// The record normally sits right before the locator; fall back to the
	// recorded offset (they differ when data was prepended to the zip).
	for _, pos := range []int64{eocdPos - 20 - 56, recorded} {
		if pos < 0 {
			continue
		}
		z := make([]byte, 56)
		if _, err := r.ReadAt(z, pos); err != nil {
			continue
		}
		if binary.LittleEndian.Uint32(z) == sigEnd64 {
			return z, pos, nil
		}
	}
	return nil, 0, fmt.Errorf("%w: zip64 end record missing", ErrFormat)
}

func parseCentral(b []byte) (*Entry, int, error) {
	madeBy := binary.LittleEndian.Uint16(b[4:])
	flags := binary.LittleEndian.Uint16(b[8:])
	method := binary.LittleEndian.Uint16(b[10:])
	dosTime := binary.LittleEndian.Uint16(b[12:])
	dosDate := binary.LittleEndian.Uint16(b[14:])
	crc := binary.LittleEndian.Uint32(b[16:])
	csize := uint64(binary.LittleEndian.Uint32(b[20:]))
	usize := uint64(binary.LittleEndian.Uint32(b[24:]))
	nlen := int(binary.LittleEndian.Uint16(b[28:]))
	xlen := int(binary.LittleEndian.Uint16(b[30:]))
	clen := int(binary.LittleEndian.Uint16(b[32:]))
	disk := binary.LittleEndian.Uint16(b[34:])
	ext := binary.LittleEndian.Uint32(b[38:])
	off := uint64(binary.LittleEndian.Uint32(b[42:]))
	n := 46 + nlen + xlen + clen
	if n > len(b) {
		return nil, 0, fmt.Errorf("%w: truncated central directory entry", ErrFormat)
	}
	rawName := b[46 : 46+nlen]
	extra := b[46+nlen : 46+nlen+xlen]

	e := &Entry{Method: method, Flags: flags, CRC: crc}
	if flags&0x40 != 0 {
		return nil, 0, ErrStrongCrypt
	}
	e.Encrypted = flags&0x1 != 0

	var unicodeName string
	var mtime time.Time
	for len(extra) >= 4 {
		tag := binary.LittleEndian.Uint16(extra)
		size := int(binary.LittleEndian.Uint16(extra[2:]))
		if 4+size > len(extra) {
			break
		}
		d := extra[4 : 4+size]
		switch tag {
		case 0x0001: // zip64
			if usize == 0xFFFFFFFF && len(d) >= 8 {
				usize = binary.LittleEndian.Uint64(d)
				d = d[8:]
			}
			if csize == 0xFFFFFFFF && len(d) >= 8 {
				csize = binary.LittleEndian.Uint64(d)
				d = d[8:]
			}
			if off == 0xFFFFFFFF && len(d) >= 8 {
				off = binary.LittleEndian.Uint64(d)
				d = d[8:]
			}
			if disk == 0xFFFF && len(d) >= 4 {
				disk = uint16(binary.LittleEndian.Uint32(d))
			}
		case 0x000a: // NTFS times
			if len(d) >= 4 {
				t := d[4:]
				for len(t) >= 4 {
					attr := binary.LittleEndian.Uint16(t)
					asz := int(binary.LittleEndian.Uint16(t[2:]))
					if 4+asz > len(t) {
						break
					}
					if attr == 1 && asz >= 8 {
						ft := int64(binary.LittleEndian.Uint64(t[4:]))
						mtime = time.Unix(0, (ft-116444736000000000)*100)
					}
					t = t[4+asz:]
				}
			}
		case 0x5455: // extended timestamp
			if len(d) >= 5 && d[0]&1 != 0 && mtime.IsZero() {
				mtime = time.Unix(int64(int32(binary.LittleEndian.Uint32(d[1:]))), 0)
			}
		case 0x7075: // Info-ZIP Unicode path
			if len(d) >= 5 && d[0] == 1 && binary.LittleEndian.Uint32(d[1:]) == crc32.ChecksumIEEE(rawName) {
				unicodeName = string(d[5:])
			}
		case 0x9901: // WinZip AES
			if len(d) >= 7 {
				e.AESVersion = binary.LittleEndian.Uint16(d)
				e.AESStrength = d[4]
				if method == AES {
					e.Method = binary.LittleEndian.Uint16(d[5:])
				}
			}
		}
		extra = extra[4+size:]
	}
	if disk != 0 {
		return nil, 0, ErrSplit
	}
	if method == AES && e.AESStrength == 0 {
		return nil, 0, fmt.Errorf("%w: AES entry without its AES header", ErrFormat)
	}

	switch {
	case unicodeName != "":
		e.Name = unicodeName
	case flags&0x800 != 0 || utf8.Valid(rawName):
		e.Name = string(rawName)
	default:
		e.Name = decodeCP437(rawName)
	}
	e.CSize = int64(csize)
	e.USize = int64(usize)
	e.HeaderOffset = int64(off)
	if e.CSize < 0 || e.USize < 0 || e.HeaderOffset < 0 {
		return nil, 0, fmt.Errorf("%w: sizes out of range", ErrFormat)
	}
	if mtime.IsZero() {
		mtime = dosToTime(dosDate, dosTime)
	}
	e.Modified = mtime

	host := madeBy >> 8
	unixMode := ext >> 16
	e.IsDir = strings.HasSuffix(e.Name, "/") || strings.HasSuffix(e.Name, `\`)
	switch host {
	case 3, 19: // Unix, OS X
		switch unixMode & 0xF000 {
		case 0x4000:
			e.IsDir = true
		case 0xA000:
			e.IsLink = true
		}
		e.ReadOnly = unixMode != 0 && unixMode&0o222 == 0
	default: // DOS/NTFS/VFAT attributes in the low byte
		if ext&0x10 != 0 {
			e.IsDir = true
		}
		e.ReadOnly = ext&0x01 != 0
		e.Hidden = ext&0x02 != 0
	}
	return e, n, nil
}

func dosToTime(d, t uint16) time.Time {
	if d == 0 {
		return time.Time{}
	}
	return time.Date(int(d>>9)+1980, time.Month(d>>5&0xf), int(d&0x1f),
		int(t>>11), int(t>>5&0x3f), int(t&0x1f)*2, 0, time.Local)
}

// LocalDataOffset reads an entry's local header and returns where its data
// begins.
func LocalDataOffset(r io.ReaderAt, e *Entry) (int64, error) {
	var h [30]byte
	if _, err := r.ReadAt(h[:], e.HeaderOffset); err != nil {
		return 0, fmt.Errorf("reading header of %q: %w", e.Name, err)
	}
	if binary.LittleEndian.Uint32(h[:]) != sigLocal {
		return 0, fmt.Errorf("%w: header of %q is missing or damaged", ErrFormat, e.Name)
	}
	n := int64(binary.LittleEndian.Uint16(h[26:]))
	m := int64(binary.LittleEndian.Uint16(h[28:]))
	off := e.HeaderOffset + 30 + n + m
	if e.RegionEnd > 0 && off+e.CSize > e.RegionEnd {
		return 0, fmt.Errorf("%w: data of %q overlaps the next file", ErrFormat, e.Name)
	}
	return off, nil
}

// cp437 maps bytes 0x80-0xFF of IBM code page 437 (the zip default for names
// without the UTF-8 flag).
var cp437 = []rune("ÇüéâäàåçêëèïîìÄÅÉæÆôöòûùÿÖÜ¢£¥₧ƒáíóúñÑªº¿⌐¬½¼¡«»░▒▓│┤╡╢╖╕╣║╗╝╜╛┐└┴┬├─┼╞╟╚╔╩╦╠═╬╧╨╤╥╙╘╒╓╫╪┘┌█▄▌▐▀αßΓπΣσµτΦΘΩδ∞φε∩≡±≥≤⌠⌡÷≈°∙·√ⁿ²■ ")

func decodeCP437(b []byte) string {
	var sb strings.Builder
	for _, c := range b {
		if c < 0x80 {
			sb.WriteByte(c)
		} else {
			sb.WriteRune(cp437[c-0x80])
		}
	}
	return sb.String()
}
