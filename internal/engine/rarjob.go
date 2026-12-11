package engine

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"sync"
	"time"

	"github.com/HisokaDrip/Gobble/internal/platform"
	"github.com/nwaples/rardecode/v2"
)

// RAR is read strictly front to back (solid archives can only be decoded that
// way), so Gobble frees what's behind the read position: whole parts of a
// multi-part archive once they've been read, and on NTFS also the already-read
// start of the current part.

type volFile struct {
	f       *os.File
	path    string
	pos     int64 // bytes read so far
	punched int64 // bytes freed from the start
	deleted bool
}

func (v *volFile) Read(p []byte) (int, error) {
	n, err := v.f.Read(p)
	v.pos += int64(n)
	return n, err
}

func (v *volFile) Stat() (fs.FileInfo, error) { return v.f.Stat() }
func (v *volFile) Close() error               { return v.f.Close() }

// volFS hands rardecode its volumes. It deliberately doesn't let rardecode
// seek, so every byte is read in order and "behind the read position" is
// well defined.
type volFS struct {
	punch bool
	mu    sync.Mutex
	vols  []*volFile
}

func (v *volFS) Open(name string) (fs.File, error) {
	flag := os.O_RDONLY
	if v.punch {
		flag = os.O_RDWR
	}
	f, err := os.OpenFile(name, flag, 0)
	if err != nil {
		return nil, err
	}
	if v.punch {
		if err := platform.MakeSparse(f); err != nil {
			f.Close()
			return nil, err
		}
	}
	vf := &volFile{f: f, path: name}
	v.mu.Lock()
	v.vols = append(v.vols, vf)
	v.mu.Unlock()
	return vf, nil
}

type rarRunner struct {
	j        *job
	fsys     *volFS
	gob      bool
	margin   int64
	cluster  int64
	freedAny bool

	// Finished files are flushed to disk in the background; the archive is
	// only freed once everything before that point has been flushed.
	durable     bool
	syncCh      chan string
	syncWG      sync.WaitGroup
	syncMu      sync.Mutex
	syncErr     error
	lastRelease int64 // bytes written when the archive was last freed
}

func (r *rarRunner) startSyncers() {
	r.syncCh = make(chan string, 4096)
	for i := 0; i < syncers; i++ {
		go func() {
			for p := range r.syncCh {
				if err := syncPath(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
					r.syncMu.Lock()
					if r.syncErr == nil {
						r.syncErr = err
					}
					r.syncMu.Unlock()
				}
				r.syncWG.Done()
			}
		}()
	}
}

// flushed waits until every finished file has reached the disk.
func (r *rarRunner) flushed() error {
	if r.syncCh == nil {
		return nil
	}
	r.syncWG.Wait()
	r.syncMu.Lock()
	defer r.syncMu.Unlock()
	return r.syncErr
}

// releaseDue says whether to free the archive now, at a file boundary.
// Freeing costs a disk flush, so it's done in steps of a few GB, or sooner
// when free space gets low.
func (r *rarRunner) releaseDue() bool {
	if r.j.written.Load()-r.lastRelease >= releaseStep {
		return true
	}
	free, err := r.j.free()
	return err != nil || free-r.margin < lowWater
}

const (
	releaseStep = 2 << 30
	lowWater    = 1 << 30
)

// release frees everything already read: finished parts are deleted and, when
// punching, the read part of the current one is deallocated.
func (r *rarRunner) release(urgent bool) error {
	if err := r.flushed(); err != nil {
		return err
	}
	r.lastRelease = r.j.written.Load()
	r.fsys.mu.Lock()
	vols := append([]*volFile(nil), r.fsys.vols...)
	r.fsys.mu.Unlock()
	if len(vols) == 0 {
		return nil
	}
	freed := false
	for _, v := range vols[:len(vols)-1] {
		if v.deleted {
			continue
		}
		v.f.Close()
		if err := os.Remove(v.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		v.deleted, freed = true, true
	}
	if r.fsys.punch {
		cur := vols[len(vols)-1]
		upTo := cur.pos - (2 << 20) // keep the read-ahead buffer's worth
		minStep := int64(8 << 20)
		if urgent {
			minStep = 1
		}
		if upTo-cur.punched >= minStep {
			if err := platform.Punch(cur.f, cur.punched, upTo-cur.punched); err != nil {
				return err
			}
			cur.f.Sync()
			cur.punched, freed = upTo, true
		}
	}
	if freed {
		r.freedAny = true
		if r.j.hooks.OnFree != nil {
			r.j.hooks.OnFree()
		}
	}
	return nil
}

func rarOptions(pw string, extra ...rardecode.Option) []rardecode.Option {
	opts := append([]rardecode.Option{rardecode.BufferSize(1 << 20)}, extra...)
	if pw != "" {
		opts = append(opts, rardecode.Password(pw))
	}
	return opts
}

func rarRunErr(err error, file string, intact bool) *Error {
	var e *Error
	if errors.As(err, &e) {
		e.ArchiveIntact = e.ArchiveIntact || intact
		return e
	}
	switch {
	case errors.Is(err, context.Canceled):
		e = &Error{Kind: KindCancelled, Msg: "stopped", Err: err}
	case isNoSpace(err):
		e = &Error{Kind: KindSpace, Msg: "the drive ran out of space", Err: err}
	case errors.Is(err, rardecode.ErrUnexpectedArcEnd):
		e = &Error{Kind: KindDamaged, Msg: "the archive ends early (is a part missing, or did the download finish?)", Err: err}
	default:
		var re *readError
		if errors.As(err, &re) || errors.Is(err, rardecode.ErrBadFileChecksum) || errors.Is(err, rardecode.ErrBadPassword) ||
			errors.Is(err, rardecode.ErrArchiveEncrypted) || errors.Is(err, rardecode.ErrArchivedFileEncrypted) {
			e = rarErr(err, "").(*Error)
		} else {
			e = ioError(err, file, intact, false)
		}
	}
	if e.File == "" {
		e.File = file
	}
	e.ArchiveIntact = intact
	return e
}

func runRar(j *job) (*Result, error) {
	info := j.info
	r := &rarRunner{j: j, gob: j.gobbling(), cluster: info.Drive.Cluster, margin: j.opts.Margin}
	if r.margin <= 0 {
		r.margin = info.Plan.Margin
	}
	r.durable = r.gob || j.opts.DeleteArchive
	if r.durable {
		r.startSyncers()
		defer close(r.syncCh)
	}
	res := &Result{Strategy: info.Plan.Strategy}
	if !r.gob && info.Plan.Strategy != StratOther {
		res.Strategy = StratNormal
	}
	j.archiveLeft = func() int64 {
		var n int64
		for _, v := range info.Volumes {
			if a, err := platform.Allocated(v); err == nil {
				n += a
			}
		}
		return n
	}

	if j.opts.Verify {
		if err := rarVerify(j); err != nil {
			e := rarRunErr(err, j.current.Load().(string), true)
			return nil, e
		}
	}

	r.fsys = &volFS{punch: r.gob && info.Plan.Strategy == StratPunch}
	rc, err := rardecode.OpenReader(info.Path, rarOptions(j.opts.Password, rardecode.FileSystem(r.fsys))...)
	if err != nil {
		return nil, rarRunErr(err, "", true)
	}
	defer rc.Close()

	j.setPhase("extract", info.Total)
	j.written.Store(0)
	// rar is read and written on one goroutine, so it can free on the spot.
	j.onDiskFull = func() {
		if r.gob {
			r.release(true)
			r.fsys.mu.Lock()
			if n := len(r.fsys.vols); n > 0 {
				r.fsys.vols[n-1].f.Sync()
			}
			r.fsys.mu.Unlock()
		}
	}
	bp := bufPool.Get().(*[]byte)
	defer bufPool.Put(bp)

	fail := func(err error, file string) (*Result, error) {
		e := rarRunErr(err, file, !r.freedAny)
		e.Resumable = false
		return res, e
	}

	for {
		if err := j.ctx.Err(); err != nil {
			return fail(err, "")
		}
		h, err := rc.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fail(err, "")
		}
		j.current.Store(h.Name)
		path, ok := j.outPath(h.Name)
		switch {
		case !ok:
			res.Skipped = append(res.Skipped, h.Name)
			continue
		case h.IsDir:
			os.MkdirAll(path, 0o755)
			res.Dirs++
			continue
		case h.LinkType != 0:
			res.Skipped = append(res.Skipped, h.Name)
			continue
		}
		out, err := createOut(path)
		if err != nil {
			return fail(err, h.Name)
		}
		_, err = j.copyOut(out, rc, *bp, func(n int) error {
			if !r.gob {
				return nil
			}
			free, err := j.free()
			if err != nil {
				return err
			}
			if free-r.margin >= int64(n)+r.cluster {
				return nil
			}
			// Low on space: make what's written so far durable, then free
			// everything already read.
			if err := out.Sync(); err != nil {
				return err
			}
			if err := r.release(true); err != nil {
				return err
			}
			// Give the drive a moment to report the space just given back.
			for start := time.Now(); ; {
				if free, err = j.free(); err != nil {
					return err
				}
				if free-r.margin >= int64(n) {
					return nil
				}
				if time.Since(start) > settleTime {
					return &Error{Kind: KindSpace, File: h.Name, Msg: "not enough free space, even after freeing what has been read"}
				}
				select {
				case <-time.After(250 * time.Millisecond):
				case <-j.ctx.Done():
					return j.ctx.Err()
				}
			}
		})
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(path)
			return fail(err, h.Name)
		}
		if !h.ModificationTime.IsZero() {
			os.Chtimes(path, h.ModificationTime, h.ModificationTime)
		}
		j.files.Add(1)
		if r.durable && h.UnPackedSize >= 1<<20 {
			r.syncWG.Add(1)
			r.syncCh <- path
		}
		if r.gob && r.releaseDue() {
			if err := r.release(false); err != nil {
				return fail(err, h.Name)
			}
		}
	}
	rc.Close()

	j.setPhase("finish", 0)
	res.Bytes = j.written.Load()
	res.Files = int(j.files.Load())
	if r.gob || j.opts.DeleteArchive {
		// Everything must be on disk before the archive goes.
		if err := r.flushed(); err != nil {
			return res, ioError(err, info.Path, false, false)
		}
		for _, v := range info.Volumes {
			if err := os.Remove(v); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return res, ioError(err, v, false, false)
			}
		}
		res.ArchiveDeleted = true
	}
	return res, nil
}

// rarVerify decodes the whole archive (checking every file's checksum)
// without writing anything.
func rarVerify(j *job) error {
	j.setPhase("verify", j.info.Total)
	rc, err := rardecode.OpenReader(j.info.Path, rarOptions(j.opts.Password)...)
	if err != nil {
		return err
	}
	defer rc.Close()
	bp := bufPool.Get().(*[]byte)
	defer bufPool.Put(bp)
	for {
		h, err := rc.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if h.IsDir || h.LinkType != 0 {
			continue
		}
		j.current.Store(h.Name)
		for {
			if err := j.ctrl.wait(j.ctx); err != nil {
				return err
			}
			n, err := rc.Read(*bp)
			j.done.Add(int64(n))
			if err == io.EOF {
				break
			}
			if err != nil {
				return &readError{err}
			}
		}
	}
}
