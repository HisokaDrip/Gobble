package engine

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/HisokaDrip/Gobble/internal/platform"
)

// makeContent returns n bytes that compress to roughly half their size.
func makeContent(rng *rand.Rand, n int) []byte {
	b := make([]byte, n)
	for i := 0; i < n; i += 64 {
		if rng.Intn(2) == 0 {
			end := min(i+64, n)
			rng.Read(b[i:end])
		}
	}
	return b
}

type fixture struct {
	dir     string
	archive string
	files   map[string][]byte
	usize   int64
}

// buildZip writes a zip with the given file sizes (deflate, roughly 2:1).
func buildZip(t *testing.T, sizes []int, method uint16) *fixture {
	t.Helper()
	dir := t.TempDir()
	fx := &fixture{dir: dir, archive: filepath.Join(dir, "game.zip"), files: map[string][]byte{}}
	f, err := os.Create(fx.archive)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	rng := rand.New(rand.NewSource(42))
	for i, n := range sizes {
		name := fmt.Sprintf("data/part%03d.bin", i)
		if i%7 == 3 {
			name = fmt.Sprintf("deep/a/b/c/file %d.txt", i)
		}
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: method})
		if err != nil {
			t.Fatal(err)
		}
		data := makeContent(rng, n)
		w.Write(data)
		fx.files[name] = data
		fx.usize += int64(n)
	}
	zw.Create("empty-folder/")
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()
	return fx
}

// dirAllocated is the space the files under root take. It uses the larger of
// the allocated size and the length rounded to 4 KiB, because ext4 reports
// freshly written blocks a little late (delayed allocation).
func dirAllocated(root string) int64 {
	var n int64
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			a, _ := platform.Allocated(p)
			if info, err := d.Info(); err == nil {
				a = max(a, platform.RoundUp(info.Size(), 4096))
			}
			n += a
		}
		return nil
	})
	return n
}

// diskSim pretends the drive holds exactly `budget` bytes for the archive
// plus everything extracted, and records the worst moment.
type diskSim struct {
	budget  int64
	archive []string
	out     string
	mu      sync.Mutex
	peak    int64
}

func (d *diskSim) used() int64 {
	var n int64
	for _, a := range d.archive {
		if v, err := platform.Allocated(a); err == nil {
			n += v
		}
	}
	return n + dirAllocated(d.out)
}

func (d *diskSim) sample() {
	u := d.used()
	d.mu.Lock()
	if u > d.peak {
		d.peak = u
	}
	d.mu.Unlock()
}

func (d *diskSim) hooks() Hooks {
	return Hooks{
		FreeSpace: func() (int64, error) { return d.budget - d.used(), nil },
		OnWrite:   d.sample,
		OnFree:    d.sample,
	}
}

func checkOutput(t *testing.T, fx *fixture, out string) {
	t.Helper()
	for name, want := range fx.files {
		rel, _ := SafeRelPath(name)
		got, err := os.ReadFile(filepath.Join(out, rel))
		if err != nil {
			t.Fatalf("missing %s: %v", name, err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("%s differs", name)
		}
	}
	if st, err := os.Stat(filepath.Join(out, "empty-folder")); err != nil || !st.IsDir() {
		t.Fatalf("empty folder missing")
	}
}

func sizes(n, each int) []int {
	s := make([]int, n)
	for i := range s {
		s[i] = each + i*997
	}
	return s
}

// The headline promise: an archive that needs (archive + extracted) space
// normally is extracted within roughly the extracted size alone.
func TestGobbleZipFitsTightBudget(t *testing.T) {
	for _, strat := range []string{StratPunch, StratTruncate} {
		t.Run(strat, func(t *testing.T) {
			if strat == StratTruncate {
				t.Setenv("GOBBLE_FORCE_NO_SPARSE", "1")
			}
			fx := buildZip(t, sizes(40, 2<<20), zip.Deflate)
			st, _ := os.Stat(fx.archive)
			out := filepath.Join(fx.dir, "out")
			info, err := Analyze(fx.archive, "", out)
			if err != nil {
				t.Fatal(err)
			}
			if info.Plan.Strategy != strat {
				t.Fatalf("strategy %s, want %s", info.Plan.Strategy, strat)
			}
			// Room for everything extracted plus a few MB: far less than
			// archive + extracted, which a normal extractor needs.
			budget := fx.usize + 8<<20
			if budget >= fx.usize+st.Size() {
				t.Fatal("test budget isn't tight")
			}
			sim := &diskSim{budget: budget, archive: []string{fx.archive}, out: out}
			res, err := Run(context.Background(), info, Options{OutDir: out, Gobble: true, Verify: true, Margin: 1 << 20, Workers: 4}, sim.hooks(), nil)
			if err != nil {
				t.Fatalf("run: %v", err)
			}
			if sim.peak > budget {
				t.Fatalf("peak disk use %d exceeded budget %d", sim.peak, budget)
			}
			checkOutput(t, fx, out)
			if _, err := os.Stat(fx.archive); !errors.Is(err, fs.ErrNotExist) {
				t.Fatal("archive should be gone")
			}
			if _, err := os.Stat(journalDir(fx.archive)); !errors.Is(err, fs.ErrNotExist) {
				t.Fatal("journal should be gone")
			}
			if res.Files != 40 || !res.ArchiveDeleted {
				t.Fatalf("result %+v", res)
			}
			t.Logf("archive %.1f MB, extracted %.1f MB, peak %.1f MB (normal would need %.1f MB)",
				mb(st.Size()), mb(fx.usize), mb(sim.peak), mb(st.Size()+fx.usize))
		})
	}
}

func mb(n int64) float64 { return float64(n) / (1 << 20) }

// Without gobbling, the same budget must fail cleanly and leave the archive alone.
func TestNormalModeRunsOutOfSpace(t *testing.T) {
	fx := buildZip(t, sizes(20, 2<<20), zip.Deflate)
	out := filepath.Join(fx.dir, "out")
	info, err := Analyze(fx.archive, "", out)
	if err != nil {
		t.Fatal(err)
	}
	before := hashFile(t, fx.archive)
	sim := &diskSim{budget: fx.usize + 4<<20, archive: []string{fx.archive}, out: out}
	_, err = Run(context.Background(), info, Options{OutDir: out, Gobble: false, Margin: 1 << 20, Workers: 2}, sim.hooks(), nil)
	var e *Error
	if !errors.As(err, &e) || e.Kind != KindSpace {
		t.Fatalf("want space error, got %v", err)
	}
	if hashFile(t, fx.archive) != before {
		t.Fatal("archive changed in normal mode")
	}
}

func hashFile(t *testing.T, p string) string {
	t.Helper()
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	h := sha256.New()
	io.Copy(h, f)
	return fmt.Sprintf("%x", h.Sum(nil))
}

// A damaged archive is caught by the check pass before anything is freed.
func TestDamagedArchiveLeftIntact(t *testing.T) {
	fx := buildZip(t, sizes(10, 1<<20), zip.Store)
	raw, _ := os.ReadFile(fx.archive)
	raw[len(raw)/2] ^= 0x55
	os.WriteFile(fx.archive, raw, 0o644)
	before := hashFile(t, fx.archive)
	out := filepath.Join(fx.dir, "out")
	info, err := Analyze(fx.archive, "", out)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Run(context.Background(), info, Options{OutDir: out, Gobble: true, Verify: true, Margin: 1 << 20}, Hooks{}, nil)
	var e *Error
	if !errors.As(err, &e) || e.Kind != KindDamaged || !e.ArchiveIntact {
		t.Fatalf("want damaged+intact, got %#v", err)
	}
	if hashFile(t, fx.archive) != before {
		t.Fatal("archive was modified")
	}
	if alloc, _ := platform.Allocated(fx.archive); alloc < int64(len(raw))-8192 {
		t.Fatal("space was freed from a damaged archive")
	}
}

// Stop half-way, then open the archive again: Gobble picks up where it left
// off even though part of the archive (and, when truncating, its directory)
// is already gone.
func TestResumeAfterInterruption(t *testing.T) {
	for _, strat := range []string{StratPunch, StratTruncate} {
		t.Run(strat, func(t *testing.T) {
			if strat == StratTruncate {
				t.Setenv("GOBBLE_FORCE_NO_SPARSE", "1")
			}
			fx := buildZip(t, sizes(30, 1<<20), zip.Deflate)
			out := filepath.Join(fx.dir, "out")
			info, err := Analyze(fx.archive, "", out)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			var stopped atomic.Bool
			hooks := Hooks{OnWrite: func() {
				// like closing the app (or a crash) half-way through
				if !stopped.Load() && dirAllocated(out) > fx.usize/2 {
					stopped.Store(true)
					cancel()
				}
			}}
			_, err = Run(ctx, info, Options{OutDir: out, Gobble: true, Verify: false, Margin: 1 << 20, Workers: 2}, hooks, nil)
			var e *Error
			if !errors.As(err, &e) || e.Kind != KindCancelled || !e.Resumable {
				t.Fatalf("want resumable cancel, got %#v", err)
			}
			info2, err := Analyze(fx.archive, "", "")
			if err != nil {
				t.Fatalf("re-analyze: %v", err)
			}
			if info2.Resume == nil || info2.Resume.DoneFiles == 0 || info2.Resume.DoneFiles == info2.Resume.Files {
				t.Fatalf("resume info %+v", info2.Resume)
			}
			if info2.OutDir != out {
				t.Fatalf("resume out dir %q", info2.OutDir)
			}
			res, err := Run(context.Background(), info2, Options{Gobble: true, Verify: true, Margin: 1 << 20}, Hooks{}, nil)
			if err != nil {
				t.Fatalf("resume run: %v", err)
			}
			checkOutput(t, fx, out)
			if res.Files != 30 {
				t.Fatalf("files %d", res.Files)
			}
			if _, err := os.Stat(journalDir(fx.archive)); !errors.Is(err, fs.ErrNotExist) {
				t.Fatal("journal left behind")
			}
		})
	}
}

// One file bigger than the free space: with streaming allowed it still fits.
func TestStreamingHugeSingleFile(t *testing.T) {
	fx := buildZip(t, []int{48 << 20}, zip.Deflate)
	st, _ := os.Stat(fx.archive)
	out := filepath.Join(fx.dir, "out")
	info, err := Analyze(fx.archive, "", out)
	if err != nil {
		t.Fatal(err)
	}
	budget := fx.usize + 6<<20 // less than archive + file
	sim := &diskSim{budget: budget, archive: []string{fx.archive}, out: out}

	// Not allowed: must refuse before touching the archive.
	before := hashFile(t, fx.archive)
	_, err = Run(context.Background(), info, Options{OutDir: out, Gobble: true, Verify: true, Margin: 1 << 20}, sim.hooks(), nil)
	var e *Error
	if !errors.As(err, &e) || e.Kind != KindSpace {
		t.Fatalf("want space error without streaming, got %v", err)
	}
	if hashFile(t, fx.archive) != before {
		t.Fatal("archive modified without permission to stream")
	}
	os.RemoveAll(journalDir(fx.archive))
	os.RemoveAll(out)

	info, _ = Analyze(fx.archive, "", out)
	res, err := Run(context.Background(), info, Options{OutDir: out, Gobble: true, Verify: true, AllowStreaming: true, Margin: 1 << 20}, sim.hooks(), nil)
	if err != nil {
		t.Fatalf("streaming run: %v", err)
	}
	if sim.peak > budget {
		t.Fatalf("peak %d > budget %d", sim.peak, budget)
	}
	checkOutput(t, fx, out)
	t.Logf("single %.0f MB file from %.0f MB archive, peak %.1f MB (normal %.1f MB), files %d",
		mb(fx.usize), mb(st.Size()), mb(sim.peak), mb(fx.usize+st.Size()), res.Files)
}

func TestSafeRelPath(t *testing.T) {
	cases := map[string]string{
		"a/b/c.txt":       filepath.Join("a", "b", "c.txt"),
		`win\style\p.txt`: filepath.Join("win", "style", "p.txt"),
		"/abs/path":       filepath.Join("abs", "path"),
		"C:/x/y":          filepath.Join("x", "y"),
		"bad:name?.txt":   "bad_name_.txt",
		"trailing. ":      "trailing",
		"CON.txt":         "_CON.txt",
		"./a/./b":         filepath.Join("a", "b"),
	}
	for in, want := range cases {
		got, ok := SafeRelPath(in)
		if !ok || got != want {
			t.Errorf("%q -> %q,%v want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"../evil", "a/../../evil", "", "/", ".."} {
		if _, ok := SafeRelPath(bad); ok {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestFirstVolumeAndStem(t *testing.T) {
	in := filepath.Join("d", "Game.part07.rar")
	if got := FirstVolume(in); got != filepath.Join("d", "Game.part01.rar") {
		t.Fatal(got)
	}
	if got := ArchiveStem("/d/Game.part1.rar"); got != "Game" {
		t.Fatal(got)
	}
	if got := ArchiveStem("/d/Movie.2024.zip"); got != "Movie.2024" {
		t.Fatal(got)
	}
}
