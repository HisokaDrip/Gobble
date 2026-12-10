package engine

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/HisokaDrip/Gobble/internal/platform"
)

// job holds what zip and rar extraction share: progress, free space, pause.
type job struct {
	ctx    context.Context
	cancel context.CancelFunc
	opts   Options
	hooks  Hooks
	ctrl   *Control
	info   *Info
	start  time.Time

	phase      atomic.Value // string
	current    atomic.Value // string
	done       atomic.Int64 // bytes in this phase
	total      atomic.Int64
	written    atomic.Int64 // bytes extracted (for the result)
	files      atomic.Int64
	filesTotal int
	streaming  atomic.Bool

	archiveTotal int64
	archiveLeft  func() int64
	startFree    int64
	peakUsed     atomic.Int64

	speedMu      sync.Mutex
	speedSamples []speedSample

	diskFullWaits atomic.Int64
	onDiskFull    func() // free whatever can be freed right now
}

type speedSample struct {
	t time.Time
	n int64
}

func (j *job) free() (int64, error) {
	if j.hooks.FreeSpace != nil {
		return j.hooks.FreeSpace()
	}
	return platform.FreeBytes(j.opts.OutDir)
}

func (j *job) notePeak() int64 {
	free, err := j.free()
	if err != nil {
		return 0
	}
	if used := j.startFree - free; used > j.peakUsed.Load() {
		j.peakUsed.Store(used)
	}
	return free
}

func (j *job) setPhase(p string, total int64) {
	j.phase.Store(p)
	j.done.Store(0)
	j.total.Store(total)
	j.speedMu.Lock()
	j.speedSamples = nil
	j.speedMu.Unlock()
}

func (j *job) snapshot() Progress {
	now := time.Now()
	done := j.done.Load()
	p := Progress{
		Phase:        j.phase.Load().(string),
		Done:         done,
		Total:        j.total.Load(),
		Files:        int(j.files.Load()),
		FilesTotal:   j.filesTotal,
		ArchiveTotal: j.archiveTotal,
		StartFree:    j.startFree,
		Written:      j.written.Load(),
		Elapsed:      now.Sub(j.start).Seconds(),
		Paused:       j.ctrl.Paused(),
		Streaming:    j.streaming.Load(),
		ETA:          -1,
	}
	if c, ok := j.current.Load().(string); ok {
		p.Current = c
	}
	if j.archiveLeft != nil {
		p.ArchiveLeft = j.archiveLeft()
	}
	p.Free = j.notePeak()
	p.PeakUsed = j.peakUsed.Load()

	j.speedMu.Lock()
	j.speedSamples = append(j.speedSamples, speedSample{now, done})
	for len(j.speedSamples) > 2 && now.Sub(j.speedSamples[0].t) > 4*time.Second {
		j.speedSamples = j.speedSamples[1:]
	}
	if first := j.speedSamples[0]; now.Sub(first.t) > 300*time.Millisecond && done >= first.n {
		p.Speed = float64(done-first.n) / now.Sub(first.t).Seconds()
	}
	j.speedMu.Unlock()
	if p.Speed > 0 && p.Total > 0 && !p.Paused {
		p.ETA = float64(p.Total-done) / p.Speed
	}
	return p
}

func (j *job) reporter(stop <-chan struct{}) {
	if j.hooks.Progress == nil {
		return
	}
	t := time.NewTicker(200 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-stop:
			j.hooks.Progress(j.snapshot())
			return
		case <-t.C:
			j.hooks.Progress(j.snapshot())
		}
	}
}

// Run extracts an archive that Analyze has already looked at.
func Run(ctx context.Context, info *Info, opts Options, hooks Hooks, ctrl *Control) (*Result, error) {
	if ctrl == nil {
		ctrl = NewControl()
	}
	if opts.OutDir == "" {
		opts.OutDir = info.OutDir
	}
	if opts.Workers <= 0 {
		opts.Workers = min(max(runtime.NumCPU(), 2), 6)
	}
	if info.Kind == "rar" && (info.NeedPassword || info.rar == nil) {
		fresh, err := Analyze(info.Path, opts.Password, opts.OutDir)
		if err != nil {
			return nil, err
		}
		info = fresh
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	j := &job{ctx: ctx, cancel: cancel, opts: opts, hooks: hooks, ctrl: ctrl, info: info, start: time.Now()}
	j.phase.Store("prepare")
	j.current.Store("")
	j.archiveTotal = info.ArchiveBytes
	j.filesTotal = info.Files
	free, err := j.free()
	if err != nil {
		return nil, &Error{Kind: KindIO, Msg: "can't read the free space of the destination drive", Err: err, ArchiveIntact: true}
	}
	j.startFree = free
	if err := os.MkdirAll(opts.OutDir, 0o755); err != nil {
		return nil, &Error{Kind: KindIO, Msg: "can't create the output folder", File: opts.OutDir, Err: err, ArchiveIntact: true}
	}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); j.reporter(stop) }()
	defer func() { close(stop); wg.Wait() }()

	var res *Result
	switch info.Kind {
	case "zip":
		res, err = runZip(j)
	case "rar":
		res, err = runRar(j)
	default:
		return nil, &Error{Kind: KindFormat, Msg: "unknown archive type"}
	}
	if res != nil {
		res.PeakUsed = j.peakUsed.Load()
		res.Seconds = time.Since(j.start).Seconds()
		res.NormalNeed = info.Plan.NormalNeed
		res.ArchiveBytes = info.ArchiveBytes
		res.OutDir = opts.OutDir
		res.DiskFullWaits = int(j.diskFullWaits.Load())
	}
	return res, err
}

// gobbling reports whether this job frees archive space as it goes.
func (j *job) gobbling() bool {
	if !j.opts.Gobble {
		return false
	}
	switch j.info.Plan.Strategy {
	case StratPunch, StratTruncate, StratVolumes:
		return true
	}
	return false
}

// outPath maps an archive name to a path in the output folder.
func (j *job) outPath(name string) (string, bool) {
	rel, ok := SafeRelPath(name)
	if !ok {
		return "", false
	}
	return filepath.Join(j.opts.OutDir, rel), true
}

func isNoSpace(err error) bool {
	if errors.Is(err, ErrNoSpace) || errors.Is(err, syscall.ENOSPC) {
		return true
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return errno == 112 || errno == 39 // ERROR_DISK_FULL, ERROR_HANDLE_DISK_FULL
	}
	return false
}

func ioError(err error, file string, intact, resumable bool) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	switch {
	case isNoSpace(err):
		return &Error{Kind: KindSpace, Msg: "the drive ran out of space", File: file, Err: err, ArchiveIntact: intact, Resumable: resumable}
	case errors.Is(err, fs.ErrPermission):
		return &Error{Kind: KindIO, Msg: "Windows denied access while writing", File: file, Err: err, ArchiveIntact: intact, Resumable: resumable}
	case platform.IsSharingViolation(err):
		return &Error{Kind: KindInUse, Msg: "another program is using a file Gobble needs", File: file, Err: err, ArchiveIntact: intact, Resumable: resumable}
	}
	return &Error{Kind: KindIO, Msg: err.Error(), File: file, Err: err, ArchiveIntact: intact, Resumable: resumable}
}

// writeAll writes p, riding out "disk full" for a while: NTFS reports space
// it has just been given back as free a moment before it lets new data use
// it, so on a nearly full drive a write can briefly fail even though the
// numbers say there's room.
func (j *job) writeAll(dst io.Writer, p []byte) error {
	backoff := 150 * time.Millisecond
	deadline := time.Now().Add(60 * time.Second)
	for len(p) > 0 {
		n, err := dst.Write(p)
		p = p[n:]
		if err == nil {
			continue
		}
		if !isNoSpace(err) || time.Now().After(deadline) {
			return err
		}
		j.diskFullWaits.Add(1)
		if j.onDiskFull != nil {
			j.onDiskFull()
		}
		select {
		case <-time.After(backoff):
		case <-j.ctx.Done():
			return j.ctx.Err()
		}
		backoff = min(backoff*2, 2*time.Second)
	}
	return nil
}

// readError marks a failure that came from reading the archive (damage,
// wrong password) rather than from writing the output.
type readError struct{ err error }

func (r *readError) Error() string { return r.err.Error() }
func (r *readError) Unwrap() error { return r.err }

// copyOut copies an archive stream into a file in chunks, checking for
// pause/cancel and calling onChunk (space management) before each write.
func (j *job) copyOut(dst io.Writer, src io.Reader, buf []byte, onChunk func(n int) error, afterWrite ...func(n int)) (int64, error) {
	var total int64
	for {
		if err := j.ctrl.wait(j.ctx); err != nil {
			return total, err
		}
		n, rerr := src.Read(buf)
		if n > 0 {
			if onChunk != nil {
				if err := onChunk(n); err != nil {
					return total, err
				}
			}
			if err := j.writeAll(dst, buf[:n]); err != nil {
				return total, err
			}
			for _, f := range afterWrite {
				f(n)
			}
			total += int64(n)
			j.done.Add(int64(n))
			j.written.Add(int64(n))
			if j.hooks.OnWrite != nil {
				j.hooks.OnWrite()
			}
		}
		if rerr != nil {
			if rerr == io.EOF {
				return total, nil
			}
			return total, &readError{rerr}
		}
	}
}
