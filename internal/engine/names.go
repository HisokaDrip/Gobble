package engine

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var reserved = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true, "CONIN$": true, "CONOUT$": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true, "COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true, "LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
}

// SafeRelPath turns a name stored in an archive into a relative path that
// stays inside the output folder and is valid on Windows. ok is false for
// names that try to escape (".." components) or are empty.
func SafeRelPath(name string) (string, bool) {
	n := strings.ReplaceAll(name, `\`, "/")
	if len(n) >= 2 && n[1] == ':' {
		n = n[2:] // drop a drive letter
	}
	var out []string
	for _, p := range strings.Split(n, "/") {
		switch p {
		case "", ".":
			continue
		case "..":
			return "", false
		}
		out = append(out, cleanComponent(p))
	}
	if len(out) == 0 {
		return "", false
	}
	return filepath.Join(out...), true
}

func cleanComponent(p string) string {
	var sb strings.Builder
	for _, r := range p {
		switch {
		case r < 32, r == 127:
			sb.WriteRune('_')
		case strings.ContainsRune(`<>:"|?*`, r):
			sb.WriteRune('_')
		default:
			sb.WriteRune(r)
		}
	}
	s := strings.TrimRight(sb.String(), " .") // Windows drops trailing dots/spaces
	if s == "" {
		s = "_"
	}
	base := strings.ToUpper(strings.SplitN(s, ".", 2)[0])
	if reserved[strings.TrimSpace(base)] {
		s = "_" + s
	}
	return s
}

var (
	rePartN  = regexp.MustCompile(`(?i)^(.*\.part)(\d+)(\.rar)$`)
	reOldVol = regexp.MustCompile(`(?i)^(.*)\.(r\d\d|s\d\d)$`)
)

// FirstVolume maps any part of a multi-part rar to the first part.
func FirstVolume(path string) string {
	dir, base := filepath.Split(path)
	if m := rePartN.FindStringSubmatch(base); m != nil {
		width := len(m[2])
		return filepath.Join(dir, m[1]+leftPad("1", width)+m[3])
	}
	if m := reOldVol.FindStringSubmatch(base); m != nil {
		for _, ext := range []string{".rar", ".RAR"} {
			if fileExists(filepath.Join(dir, m[1]+ext)) {
				return filepath.Join(dir, m[1]+ext)
			}
		}
	}
	return path
}

func leftPad(s string, w int) string {
	for len(s) < w {
		s = "0" + s
	}
	return s
}

// ArchiveStem is the archive's name without its extension(s), used for the
// default output folder ("Game.part1.rar" -> "Game").
func ArchiveStem(path string) string {
	base := filepath.Base(path)
	if m := rePartN.FindStringSubmatch(base); m != nil {
		return strings.TrimSuffix(m[1], ".part")
	}
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if stem == "" {
		stem = base
	}
	return stem
}

// DefaultOutDir picks a folder next to the archive that doesn't exist yet.
func DefaultOutDir(archive string) string {
	dir := filepath.Dir(archive)
	stem := ArchiveStem(archive)
	cand := filepath.Join(dir, stem)
	for i := 2; fileExists(cand); i++ {
		cand = filepath.Join(dir, stem+" ("+strconv.Itoa(i)+")")
	}
	return cand
}
