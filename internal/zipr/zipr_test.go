package zipr

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func openFixture(t *testing.T, name string) (*os.File, *Archive) {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	st, _ := f.Stat()
	a, err := Read(f, st.Size())
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return f, a
}

func readAll(t *testing.T, f *os.File, e *Entry, pw string) ([]byte, error) {
	t.Helper()
	off, err := LocalDataOffset(f, e)
	if err != nil {
		return nil, err
	}
	rc, err := Open(f, e, off, pw, nil)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

// Every unencrypted fixture must decode to exactly what Go's archive/zip reads.
func TestMethodsMatchStdlib(t *testing.T) {
	for _, name := range []string{"store.zip", "deflate.zip", "bzip2.zip", "lzma.zip", "zip64.zip", "prefixed.zip"} {
		t.Run(name, func(t *testing.T) {
			f, a := openFixture(t, name)
			ref, err := zip.OpenReader(filepath.Join("testdata", name))
			if err != nil {
				t.Fatal(err)
			}
			defer ref.Close()
			if len(ref.File) != len(a.Entries) {
				t.Fatalf("entries: got %d want %d", len(a.Entries), len(ref.File))
			}
			if a.Overlapping() {
				t.Fatal("fixture reported as overlapping")
			}
			for i, rf := range ref.File {
				e := a.Entries[i]
				if e.Name != rf.Name || e.USize != int64(rf.UncompressedSize64) || e.CRC != rf.CRC32 {
					t.Fatalf("entry %d: %+v vs %s", i, e, rf.Name)
				}
				if e.IsDir {
					continue
				}
				got, err := readAll(t, f, e, "")
				if err != nil {
					if name == "lzma.zip" || name == "bzip2.zip" {
						// stdlib can't read these; compare sizes only below
					}
					t.Fatalf("%s: %v", e.Name, err)
				}
				if rf.Method == zip.Store || rf.Method == zip.Deflate {
					rc, _ := rf.Open()
					want, _ := io.ReadAll(rc)
					rc.Close()
					if !bytes.Equal(got, want) {
						t.Fatalf("%s: content differs", e.Name)
					}
				} else if int64(len(got)) != e.USize {
					t.Fatalf("%s: size %d want %d", e.Name, len(got), e.USize)
				}
			}
		})
	}
}

func TestUnicodeNames(t *testing.T) {
	_, a := openFixture(t, "deflate.zip")
	found := false
	for _, e := range a.Entries {
		if strings.Contains(e.Name, "café ☕") {
			found = true
		}
	}
	if !found {
		t.Fatal("unicode name not decoded")
	}
}

func TestAES(t *testing.T) {
	f, a := openFixture(t, "aes256.zip")
	for _, e := range a.Entries {
		if !e.Encrypted || e.AESStrength != 3 {
			t.Fatalf("%s not AES-256: %+v", e.Name, e)
		}
		got, err := readAll(t, f, e, "goat")
		if err != nil {
			t.Fatalf("%s: %v", e.Name, err)
		}
		if int64(len(got)) != e.USize {
			t.Fatalf("%s: %d bytes", e.Name, len(got))
		}
		if e.Name == "readme.txt" && !bytes.HasPrefix(got, []byte("Gobble eats")) {
			t.Fatalf("bad plaintext %q", got[:20])
		}
	}
	e := a.Entries[0]
	if _, err := readAll(t, f, e, "sheep"); !errors.Is(err, ErrPassword) {
		t.Fatalf("wrong password: got %v", err)
	}
	if _, err := readAll(t, f, e, ""); !errors.Is(err, ErrNeedPassword) {
		t.Fatalf("no password: got %v", err)
	}
}

func TestZipCrypto(t *testing.T) {
	f, a := openFixture(t, "zipcrypto.zip")
	if len(a.Entries) != 2 {
		t.Fatalf("entries %d", len(a.Entries))
	}
	for _, e := range a.Entries {
		got, err := readAll(t, f, e, "goat")
		if err != nil {
			t.Fatalf("%s (descriptor=%v): %v", e.Name, e.HasDataDescriptor(), err)
		}
		if int64(len(got)) != e.USize {
			t.Fatalf("%s size", e.Name)
		}
	}
	if _, err := readAll(t, f, a.Entries[0], "sheep"); err == nil {
		t.Fatal("wrong password accepted")
	}
}

// Flipping a byte in the compressed data must be caught by the CRC check.
func TestCorruptionDetected(t *testing.T) {
	src, _ := os.ReadFile(filepath.Join("testdata", "store.zip"))
	f, a := openFixture(t, "store.zip")
	var e *Entry
	for _, x := range a.Entries {
		if x.Name == "data/noise.bin" {
			e = x
		}
	}
	off, _ := LocalDataOffset(f, e)
	bad := append([]byte{}, src...)
	bad[off+5000] ^= 0xFF
	r := bytes.NewReader(bad)
	rc, err := Open(r, e, off, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(rc); !errors.Is(err, ErrChecksum) {
		t.Fatalf("corruption not detected: %v", err)
	}
}

func TestRegionsCoverArchive(t *testing.T) {
	_, a := openFixture(t, "prefixed.zip")
	for _, e := range a.Entries {
		if e.RegionEnd <= e.HeaderOffset || e.RegionEnd > a.CDStart {
			t.Fatalf("bad region for %s: %d..%d (cd %d)", e.Name, e.HeaderOffset, e.RegionEnd, a.CDStart)
		}
	}
	if a.Entries[0].HeaderOffset != 1002 {
		t.Fatalf("prefix not accounted for: first header at %d", a.Entries[0].HeaderOffset)
	}
}

func TestDuplicateHeaderIsOverlapping(t *testing.T) {
	a := &Archive{CDStart: 1000, Entries: []*Entry{
		{Name: "a", HeaderOffset: 0, CSize: 100},
		{Name: "b", HeaderOffset: 0, CSize: 100},
	}}
	a.assignRegions()
	if !a.Overlapping() {
		t.Fatal("two entries sharing one header must be flagged")
	}
}
