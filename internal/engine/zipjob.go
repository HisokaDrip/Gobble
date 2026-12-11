package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/HisokaDrip/Gobble/internal/platform"
	"github.com/HisokaDrip/Gobble/internal/zipr"
)

// settleTime is how long Gobble waits for a drive to report freed space
// before concluding there really isn't enough.
var settleTime = 10 * time.Second

type flight struct {
	need    int64
	written atomic.Int64
}

type zipDone struct {
	e       *zipr.Entry
	path    string
	synced  bool
	at      time.Time
	err     error
	file    bool   // a real file was written (counts toward Files)
	skipped string // name skipped (unsafe or link)
	lost    bool
}

type zipRunner struct {
	j       *job
	f       *os.File
	path    string
	plan    *zipPlan
	st      *logState
	gob     bool
	durable bool // files must be on disk before archive space is freed or the archive deleted
	fr      *zipFreer
	jl      *journalLog
	cluster int64
	margin  int64

	mu       sync.Mutex
	inflight map[*flight]struct{}
	events   chan struct{}
	pressure atomic.Bool
	pending  atomic.Int64 // results not yet committed
	commitMu sync.Mutex   // serialises freeing with streaming punches

	res *Result
}

var bufPool = sync.Pool{New: func() any { b := make([]byte, 1<<20); return &b }}

func makeOrder(entries []*zipr.Entry, order string) []int {
	idx := make([]int, len(entries))
	for i := range idx {
		idx[i] = i
	}
	switch order {
	case "size":
		sort.SliceStable(idx, func(a, b int) bool {
			ea, eb := entries[idx[a]], entries[idx[b]]
			if ea.USize != eb.USize {
				return ea.USize > eb.USize
			}
			return ea.HeaderOffset < eb.HeaderOffset
		})
	case "reverse":
		sort.SliceStable(idx, func(a, b int) bool { return entries[idx[a]].HeaderOffset > entries[idx[b]].HeaderOffset })
	default:
		sort.SliceStable(idx, func(a, b int) bool { return entries[idx[a]].HeaderOffset < entries[idx[b]].HeaderOffset })
	}
	return idx
}

func runZip(j *job) (*Result, error) {
	info := j.info
	z := &zipRunner{j: j, path: info.Path, gob: j.gobbling(), events: make(chan struct{}, 1), inflight: map[*flight]struct{}{}}
	z.res = &Result{Strategy: info.Plan.Strategy}
	z.durable = z.gob || j.opts.DeleteArchive
	if !z.gob && info.Plan.Strategy != StratOther {
		z.res.Strategy = StratNormal
	}
	z.cluster = info.Drive.Cluster
	z.margin = j.opts.Margin
	if z.margin <= 0 {
		z.margin = info.Plan.Margin
	}

	resumed := info.plan != nil
	if resumed {
		z.plan, z.st = info.plan, info.log
		j.opts.OutDir = z.plan.OutDir // finished files already live there
		z.gob, z.durable = true, true
		z.res.Strategy = z.plan.Strategy
	} else {
		a := info.zip
		z.plan = &zipPlan{
			Version: journalVersion, Archive: filepath.Base(info.Path), OriginalSize: info.ArchiveBytes,
			Strategy: info.Plan.Strategy, OutDir: j.opts.OutDir, CDStart: a.CDStart,
			Entries: a.Entries, Created: time.Now(),
		}
		z.plan.Order = makeOrder(a.Entries, info.Plan.Order)
		z.st = &logState{done: map[int]bool{}, streaming: map[int]bool{}}
	}
	entries := z.plan.Entries

	flag := os.O_RDONLY
	if z.gob {
		flag = os.O_RDWR
	}
	f, err := os.OpenFile(z.path, flag, 0)
	if err != nil {
		e := openError(err, z.path).(*Error)
		e.ArchiveIntact, e.Resumable = !resumed, resumed
		return nil, e
	}
	z.f = f
	defer func() {
		if z.f != nil {
			z.f.Close()
		}
	}()

	// What's left to do.
	var todo []*zipr.Entry
	var lost []*zipr.Entry
	for _, e := range entries {
		switch {
		case z.st.done[e.Index]:
			if !e.IsDir && !e.IsLink {
				j.files.Add(1)
			}
		case z.st.streaming[e.Index]:
			lost = append(lost, e) // was being streamed when interrupted
		default:
			todo = append(todo, e)
		}
	}

	if z.gob {
		dir := journalDir(z.path)
		if !resumed {
			if err := writePlan(dir, z.plan); err != nil {
				return nil, &Error{Kind: KindIO, Msg: "can't write Gobble's resume data next to the archive", Err: err, ArchiveIntact: true}
			}
		}
		if z.jl, err = openLog(dir); err != nil {
			return nil, &Error{Kind: KindIO, Msg: "can't write Gobble's resume data next to the archive", Err: err, ArchiveIntact: !resumed}
		}
		defer z.jl.close()
		if z.plan.Strategy == StratPunch {
			if err := platform.MakeSparse(f); err != nil {
				return nil, &Error{Kind: KindIO, Msg: "this drive refused to make the archive sparse", Err: err, ArchiveIntact: !resumed, Resumable: resumed}
			}
		}
		st, _ := f.Stat()
		z.fr = newZipFreer(f, z.plan.Strategy, entries, z.plan.CDStart, st.Size())
		z.fr.onFree = j.hooks.OnFree
		// Finish any freeing an interrupted run didn't get to (harmless if done).
		var doneIdx []int
		for i := range z.st.done {
			doneIdx = append(doneIdx, i)
		}
		if err := z.fr.release(z.fr.markDone(doneIdx)); err != nil {
			return nil, ioError(err, z.path, false, true)
		}
		j.archiveLeft = func() int64 {
			if n, err := platform.Allocated(z.path); err == nil {
				return n
			}
			return z.fr.left()
		}
	} else {
		j.archiveLeft = func() int64 { return info.ArchiveBytes }
	}

	j.onDiskFull = func() {
		z.pressure.Store(true) // commit and free everything finished
		z.signal()
		if z.gob {
			z.commitMu.Lock()
			z.f.Sync()
			z.commitMu.Unlock()
		}
	}

	intact := func() bool { return !resumed && (z.fr == nil || z.fr.freed == 0) }

	// Check the password straight away, before reading gigabytes.
	if err := z.checkPassword(todo); err != nil {
		return nil, err
	}
	if j.opts.Verify && !z.st.verified {
		if err := z.verify(todo); err != nil {
			e := zipErr(err, "")
			e.ArchiveIntact, e.Resumable = intact(), z.gob
			return nil, e
		}
		if z.jl != nil {
			if err := z.jl.append("V", nil); err != nil {
				return nil, ioError(err, "", intact(), true)
			}
		}
	}

	var remaining int64
	for _, e := range todo {
		remaining += e.USize
	}
	j.setPhase("extract", remaining)
	j.written.Store(0)

	err = z.extractAll(todo, lost)
	if err != nil {
		var e *Error
		if errors.Is(err, context.Canceled) {
			e = &Error{Kind: KindCancelled, Msg: "stopped"}
		} else {
			e = zipErr(err, "")
		}
		e.ArchiveIntact = intact()
		e.Resumable = z.gob
		return z.res, e
	}

	// Everything is out and committed: remove the archive.
	j.setPhase("finish", 0)
	z.res.Bytes = j.written.Load()
	if z.gob || j.opts.DeleteArchive {
		z.f.Close()
		z.f = nil
		if err := os.Remove(z.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return z.res, ioError(err, z.path, false, false)
		}
		z.res.ArchiveDeleted = true
		if z.gob {
			z.jl.close()
			os.RemoveAll(journalDir(z.path))
		}
	}
	z.res.Files = int(j.files.Load())
	return z.res, nil
}

func zipErr(err error, file string) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	var fe *fileErr
	if errors.As(err, &fe) {
		file = fe.name
		err = fe.err
	}
	switch {
	case errors.Is(err, zipr.ErrPassword), errors.Is(err, zipr.ErrAuthentication):
		return &Error{Kind: KindPassword, Msg: "wrong password", File: file, Err: err}
	case errors.Is(err, zipr.ErrNeedPassword):
		return &Error{Kind: KindPassword, Msg: "this archive is password protected", File: file, Err: err}
	case errors.Is(err, zipr.ErrUnsupported):
		return &Error{Kind: KindFormat, Msg: "uses a compression method Gobble can't read", File: file, Err: err}
	case errors.Is(err, context.Canceled):
		return &Error{Kind: KindCancelled, Msg: "stopped", File: file, Err: err}
	}
	var re *readError
	if errors.As(err, &re) || errors.Is(err, zipr.ErrChecksum) || errors.Is(err, zipr.ErrSizeMismatch) || errors.Is(err, zipr.ErrFormat) {
		return &Error{Kind: KindDamaged, Msg: "the archive is damaged (a file failed its checksum)", File: file, Err: err}
	}
	return ioError(err, file, false, false)
}

type fileErr struct {
	name string
	err  error
}

func (f *fileErr) Error() string { return f.name + ": " + f.err.Error() }
func (f *fileErr) Unwrap() error { return f.err }

func (z *zipRunner) checkPassword(todo []*zipr.Entry) error {
	for _, e := range todo {
		if !e.Encrypted || e.IsDir || e.IsLink {
			continue
		}
		off, err := zipr.LocalDataOffset(z.f, e)
		if err != nil {
			return zipErr(err, e.Name)
		}
		rc, err := zipr.Open(z.f, e, off, z.j.opts.Password, nil)
		if err != nil {
			ee := zipErr(err, "")
			ee.ArchiveIntact = true
			return ee
		}
		rc.Close()
		return nil
	}
	return nil
}

// verify decodes every remaining entry without writing anything, so a damaged
// archive or wrong password is found before a single byte is freed.
func (z *zipRunner) verify(todo []*zipr.Entry) error {
	j := z.j
	var total int64
	for _, e := range todo {
		total += e.USize
	}
	j.setPhase("verify", total)
	ctx, cancel := context.WithCancel(j.ctx)
	defer cancel()
	ch := make(chan *zipr.Entry)
	var firstErr error
	var once sync.Once
	fail := func(err error) { once.Do(func() { firstErr = err; cancel() }) }
	var wg sync.WaitGroup
	for w := 0; w < j.opts.Workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			bp := bufPool.Get().(*[]byte)
			defer bufPool.Put(bp)
			for e := range ch {
				if ctx.Err() != nil {
					continue
				}
				j.current.Store(e.Name)
				off, err := zipr.LocalDataOffset(z.f, e)
				if err != nil {
					fail(&fileErr{e.Name, err})
					continue
				}
				rc, err := zipr.Open(z.f, e, off, j.opts.Password, nil)
				if err != nil {
					fail(&fileErr{e.Name, err})
					continue
				}
				for {
					if err := j.ctrl.wait(ctx); err != nil {
						break
					}
					n, err := rc.Read(*bp)
					j.done.Add(int64(n))
					if err == io.EOF {
						break
					}
					if err != nil {
						fail(&fileErr{e.Name, &readError{err}})
						break
					}
				}
				rc.Close()
			}
		}()
	}
	for _, e := range todo {
		if e.IsDir || e.IsLink {
			continue
		}
		select {
		case ch <- e:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
	}
	close(ch)
	wg.Wait()
	if firstErr != nil {
		return firstErr
	}
	return j.ctx.Err()
}

func (z *zipRunner) signal() {
	select {
	case z.events <- struct{}{}:
	default:
	}
}

func (z *zipRunner) reserved() (int64, int) {
	z.mu.Lock()
	defer z.mu.Unlock()
	var r int64
	for fl := range z.inflight {
		if left := fl.need - fl.written.Load(); left > 0 {
			r += left
		}
	}
	return r, len(z.inflight)
}

func (z *zipRunner) extractAll(todo []*zipr.Entry, lost []*zipr.Entry) error {
	j := z.j
	results := make(chan zipDone, 1024)

	commitDone := make(chan error, 1)
	go func() { commitDone <- z.commitLoop(results) }()

	send := func(d zipDone) {
		z.pending.Add(1)
		results <- d
	}

	// Files that were mid-way through the last-resort mode when a previous
	// run was interrupted can't be recovered: report and move on.
	for _, e := range lost {
		if p, ok := j.outPath(e.Name); ok {
			os.Remove(p)
		}
		z.res.Lost = append(z.res.Lost, e.Name)
		send(zipDone{e: e, synced: true, at: time.Now(), lost: true})
	}

	type task struct {
		e  *zipr.Entry
		fl *flight
	}
	// Syncers flush finished files to disk in parallel, so extraction never
	// waits for the drive. Until a file is flushed its archive space isn't freed.
	syncCh := make(chan zipDone, 4096)
	var syncWG sync.WaitGroup
	for i := 0; i < syncers; i++ {
		syncWG.Add(1)
		go func() {
			defer syncWG.Done()
			for d := range syncCh {
				if err := syncPath(d.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
					d.err = &fileErr{d.e.Name, err}
				}
				d.synced = true
				results <- d
				z.signal()
			}
		}()
	}

	taskCh := make(chan task)
	var wg sync.WaitGroup
	for w := 0; w < j.opts.Workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for t := range taskCh {
				d := z.extractOne(t.e, t.fl)
				z.mu.Lock()
				delete(z.inflight, t.fl)
				z.mu.Unlock()
				if d.err == nil && !d.synced && d.e.USize >= 1<<20 {
					z.pending.Add(1)
					syncCh <- d
				} else {
					send(d)
				}
				z.signal()
			}
		}()
	}

	order := z.plan.Order
	byIndex := map[int]*zipr.Entry{}
	for _, e := range todo {
		byIndex[e.Index] = e
	}
	var admitErr error
admit:
	for _, idx := range order {
		e, ok := byIndex[idx]
		if !ok {
			continue
		}
		if err := j.ctx.Err(); err != nil {
			break
		}
		if e.IsDir {
			if p, ok := j.outPath(e.Name); ok {
				os.MkdirAll(p, 0o755)
				z.res.Dirs++
			}
			send(zipDone{e: e, synced: true, at: time.Now()})
			continue
		}
		if e.IsLink {
			send(zipDone{e: e, synced: true, at: time.Now(), skipped: e.Name})
			continue
		}
		if _, ok := j.outPath(e.Name); !ok {
			send(zipDone{e: e, synced: true, at: time.Now(), skipped: e.Name})
			continue
		}
		need := platform.RoundUp(e.USize, z.cluster)
		if e.USize == 0 {
			need = 0
		}
		var stuckSince time.Time
		for {
			if err := j.ctrl.wait(j.ctx); err != nil {
				break admit
			}
			free, err := j.free()
			if err != nil {
				admitErr = err
				break admit
			}
			res, n := z.reserved()
			avail := free - z.margin - res
			if n < j.opts.Workers && need <= avail {
				fl := &flight{need: need}
				z.mu.Lock()
				z.inflight[fl] = struct{}{}
				z.mu.Unlock()
				select {
				case taskCh <- task{e, fl}:
				case <-j.ctx.Done():
					break admit
				}
				break
			}
			if need > avail {
				z.pressure.Store(true)
				if n == 0 && z.pending.Load() == 0 {
					// Nothing running and nothing waiting to be freed. Drives
					// can take a few seconds to report space just given back
					// (exFAT especially), so give them that before deciding.
					if stuckSince.IsZero() {
						stuckSince = time.Now()
						if z.gob {
							z.commitMu.Lock()
							z.f.Sync()
							z.commitMu.Unlock()
						}
					}
					if time.Since(stuckSince) < settleTime {
						select {
						case <-time.After(250 * time.Millisecond):
						case <-j.ctx.Done():
							break admit
						}
						continue
					}
					// Still short: this file alone is bigger than the space left.
					if z.gob && z.plan.Strategy == StratPunch && j.opts.AllowStreaming {
						if err := z.streamOne(e, send); err != nil {
							admitErr = err
							break admit
						}
						break
					}
					admitErr = &Error{Kind: KindSpace, File: e.Name,
						Msg: fmt.Sprintf("not enough free space for this file: needs %s more", humanBytes(need-avail))}
					break admit
				}
			}
			stuckSince = time.Time{}
			select {
			case <-z.events:
			case <-time.After(150 * time.Millisecond):
			case <-j.ctx.Done():
				break admit
			}
		}
	}
	close(taskCh)
	wg.Wait()
	close(syncCh)
	syncWG.Wait()
	close(results)
	commitErr := <-commitDone
	switch {
	case admitErr != nil:
		return admitErr
	case commitErr != nil:
		return commitErr
	}
	return j.ctx.Err()
}

func createOut(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil && errors.Is(err, fs.ErrPermission) {
		// a read-only file left by a previous run
		os.Chmod(path, 0o644)
		f, err = os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	}
	return f, err
}

func (z *zipRunner) extractOne(e *zipr.Entry, fl *flight) zipDone {
	j := z.j
	path, _ := j.outPath(e.Name)
	j.current.Store(e.Name)
	fail := func(err error) zipDone {
		return zipDone{e: e, err: &fileErr{e.Name, err}}
	}
	off, err := zipr.LocalDataOffset(z.f, e)
	if err != nil {
		return fail(&readError{err})
	}
	rc, err := zipr.Open(z.f, e, off, j.opts.Password, nil)
	if err != nil {
		return fail(err)
	}
	defer rc.Close()
	out, err := createOut(path)
	if err != nil {
		return fail(err)
	}
	bp := bufPool.Get().(*[]byte)
	defer bufPool.Put(bp)
	// Count bytes as written only once they are, so the scheduler never
	// under-reserves space for a file that's still being written.
	_, err = j.copyOut(out, rc, *bp, nil, func(n int) { fl.written.Add(int64(n)) })
	// Flushing to disk happens off the extraction path (see syncers), and
	// only when the archive will be freed or deleted.
	synced := !z.durable
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(path)
		return fail(err)
	}
	if !e.Modified.IsZero() {
		os.Chtimes(path, e.Modified, e.Modified)
	}
	j.files.Add(1)
	return zipDone{e: e, path: path, synced: synced, at: time.Now(), file: true}
}

type consumed struct{ n atomic.Int64 }

func (c *consumed) Consumed(n int64) { c.n.Store(n) }

// streamOne extracts a file that is bigger than the free space by freeing its
// compressed data behind the read position. If this is interrupted the file
// can't be recovered, which is why it only runs when allowed.
func (z *zipRunner) streamOne(e *zipr.Entry, send func(zipDone)) error {
	j := z.j
	j.streaming.Store(true)
	defer j.streaming.Store(false)
	path, _ := j.outPath(e.Name)
	j.current.Store(e.Name)
	if err := z.jl.append("S", []int{e.Index}); err != nil {
		return err
	}
	off, err := zipr.LocalDataOffset(z.f, e)
	if err != nil {
		return &fileErr{e.Name, &readError{err}}
	}
	cnt := &consumed{}
	rc, err := zipr.Open(z.f, e, off, j.opts.Password, cnt)
	if err != nil {
		return &fileErr{e.Name, err}
	}
	defer rc.Close()
	out, err := createOut(path)
	if err != nil {
		return &fileErr{e.Name, err}
	}
	var sincePunch int64
	punch := func() error {
		if err := out.Sync(); err != nil {
			return err
		}
		// Bytes already read are in memory; keep a little slack anyway.
		upTo := off + cnt.n.Load() - (1 << 20)
		z.commitMu.Lock()
		err := z.fr.streamPunch(e.Index, upTo)
		z.commitMu.Unlock()
		sincePunch = 0
		if j.hooks.OnFree != nil {
			j.hooks.OnFree()
		}
		return err
	}
	bp := bufPool.Get().(*[]byte)
	defer bufPool.Put(bp)
	_, err = j.copyOut(out, rc, *bp, func(n int) error {
		sincePunch += int64(n)
		free, err := j.free()
		if err != nil {
			return err
		}
		if free-z.margin < int64(n)+z.cluster || sincePunch >= streamChunk {
			if err := punch(); err != nil {
				return err
			}
			if free, err = j.free(); err != nil {
				return err
			}
			if free-z.margin < int64(n) {
				return &Error{Kind: KindSpace, File: e.Name, Msg: "not enough free space even while freeing this file's own data"}
			}
		}
		return nil
	})
	if err == nil {
		err = out.Sync()
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(path)
		return &fileErr{e.Name, err}
	}
	if !e.Modified.IsZero() {
		os.Chtimes(path, e.Modified, e.Modified)
	}
	j.files.Add(1)
	send(zipDone{e: e, path: path, synced: true, at: time.Now(), file: true})
	return nil
}

// syncers is how many files are flushed to disk at once.
const syncers = 4

// syncAll flushes files to disk, several at a time.
func syncAll(ds []zipDone) error {
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		first error
		sem   = make(chan struct{}, 8)
	)
	for _, d := range ds {
		wg.Add(1)
		sem <- struct{}{}
		go func(d zipDone) {
			defer func() { <-sem; wg.Done() }()
			if err := syncPath(d.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				mu.Lock()
				if first == nil {
					first = &fileErr{d.e.Name, err}
				}
				mu.Unlock()
			}
		}(d)
	}
	wg.Wait()
	return first
}

func syncPath(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// commitLoop records finished entries in the journal and then frees their
// archive regions, in batches.
func (z *zipRunner) commitLoop(results <-chan zipDone) error {
	j := z.j
	var pending []zipDone
	var firstErr error
	var pendingRegion int64
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()

	flush := func(force bool) error {
		if len(pending) == 0 {
			return nil
		}
		now := time.Now()
		urgent := force || z.pressure.Load()
		var ready, keep []zipDone
		for _, d := range pending {
			// Small files skip an explicit flush; their space is only freed
			// once Windows has had time to write them out, or after syncing.
			if d.synced || urgent || now.Sub(d.at) > 1500*time.Millisecond {
				ready = append(ready, d)
			} else {
				keep = append(keep, d)
			}
		}
		if len(ready) == 0 {
			return nil
		}
		if urgent {
			var todo []zipDone
			for _, d := range ready {
				if !d.synced && d.path != "" {
					todo = append(todo, d)
				}
			}
			if err := syncAll(todo); err != nil {
				return err
			}
		}
		idx := make([]int, len(ready))
		for i, d := range ready {
			idx[i] = d.e.Index
			if d.skipped != "" {
				z.res.Skipped = append(z.res.Skipped, d.skipped)
			}
		}
		if z.jl != nil {
			if err := z.jl.append("D", idx); err != nil {
				return err
			}
		}
		if z.fr != nil {
			z.commitMu.Lock()
			err := z.fr.release(z.fr.markDone(idx))
			z.commitMu.Unlock()
			if err != nil {
				return err
			}
		}
		pending = keep
		pendingRegion = 0
		for _, d := range keep {
			pendingRegion += d.e.RegionEnd - d.e.HeaderOffset
		}
		z.pending.Add(-int64(len(ready)))
		z.pressure.Store(false)
		z.signal()
		return nil
	}

	for {
		select {
		case d, ok := <-results:
			if !ok {
				if err := flush(true); err != nil && firstErr == nil {
					firstErr = err
				}
				return firstErr
			}
			if d.err != nil {
				z.pending.Add(-1)
				if firstErr == nil && !errors.Is(d.err, context.Canceled) {
					firstErr = d.err
					j.cancel()
				}
				continue
			}
			pending = append(pending, d)
			pendingRegion += d.e.RegionEnd - d.e.HeaderOffset
			if pendingRegion >= 32<<20 || len(pending) >= 4096 || z.pressure.Load() {
				if err := flush(false); err != nil && firstErr == nil {
					firstErr = err
					j.cancel()
				}
			}
		case <-tick.C:
			if err := flush(false); err != nil && firstErr == nil {
				firstErr = err
				j.cancel()
			}
		}
	}
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}
