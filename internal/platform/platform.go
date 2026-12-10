// Package platform holds the operating-system specific pieces Gobble needs:
// free space, file-system capabilities, and the calls that give an archive's
// disk space back while it is still open.
package platform

import (
	"os"
	"path/filepath"
)

// Volume describes the drive a path lives on.
type Volume struct {
	Root    string `json:"root"`
	FS      string `json:"fs"`
	Label   string `json:"label"`
	Sparse  bool   `json:"sparse"`  // can free space in the middle of a file
	Cluster int64  `json:"cluster"` // allocation unit size
	Free    int64  `json:"free"`
	Total   int64  `json:"total"`
}

// FreeOverride lets the development server pretend a folder is a small
// drive. It is never set in the real app.
var FreeOverride func(path string) (free, total int64, ok bool)

// existing returns path or its nearest existing parent.
func existing(path string) string {
	p := filepath.Clean(path)
	for {
		if _, err := os.Stat(p); err == nil {
			return p
		}
		parent := filepath.Dir(p)
		if parent == p {
			return p
		}
		p = parent
	}
}

// RoundUp rounds n up to the allocation unit.
func RoundUp(n, cluster int64) int64 {
	if cluster <= 0 {
		cluster = 4096
	}
	return (n + cluster - 1) / cluster * cluster
}
