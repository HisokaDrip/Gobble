package engine

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/HisokaDrip/Gobble/internal/zipr"
)

// A zip job writes a journal folder next to the archive ("Game.zip.gobble")
// before it frees anything:
//
//	plan.json.gz  every entry's location and checksum (written once)
//	done.log      one line per finished entry, flushed before its space is freed
//
// With these, extraction can continue even after the archive's own central
// directory has been freed or cut off.

const journalVersion = 1

type zipPlan struct {
	Version      int           `json:"version"`
	Archive      string        `json:"archive"` // file name, for display
	OriginalSize int64         `json:"originalSize"`
	Strategy     string        `json:"strategy"`
	OutDir       string        `json:"outDir"`
	Order        []int         `json:"order"`
	CDStart      int64         `json:"cdStart"`
	Entries      []*zipr.Entry `json:"entries"`
	Created      time.Time     `json:"created"`
}

type logState struct {
	done      map[int]bool
	streaming map[int]bool
	verified  bool
}

func journalDir(archive string) string { return archive + ".gobble" }

func writePlan(dir string, p *zipPlan) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(dir, "plan.json.gz.tmp")
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	zw := gzip.NewWriter(f)
	if err := json.NewEncoder(zw).Encode(p); err != nil {
		f.Close()
		return err
	}
	if err := zw.Close(); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "plan.json.gz"))
}

func loadPlan(dir string) (*zipPlan, *logState, error) {
	f, err := os.Open(filepath.Join(dir, "plan.json.gz"))
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil, nil, fmt.Errorf("resume data is damaged: %w", err)
	}
	var p zipPlan
	if err := json.NewDecoder(zr).Decode(&p); err != nil {
		return nil, nil, fmt.Errorf("resume data is damaged: %w", err)
	}
	if p.Version != journalVersion {
		return nil, nil, errors.New("resume data is from a different Gobble version")
	}
	for i, e := range p.Entries {
		e.Index = i
	}
	st, err := readLog(filepath.Join(dir, "done.log"))
	if err != nil {
		return nil, nil, err
	}
	return &p, st, nil
}

func readLog(path string) (*logState, error) {
	st := &logState{done: map[int]bool{}, streaming: map[int]bool{}}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "V" {
			st.verified = true
			continue
		}
		kind, num, ok := strings.Cut(line, " ")
		if !ok {
			continue // a torn last line after a crash
		}
		for _, field := range strings.Split(num, ",") {
			n, err := strconv.Atoi(field)
			if err != nil {
				continue
			}
			switch kind {
			case "D":
				st.done[n] = true
			case "S":
				st.streaming[n] = true
			}
		}
	}
	return st, nil
}

// journalLog appends to done.log and flushes it to disk.
type journalLog struct {
	f *os.File
}

func openLog(dir string) (*journalLog, error) {
	f, err := os.OpenFile(filepath.Join(dir, "done.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	return &journalLog{f: f}, nil
}

func (l *journalLog) append(kind string, idx []int) error {
	if len(idx) == 0 && kind != "V" {
		return nil
	}
	var sb strings.Builder
	if kind == "V" {
		sb.WriteString("V\n")
	} else {
		// up to 512 numbers per line keeps lines short
		for i := 0; i < len(idx); i += 512 {
			end := min(i+512, len(idx))
			sb.WriteString(kind)
			sb.WriteByte(' ')
			for j, n := range idx[i:end] {
				if j > 0 {
					sb.WriteByte(',')
				}
				sb.WriteString(strconv.Itoa(n))
			}
			sb.WriteByte('\n')
		}
	}
	if _, err := l.f.WriteString(sb.String()); err != nil {
		return err
	}
	return l.f.Sync()
}

func (l *journalLog) close() {
	if l != nil && l.f != nil {
		l.f.Close()
	}
}

// ResumeInfo summarises an unfinished job found next to an archive.
type ResumeInfo struct {
	OutDir    string `json:"outDir"`
	DoneFiles int    `json:"doneFiles"`
	Files     int    `json:"files"`
	DoneBytes int64  `json:"doneBytes"`
	Total     int64  `json:"total"`
	Strategy  string `json:"strategy"`
	Lost      int    `json:"lost"`
}

func resumeInfo(archive string) (*ResumeInfo, *zipPlan, *logState) {
	p, st, err := loadPlan(journalDir(archive))
	if err != nil {
		return nil, nil, nil
	}
	ri := &ResumeInfo{OutDir: p.OutDir, Strategy: p.Strategy}
	for _, e := range p.Entries {
		if e.IsDir {
			continue
		}
		ri.Files++
		ri.Total += e.USize
		if st.done[e.Index] {
			ri.DoneFiles++
			ri.DoneBytes += e.USize
		} else if st.streaming[e.Index] {
			ri.Lost++
		}
	}
	return ri, p, st
}
