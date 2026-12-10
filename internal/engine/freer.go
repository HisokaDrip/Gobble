package engine

import (
	"os"
	"sort"

	"github.com/HisokaDrip/Gobble/internal/platform"
	"github.com/HisokaDrip/Gobble/internal/zipr"
)

// zipFreer tracks which entries are finished and gives their bytes back.
//
// Every entry owns the region from its local header to the next entry's
// header. Finished neighbours merge into runs, and each run is punched as a
// whole so allocation units shared by two small entries are released too.
type zipFreer struct {
	f        *os.File
	strategy string
	sorted   []*zipr.Entry // by HeaderOffset
	pos      map[int]int   // entry index -> position in sorted
	done     []bool
	parent   []int // union-find over finished positions; the root is the run's first position
	endOf    []int // valid at a root: the run's last position
	top      int   // truncate: highest position not finished
	length   int64 // truncate: current file length
	cdStart  int64
	freed    int64 // bytes of regions given back (logical)
	total    int64 // bytes of all regions
	onFree   func()
}

const punchSlack = 2 << 20 // re-punch this much around a new run edge

func newZipFreer(f *os.File, strategy string, entries []*zipr.Entry, cdStart, length int64) *zipFreer {
	z := &zipFreer{f: f, strategy: strategy, cdStart: cdStart, length: length, pos: map[int]int{}}
	z.sorted = append([]*zipr.Entry(nil), entries...)
	sort.SliceStable(z.sorted, func(i, j int) bool { return z.sorted[i].HeaderOffset < z.sorted[j].HeaderOffset })
	n := len(z.sorted)
	z.done = make([]bool, n)
	z.parent = make([]int, n)
	z.endOf = make([]int, n)
	for i, e := range z.sorted {
		z.pos[e.Index] = i
		z.total += e.RegionEnd - e.HeaderOffset
	}
	z.top = n - 1
	return z
}

func (z *zipFreer) regionStart(p int) int64 {
	if p == 0 {
		return 0 // anything before the first entry (e.g. an installer stub) goes too
	}
	return z.sorted[p].HeaderOffset
}

func (z *zipFreer) find(p int) int {
	for z.parent[p] != p {
		z.parent[p] = z.parent[z.parent[p]]
		p = z.parent[p]
	}
	return p
}

// markDone records finished entries without freeing anything yet and
// returns their positions.
func (z *zipFreer) markDone(indices []int) []int {
	var ps []int
	for _, idx := range indices {
		p, ok := z.pos[idx]
		if !ok || z.done[p] {
			continue
		}
		z.done[p] = true
		z.parent[p], z.endOf[p] = p, p
		if p > 0 && z.done[p-1] {
			r := z.find(p - 1)
			z.parent[p] = r
			z.endOf[r] = p
		}
		if p+1 < len(z.done) && z.done[p+1] {
			r := z.find(p)
			right := z.find(p + 1)
			z.parent[right] = r
			z.endOf[r] = z.endOf[right]
		}
		z.freed += z.sorted[p].RegionEnd - z.sorted[p].HeaderOffset
		ps = append(ps, p)
	}
	return ps
}

// release gives back the space of the given positions (already marked done).
func (z *zipFreer) release(ps []int) error {
	if z == nil || len(ps) == 0 {
		return nil
	}
	defer func() {
		if z.onFree != nil {
			z.onFree()
		}
	}()
	if z.strategy == StratTruncate {
		for z.top >= 0 && z.done[z.top] {
			z.top--
		}
		newLen := int64(0)
		if z.top >= 0 {
			newLen = z.sorted[z.top].RegionEnd
		}
		if newLen < z.length {
			if err := platform.Shrink(z.f, newLen); err != nil {
				return err
			}
			z.length = newLen
			return z.f.Sync()
		}
		return nil
	}
	// Punch each new region widened a little into its (finished) neighbours,
	// so allocation units straddling an old run edge are released too.
	type span struct{ lo, hi int64 }
	spans := make([]span, 0, len(ps))
	for _, p := range ps {
		s := z.find(p)
		e := z.endOf[s]
		a, b := z.regionStart(s), z.sorted[e].RegionEnd
		spans = append(spans, span{
			lo: max(a, z.regionStart(p)-punchSlack),
			hi: min(b, z.sorted[p].RegionEnd+punchSlack),
		})
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].lo < spans[j].lo })
	cur := spans[0]
	flush := func(sp span) error {
		if sp.hi > sp.lo {
			return platform.Punch(z.f, sp.lo, sp.hi-sp.lo)
		}
		return nil
	}
	for _, sp := range spans[1:] {
		if sp.lo <= cur.hi {
			cur.hi = max(cur.hi, sp.hi)
			continue
		}
		if err := flush(cur); err != nil {
			return err
		}
		cur = sp
	}
	if err := flush(cur); err != nil {
		return err
	}
	// Commit the change to the file's allocation right away so the drive can
	// reuse the space sooner.
	return z.f.Sync()
}

// left is the archive space still held (logical bytes of unfinished regions).
func (z *zipFreer) left() int64 {
	if z.strategy == StratTruncate {
		return z.length
	}
	return z.total - z.freed
}

// streamPunch frees an entry's data up to upTo while it is still being read
// (the last-resort mode for files larger than the free space).
func (z *zipFreer) streamPunch(idx int, upTo int64) error {
	p, ok := z.pos[idx]
	if !ok || z.strategy != StratPunch {
		return nil
	}
	start := z.regionStart(p)
	if upTo <= start {
		return nil
	}
	return platform.Punch(z.f, start, upTo-start)
}
