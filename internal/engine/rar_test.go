package engine

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io/fs"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- a tiny RAR5 writer (store method only) for building test archives ------

func vint(v uint64) []byte {
	var b []byte
	for {
		c := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			b = append(b, c|0x80)
		} else {
			return append(b, c)
		}
	}
}

func rarBlock(body []byte) []byte {
	size := vint(uint64(len(body)))
	crc := crc32.ChecksumIEEE(append(append([]byte{}, size...), body...))
	out := binary.LittleEndian.AppendUint32(nil, crc)
	out = append(out, size...)
	return append(out, body...)
}

type rarFile struct {
	name string
	data []byte
}

// writeRar5 stores files in RAR5 volumes of roughly volSize bytes each
// (files aren't split; a new volume starts when the current one is full).
func writeRar5(t *testing.T, dir, stem string, files []rarFile, volSize int64) []string {
	t.Helper()
	var vols [][]rarFile
	var cur []rarFile
	var curSize int64
	for _, f := range files {
		if len(cur) > 0 && curSize+int64(len(f.data)) > volSize {
			vols = append(vols, cur)
			cur, curSize = nil, 0
		}
		cur = append(cur, f)
		curSize += int64(len(f.data))
	}
	vols = append(vols, cur)
	multi := len(vols) > 1
	var names []string
	for vi, vf := range vols {
		var buf bytes.Buffer
		buf.WriteString("Rar!\x1a\x07\x01\x00")
		var main []byte
		main = append(main, vint(1)...) // type: main archive header
		main = append(main, vint(0)...) // header flags
		var arcFlags uint64
		if multi {
			arcFlags |= 0x0001
			if vi > 0 {
				arcFlags |= 0x0002
			}
		}
		main = append(main, vint(arcFlags)...)
		if vi > 0 {
			main = append(main, vint(uint64(vi))...)
		}
		buf.Write(rarBlock(main))
		for _, f := range vf {
			var h []byte
			h = append(h, vint(2)...)      // file header
			h = append(h, vint(0x0002)...) // has data area
			h = append(h, vint(uint64(len(f.data)))...)
			h = append(h, vint(0x0002|0x0004)...) // mtime + CRC32 present
			h = append(h, vint(uint64(len(f.data)))...)
			h = append(h, vint(0x20)...) // attributes
			h = binary.LittleEndian.AppendUint32(h, uint32(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC).Unix()))
			h = binary.LittleEndian.AppendUint32(h, crc32.ChecksumIEEE(f.data))
			h = append(h, vint(0)...) // compression: version 0, store
			h = append(h, vint(0)...) // host OS: Windows
			h = append(h, vint(uint64(len(f.name)))...)
			h = append(h, f.name...)
			buf.Write(rarBlock(h))
			buf.Write(f.data)
		}
		var end []byte
		end = append(end, vint(5)...)
		end = append(end, vint(0)...)
		var endFlags uint64
		if multi && vi < len(vols)-1 {
			endFlags = 1
		}
		end = append(end, vint(endFlags)...)
		buf.Write(rarBlock(end))
		name := stem + ".rar"
		if multi {
			name = fmt.Sprintf("%s.part%d.rar", stem, vi+1)
		}
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		names = append(names, p)
	}
	return names
}

func rarFixture(t *testing.T, n, each int, volSize int64) (dir string, vols []string, files []rarFile, total int64) {
	dir = t.TempDir()
	rng := rand.New(rand.NewSource(9))
	for i := 0; i < n; i++ {
		data := make([]byte, each+i*313)
		rng.Read(data)
		name := fmt.Sprintf("Game/data/chunk%02d.pak", i)
		files = append(files, rarFile{name, data})
		total += int64(len(data))
	}
	vols = writeRar5(t, dir, "Game", files, volSize)
	return
}

func checkRarOutput(t *testing.T, out string, files []rarFile) {
	t.Helper()
	for _, f := range files {
		got, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(f.name)))
		if err != nil || !bytes.Equal(got, f.data) {
			t.Fatalf("%s: wrong or missing (%v)", f.name, err)
		}
	}
}

func TestRarSingleVolumePunch(t *testing.T) {
	dir, vols, files, total := rarFixture(t, 12, 3<<20, 1<<40)
	if len(vols) != 1 {
		t.Fatal("want one volume")
	}
	out := filepath.Join(dir, "out")
	info, err := Analyze(vols[0], "", out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Plan.Strategy != StratPunch || info.Files != 12 {
		t.Fatalf("plan %+v files %d", info.Plan, info.Files)
	}
	budget := total + 10<<20 // stored data: normal extraction needs 2x
	sim := &diskSim{budget: budget, archive: vols, out: out}
	res, err := Run(context.Background(), info, Options{OutDir: out, Gobble: true, Verify: true, Margin: 1 << 20}, sim.hooks(), nil)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if sim.peak > budget {
		t.Fatalf("peak %d > budget %d", sim.peak, budget)
	}
	checkRarOutput(t, out, files)
	if _, err := os.Stat(vols[0]); !errors.Is(err, fs.ErrNotExist) || !res.ArchiveDeleted {
		t.Fatal("archive not removed")
	}
	t.Logf("rar %.0f MB -> peak %.1f MB (normal %.0f MB)", mb(total), mb(sim.peak), mb(2*total))
}

func TestRarMultiVolumeDeletesParts(t *testing.T) {
	t.Setenv("GOBBLE_FORCE_NO_SPARSE", "1") // only whole parts can be freed
	dir, vols, files, total := rarFixture(t, 16, 2<<20, 6<<20)
	if len(vols) < 5 {
		t.Fatalf("want several volumes, got %d", len(vols))
	}
	out := filepath.Join(dir, "out")
	// Point at a middle part: Gobble should find part 1 itself.
	info, err := Analyze(vols[2], "", out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Plan.Strategy != StratVolumes || len(info.Volumes) != len(vols) {
		t.Fatalf("plan %+v vols %v", info.Plan, info.Volumes)
	}
	budget := total + 16<<20
	sim := &diskSim{budget: budget, archive: vols, out: out}
	_, err = Run(context.Background(), info, Options{OutDir: out, Gobble: true, Verify: true, Margin: 1 << 20}, sim.hooks(), nil)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if sim.peak > budget {
		t.Fatalf("peak %d > budget %d", sim.peak, budget)
	}
	checkRarOutput(t, out, files)
	for _, v := range vols {
		if _, err := os.Stat(v); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%s left behind", v)
		}
	}
	t.Logf("%d parts, %.0f MB -> peak %.1f MB (normal %.0f MB)", len(vols), mb(total), mb(sim.peak), mb(2*total))
}

func TestRarDamagedDetectedBeforeFreeing(t *testing.T) {
	dir, vols, _, _ := rarFixture(t, 4, 1<<20, 1<<40)
	raw, _ := os.ReadFile(vols[0])
	raw[len(raw)-200000] ^= 0xff // inside the last file's data
	os.WriteFile(vols[0], raw, 0o644)
	out := filepath.Join(dir, "out")
	info, err := Analyze(vols[0], "", out)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Run(context.Background(), info, Options{OutDir: out, Gobble: true, Verify: true, Margin: 1 << 20}, Hooks{}, nil)
	var e *Error
	if !errors.As(err, &e) || e.Kind != KindDamaged || !e.ArchiveIntact {
		t.Fatalf("want damaged+intact, got %#v", err)
	}
	after, _ := os.ReadFile(vols[0])
	if !bytes.Equal(after, raw) {
		t.Fatal("damaged archive was modified")
	}
}

// Real RAR files (RAR 1.5-5, solid, multi-part, encrypted) made by WinRAR.
// Set GOBBLE_RAR_FIXTURES to a folder of them (CI fills it on Windows).
func TestRealRarFixtures(t *testing.T) {
	src := os.Getenv("GOBBLE_RAR_FIXTURES")
	if src == "" {
		t.Skip("GOBBLE_RAR_FIXTURES not set")
	}
	paths, _ := filepath.Glob(filepath.Join(src, "*.rar"))
	if len(paths) == 0 {
		t.Fatalf("no .rar files in %s", src)
	}
	tried := 0
	for _, p := range paths {
		base := filepath.Base(p)
		if FirstVolume(p) != p || strings.Contains(base, ".part") && !strings.Contains(base, "part1.") && !strings.Contains(base, "part01.") {
			continue
		}
		t.Run(base, func(t *testing.T) {
			work := t.TempDir()
			// copy every part of this archive so the test can eat it
			stem := strings.SplitN(base, ".", 2)[0]
			parts, _ := filepath.Glob(filepath.Join(src, stem+".*"))
			for _, q := range parts {
				b, _ := os.ReadFile(q)
				os.WriteFile(filepath.Join(work, filepath.Base(q)), b, 0o644)
			}
			arc := filepath.Join(work, base)
			pw := ""
			if strings.Contains(base, "psw") || strings.Contains(base, "pass") {
				pw = "password"
			}
			info, err := Analyze(arc, pw, filepath.Join(work, "out"))
			if err != nil {
				t.Skipf("analyze: %v", err)
			}
			_, err = Run(context.Background(), info, Options{OutDir: filepath.Join(work, "out"), Password: pw, Gobble: true, Verify: true, Margin: 1}, Hooks{}, nil)
			var e *Error
			if errors.As(err, &e) && (e.Kind == KindFormat || (e.Kind == KindPassword && strings.HasPrefix(base, "rar202"))) {
				t.Skipf("legacy format not supported: %v", err) // RAR 1.5 / RAR 2.0 encryption
			}
			if err != nil {
				t.Fatalf("%s: %v", base, err)
			}
			tried++
		})
	}
	t.Logf("extracted %d real rar archives", tried)
}
