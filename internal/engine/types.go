// Package engine extracts zip and rar archives while giving the archive's
// disk space back as it goes, so a 50 GB archive that unpacks to 70 GB needs
// about 20 GB free instead of 70 GB.
//
// The rule that keeps it safe: a piece of the archive is only freed after the
// files that came from it are completely written, checksum-verified and
// flushed to disk. Zip jobs keep a journal next to the archive so an
// interrupted job resumes where it stopped.
package engine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Strategy says how space is given back.
const (
	StratPunch    = "punch"    // free ranges inside the archive file (NTFS, ext4...)
	StratTruncate = "truncate" // cut the archive from the end (FAT32/exFAT)
	StratVolumes  = "volumes"  // delete each finished part of a multi-part rar
	StratNormal   = "normal"   // keep the archive until the end
	StratOther    = "other-drive"
)

// Options controls one extraction.
type Options struct {
	Archive        string `json:"archive"`
	OutDir         string `json:"outDir"`
	Password       string `json:"password"`
	Verify         bool   `json:"verify"`         // test the whole archive before freeing anything
	Gobble         bool   `json:"gobble"`         // free archive space while extracting
	DeleteArchive  bool   `json:"deleteArchive"`  // when not gobbling: delete it once done
	AllowStreaming bool   `json:"allowStreaming"` // free space inside a single huge file if needed
	Workers        int    `json:"workers"`
	// Margin is the free space always left untouched (0 = automatic).
	Margin int64 `json:"margin"`
}

// Hooks lets the caller observe a job (and lets tests fake the disk).
type Hooks struct {
	Progress  func(Progress)
	FreeSpace func() (int64, error) // defaults to the real free space of OutDir's drive
	OnWrite   func()                // called after every chunk written (tests)
	OnFree    func()                // called after archive space is given back (tests)
}

// Progress is a snapshot sent to the UI several times a second.
type Progress struct {
	Phase        string  `json:"phase"` // verify, extract, finish
	Done         int64   `json:"done"`  // bytes produced in this phase
	Total        int64   `json:"total"`
	Files        int     `json:"files"`
	FilesTotal   int     `json:"filesTotal"`
	Current      string  `json:"current"`
	ArchiveLeft  int64   `json:"archiveLeft"` // disk the archive still occupies
	ArchiveTotal int64   `json:"archiveTotal"`
	Free         int64   `json:"free"`
	StartFree    int64   `json:"startFree"`
	PeakUsed     int64   `json:"peakUsed"` // most extra space used so far
	Written      int64   `json:"written"`  // bytes extracted so far (all phases)
	Speed        float64 `json:"speed"`    // bytes per second
	ETA          float64 `json:"eta"`      // seconds, -1 unknown
	Elapsed      float64 `json:"elapsed"`
	Paused       bool    `json:"paused"`
	Streaming    bool    `json:"streaming"`
}

// Result describes a finished job.
type Result struct {
	OutDir         string   `json:"outDir"`
	Files          int      `json:"files"`
	Dirs           int      `json:"dirs"`
	Bytes          int64    `json:"bytes"`
	PeakUsed       int64    `json:"peakUsed"`
	NormalNeed     int64    `json:"normalNeed"`
	ArchiveBytes   int64    `json:"archiveBytes"`
	ArchiveDeleted bool     `json:"archiveDeleted"`
	Skipped        []string `json:"skipped"` // unsafe names, links
	Lost           []string `json:"lost"`    // files that couldn't be recovered after an interruption
	Seconds        float64  `json:"seconds"`
	Strategy       string   `json:"strategy"`
	DiskFullWaits  int      `json:"diskFullWaits"` // times a write waited for freed space to become usable
}

// Error kinds the UI can explain.
const (
	KindSpace     = "space"
	KindPassword  = "password"
	KindDamaged   = "damaged"
	KindCancelled = "cancelled"
	KindIO        = "io"
	KindInUse     = "in-use"
	KindFormat    = "format"
)

// Error is a failed job with enough context for a helpful message.
type Error struct {
	Kind string `json:"kind"`
	Msg  string `json:"msg"`
	File string `json:"file,omitempty"`
	// ArchiveIntact: nothing was freed, the archive is exactly as before.
	ArchiveIntact bool `json:"archiveIntact"`
	// Resumable: opening the same archive again continues the job.
	Resumable bool  `json:"resumable"`
	Err       error `json:"-"`
}

func (e *Error) Error() string {
	if e.File != "" {
		return fmt.Sprintf("%s (%s)", e.Msg, e.File)
	}
	return e.Msg
}

func (e *Error) Unwrap() error { return e.Err }

// ErrNoSpace is wrapped when the drive runs out of room.
var ErrNoSpace = errors.New("not enough free space")

// Control pauses and resumes a running job.
type Control struct {
	mu     sync.Mutex
	paused bool
	wake   chan struct{}
}

func NewControl() *Control { return &Control{wake: make(chan struct{})} }

func (c *Control) Pause() {
	c.mu.Lock()
	c.paused = true
	c.mu.Unlock()
}

func (c *Control) Resume() {
	c.mu.Lock()
	if c.paused {
		c.paused = false
		close(c.wake)
		c.wake = make(chan struct{})
	}
	c.mu.Unlock()
}

func (c *Control) Paused() bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.paused
}

// wait blocks while paused.
func (c *Control) wait(ctx context.Context) error {
	if c == nil {
		return ctx.Err()
	}
	for {
		c.mu.Lock()
		paused, wake := c.paused, c.wake
		c.mu.Unlock()
		if !paused {
			return ctx.Err()
		}
		select {
		case <-wake:
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}
