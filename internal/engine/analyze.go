package engine

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/HisokaDrip/Gobble/internal/platform"
	"github.com/HisokaDrip/Gobble/internal/zipr"
	"github.com/nwaples/rardecode/v2"
)

// Info is what Gobble learns about an archive before extracting it.
type Info struct {
	Path         string          `json:"path"`
	Name         string          `json:"name"`
	Kind         string          `json:"kind"` // zip, rar
	Volumes      []string        `json:"volumes"`
	ArchiveBytes int64           `json:"archiveBytes"`
	Files        int             `json:"files"`
	Dirs         int             `json:"dirs"`
	Links        int             `json:"links"`
	Total        int64           `json:"total"`
	Largest      int64           `json:"largest"`
	LargestName  string          `json:"largestName"`
	Encrypted    bool            `json:"encrypted"`
	NeedPassword bool            `json:"needPassword"`
	Solid        bool            `json:"solid"`
	Methods      []string        `json:"methods"`
	Unsupported  []string        `json:"unsupported"`
	Overlapping  bool            `json:"overlapping"`
	Drive        platform.Volume `json:"drive"`
	SameDrive    bool            `json:"sameDrive"`
	OutDir       string          `json:"outDir"`
	OutState     string          `json:"outState"` // FolderNew, FolderEmpty or FolderHasFiles
	Plan         Plan            `json:"plan"`
	Resume       *ResumeInfo     `json:"resume,omitempty"`
	Warnings     []string        `json:"warnings"`

	zip  *zipr.Archive
	plan *zipPlan
	log  *logState
	rar  []rarItem
}

// Plan is the space verdict shown before starting.
type Plan struct {
	Strategy       string `json:"strategy"`
	Free           int64  `json:"free"`
	Margin         int64  `json:"margin"`
	NormalNeed     int64  `json:"normalNeed"` // free space a normal extractor needs
	GobbleNeed     int64  `json:"gobbleNeed"` // free space Gobble needs
	FitsNormal     bool   `json:"fitsNormal"`
	FitsGobble     bool   `json:"fitsGobble"`
	NeedsStreaming bool   `json:"needsStreaming"`
	StreamFiles    int    `json:"streamFiles"`
	Order          string `json:"order"`
	Resumable      bool   `json:"resumable"`
	Note           string `json:"note"`
}

type rarItem struct {
	name   string
	packed int64
	size   int64
	dir    bool
	link   bool
}

var (
	magicRar4 = []byte("Rar!\x1a\x07\x00")
	magicRar5 = []byte("Rar!\x1a\x07\x01\x00")
)

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// Analyze inspects an archive and works out whether (and how) it fits.
func Analyze(path, password, outDir string) (*Info, error) {
	path = FirstVolume(path)
	abs, err := filepath.Abs(path)
	if err == nil {
		path = abs
	}
	info := &Info{Path: path, Name: filepath.Base(path)}

	// An unfinished zip job? Its plan is the source of truth (the archive's
	// own directory may already be gone).
	if ri, p, st := resumeInfo(path); ri != nil {
		info.Kind = "zip"
		info.Resume = ri
		info.plan, info.log = p, st
		if outDir == "" {
			outDir = p.OutDir
		}
		info.OutDir = outDir
		info.OutState = FolderState(outDir)
		info.Volumes = []string{path}
		info.ArchiveBytes = p.OriginalSize
		fillZipStats(info, p.Entries)
		return info, info.planZip(p.Entries, p.CDStart, st.done)
	}

	kind, err := sniff(path)
	if err != nil {
		return nil, err
	}
	info.Kind = kind
	if outDir == "" {
		outDir = DefaultOutDir(path)
	}
	info.OutDir = outDir
	info.OutState = FolderState(outDir)

	switch kind {
	case "zip":
		f, err := os.Open(path)
		if err != nil {
			return nil, openError(err, path)
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return nil, err
		}
		a, err := zipr.Read(f, st.Size())
		if err != nil {
			if fileExists(journalDir(path)) {
				return nil, &Error{Kind: KindFormat, Msg: "this archive was partly extracted by Gobble but its resume data is damaged"}
			}
			return nil, &Error{Kind: KindFormat, Msg: friendlyZipErr(err), Err: err}
		}
		info.zip = a
		info.Volumes = []string{path}
		info.ArchiveBytes = st.Size()
		info.Overlapping = a.Overlapping()
		fillZipStats(info, a.Entries)
		return info, info.planZip(a.Entries, a.CDStart, nil)
	case "rar":
		return info, info.analyzeRar(password)
	}
	return nil, &Error{Kind: KindFormat, Msg: "this file isn't a zip or rar archive"}
}

func friendlyZipErr(err error) string {
	switch {
	case errors.Is(err, zipr.ErrSplit):
		return "this is one part of a split zip (.z01/.zip.001). Join the parts first, or use 7-Zip"
	case errors.Is(err, zipr.ErrStrongCrypt):
		return err.Error()
	}
	return "this zip file is damaged or incomplete (did the download finish?)"
}

func openError(err error, path string) error {
	if platform.IsSharingViolation(err) {
		return &Error{Kind: KindInUse, Msg: "another program is using this file. Close it (or wait for the download to finish) and try again", File: filepath.Base(path), Err: err}
	}
	if errors.Is(err, fs.ErrNotExist) {
		return &Error{Kind: KindIO, Msg: "file not found", File: path, Err: err}
	}
	if errors.Is(err, fs.ErrPermission) {
		return &Error{Kind: KindIO, Msg: "Windows denied access to this file", File: path, Err: err}
	}
	return &Error{Kind: KindIO, Msg: err.Error(), Err: err}
}

func sniff(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", openError(err, path)
	}
	defer f.Close()
	head := make([]byte, 8)
	n, _ := io.ReadFull(f, head)
	head = head[:n]
	switch {
	case bytes.HasPrefix(head, []byte("PK\x03\x04")), bytes.HasPrefix(head, []byte("PK\x05\x06")), bytes.HasPrefix(head, []byte("PK\x07\x08")):
		return "zip", nil
	case bytes.HasPrefix(head, magicRar4), bytes.HasPrefix(head, magicRar5):
		return "rar", nil
	}
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".zip":
		return "zip", nil // e.g. self-extractor stub in front
	case ".rar", ".exe":
		if ext == ".rar" {
			return "rar", nil
		}
	}
	return "", &Error{Kind: KindFormat, Msg: "this file isn't a zip or rar archive"}
}

func fillZipStats(info *Info, entries []*zipr.Entry) {
	methods := map[string]bool{}
	unsupported := map[string]bool{}
	for _, e := range entries {
		switch {
		case e.IsDir:
			info.Dirs++
			continue
		case e.IsLink:
			info.Links++
			continue
		}
		info.Files++
		info.Total += e.USize
		if e.USize > info.Largest {
			info.Largest, info.LargestName = e.USize, e.Name
		}
		if e.Encrypted {
			info.Encrypted = true
		}
		name := zipr.MethodName(e.Method)
		methods[name] = true
		if !zipr.Supported(e.Method) {
			unsupported[name] = true
		}
	}
	for m := range methods {
		info.Methods = append(info.Methods, m)
	}
	for m := range unsupported {
		info.Unsupported = append(info.Unsupported, m)
	}
	sort.Strings(info.Methods)
	sort.Strings(info.Unsupported)
	if info.Links > 0 {
		info.Warnings = append(info.Warnings, fmt.Sprintf("%d shortcut/link entries will be skipped", info.Links))
	}
}

// margin is the free space Gobble always leaves untouched.
func margin(total int64) int64 {
	m := int64(256<<20) + total/100
	if m > 2<<30 {
		m = 2 << 30
	}
	return m
}

func (info *Info) drives() (free int64, err error) {
	vol, err := platform.VolumeOf(info.OutDir)
	if err != nil {
		return 0, err
	}
	info.Drive = vol
	same, err := platform.SameVolume(info.Path, info.OutDir)
	if err != nil {
		return 0, err
	}
	info.SameDrive = same
	return vol.Free, nil
}

type simItem struct {
	need   int64 // disk the extracted file takes
	region int64 // disk freed from the archive afterwards
	off    int64
	idx    int
}

// simulate runs the extraction in the given order on paper and returns the
// most extra space it ever needs (relative to now).
func simulate(items []simItem) int64 {
	var used, peak int64
	for _, it := range items {
		if used+it.need > peak {
			peak = used + it.need
		}
		used += it.need - it.region
		if used > peak {
			peak = used
		}
	}
	return peak
}

const streamChunk = 256 << 20

// simulateStreaming lets entries that don't fit be extracted while freeing
// their own compressed data as it is consumed.
func simulateStreaming(items []simItem, avail int64) (peak int64, streamed int, ok bool) {
	var used int64
	for _, it := range items {
		if used+it.need <= avail {
			peak = max(peak, used+it.need)
		} else {
			grow := it.need - it.region
			if grow < 0 {
				grow = 0
			}
			p := used + grow + streamChunk
			if p > avail {
				return max(peak, p), streamed, false
			}
			peak = max(peak, p)
			streamed++
		}
		used += it.need - it.region
		peak = max(peak, used)
	}
	return peak, streamed, true
}

func (info *Info) planZip(entries []*zipr.Entry, cdStart int64, done map[int]bool) error {
	free, err := info.drives()
	if err != nil {
		return err
	}
	p := &info.Plan
	p.Free = free
	cluster := info.Drive.Cluster
	var items []simItem
	for _, e := range entries {
		if done[e.Index] {
			continue
		}
		it := simItem{region: e.RegionEnd - e.HeaderOffset, off: e.HeaderOffset, idx: e.Index}
		if !e.IsDir && !e.IsLink && e.USize > 0 {
			it.need = platform.RoundUp(e.USize, cluster)
		}
		items = append(items, it)
	}
	var total int64
	for _, it := range items {
		total += it.need
	}
	p.NormalNeed = total
	p.Margin = margin(total)
	avail := free - p.Margin
	p.FitsNormal = avail >= total

	if !info.SameDrive {
		p.Strategy, p.GobbleNeed, p.FitsGobble = StratOther, total, p.FitsNormal
		p.Note = "Extracting to another drive: the archive's space isn't needed, so it is kept (or deleted at the end if you choose)."
		return nil
	}
	if info.Overlapping && info.Resume == nil {
		p.Strategy, p.GobbleNeed, p.FitsGobble = StratNormal, total, p.FitsNormal
		p.Note = "This zip stores files in an unusual overlapping way, so it can't be eaten safely; it needs the normal amount of space."
		return nil
	}
	if len(info.Unsupported) > 0 {
		p.Strategy, p.GobbleNeed, p.FitsGobble = StratNormal, total, false
		p.Note = "Uses a compression method Gobble can't read: " + strings.Join(info.Unsupported, ", ")
		return nil
	}

	byOff := append([]simItem(nil), items...)
	sort.Slice(byOff, func(i, j int) bool { return byOff[i].off < byOff[j].off })
	p.Resumable = true

	sparse := info.Drive.Sparse
	if info.Resume != nil {
		sparse = info.plan.Strategy == StratPunch
	}
	if !sparse {
		// FAT32/exFAT: the only way to shrink a file is from its end.
		rev := make([]simItem, len(byOff))
		for i, it := range byOff {
			rev[len(byOff)-1-i] = it
		}
		p.Strategy, p.Order = StratTruncate, "reverse"
		p.GobbleNeed = simulate(rev)
		p.FitsGobble = p.GobbleNeed <= avail
		if !p.FitsGobble {
			p.Note = fmt.Sprintf("On %s drives Gobble frees the archive from its end, which isn't enough here.", info.Drive.FS)
		}
		return nil
	}

	p.Strategy = StratPunch
	if peak := simulate(byOff); peak <= avail {
		p.Order, p.GobbleNeed, p.FitsGobble = "offset", peak, true
		return nil
	}
	bySize := append([]simItem(nil), items...)
	sort.SliceStable(bySize, func(i, j int) bool {
		if bySize[i].need != bySize[j].need {
			return bySize[i].need > bySize[j].need
		}
		return bySize[i].off < bySize[j].off
	})
	if peak := simulate(bySize); peak <= avail {
		p.Order, p.GobbleNeed, p.FitsGobble = "size", peak, true
		return nil
	}
	peak, streamed, ok := simulateStreaming(bySize, avail)
	p.Order, p.GobbleNeed = "size", peak
	if ok {
		p.FitsGobble, p.NeedsStreaming, p.StreamFiles = true, true, streamed
		p.Note = "Some files are bigger than the free space, so Gobble has to free their compressed data while writing them."
		return nil
	}
	p.GobbleNeed = max(simulate(bySize), peak)
	return nil
}

// --- RAR --------------------------------------------------------------------

// recordFS remembers which volume files rardecode opens.
type recordFS struct{ opened []string }

func (r *recordFS) Open(name string) (fs.File, error) {
	f, err := os.Open(name)
	if err == nil {
		r.opened = append(r.opened, name)
	}
	return f, err
}

func rarErr(err error, path string) error {
	switch {
	case errors.Is(err, rardecode.ErrArchiveEncrypted), errors.Is(err, rardecode.ErrArchivedFileEncrypted):
		return &Error{Kind: KindPassword, Msg: "this archive is password protected", Err: err}
	case errors.Is(err, rardecode.ErrBadPassword):
		return &Error{Kind: KindPassword, Msg: "wrong password", Err: err}
	case errors.Is(err, rardecode.ErrBadFileChecksum):
		return &Error{Kind: KindDamaged, Msg: "checksum mismatch: the archive is damaged", Err: err}
	case errors.Is(err, fs.ErrNotExist):
		return &Error{Kind: KindIO, Msg: "a part of this multi-part archive is missing", Err: err}
	case errors.Is(err, rardecode.ErrUnsupportedDecoder), errors.Is(err, rardecode.ErrUnknownDecoder), errors.Is(err, rardecode.ErrUnknownVersion):
		return &Error{Kind: KindFormat, Msg: "this rar uses a very old format (RAR 1.5) that Gobble can't read; use WinRAR or 7-Zip", Err: err}
	case errors.Is(err, rardecode.ErrUnknownEncryptMethod):
		return &Error{Kind: KindFormat, Msg: "this rar uses an old encryption method Gobble can't read", Err: err}
	case errors.Is(err, rardecode.ErrUnexpectedArcEnd):
		return &Error{Kind: KindDamaged, Msg: "the archive ends early (is a part missing, or did the download finish?)", Err: err}
	case errors.Is(err, io.ErrUnexpectedEOF):
		return &Error{Kind: KindDamaged, Msg: "the archive ends early (is a part missing, or did the download finish?)", Err: err}
	}
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return &Error{Kind: KindDamaged, Msg: "can't read this rar: " + err.Error(), Err: err}
}

func (info *Info) analyzeRar(password string) error {
	rec := &recordFS{}
	opts := []rardecode.Option{rardecode.FileSystem(rec)}
	if password != "" {
		opts = append(opts, rardecode.Password(password))
	}
	files, err := rardecode.List(info.Path, opts...)
	if err != nil {
		if errors.Is(err, rardecode.ErrArchiveEncrypted) || errors.Is(err, rardecode.ErrBadPassword) {
			info.Encrypted, info.NeedPassword = true, true
			if errors.Is(err, rardecode.ErrBadPassword) {
				return rarErr(err, info.Path)
			}
			for _, v := range dedupe(rec.opened) {
				if st, err := os.Stat(v); err == nil {
					info.ArchiveBytes += st.Size()
				}
			}
			info.Volumes = dedupe(rec.opened)
			_, err := info.drives()
			return err
		}
		return rarErr(err, info.Path)
	}
	info.Volumes = dedupe(rec.opened)
	for _, v := range info.Volumes {
		if st, err := os.Stat(v); err == nil {
			info.ArchiveBytes += st.Size()
		}
	}
	var packed int64
	for _, f := range files {
		it := rarItem{name: f.Name, packed: f.PackedSize, size: f.UnPackedSize, dir: f.IsDir, link: f.LinkType != 0}
		info.rar = append(info.rar, it)
		switch {
		case f.IsDir:
			info.Dirs++
			continue
		case it.link:
			info.Links++
			continue
		}
		info.Files++
		info.Total += f.UnPackedSize
		packed += f.PackedSize
		if f.UnPackedSize > info.Largest {
			info.Largest, info.LargestName = f.UnPackedSize, f.Name
		}
		if f.Encrypted {
			info.Encrypted = true
		}
		if f.Solid {
			info.Solid = true
		}
		if f.HeaderEncrypted {
			info.Encrypted = true
		}
	}
	if info.Links > 0 {
		info.Warnings = append(info.Warnings, fmt.Sprintf("%d link entries will be skipped", info.Links))
	}
	info.Methods = []string{"RAR"}
	return info.planRar()
}

func dedupe(s []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range s {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

func (info *Info) planRar() error {
	free, err := info.drives()
	if err != nil {
		return err
	}
	p := &info.Plan
	p.Free = free
	cluster := info.Drive.Cluster
	var total, packedSum int64
	for _, it := range info.rar {
		if !it.dir && !it.link {
			total += platform.RoundUp(it.size, cluster)
			packedSum += it.packed
		}
	}
	p.NormalNeed = total
	p.Margin = margin(total)
	avail := free - p.Margin
	p.FitsNormal = avail >= total
	multi := len(info.Volumes) > 1

	switch {
	case !info.SameDrive:
		p.Strategy, p.GobbleNeed, p.FitsGobble = StratOther, total, p.FitsNormal
		p.Note = "Extracting to another drive: the archive's space isn't needed, so it is kept (or deleted at the end if you choose)."
		return nil
	case info.Drive.Sparse:
		p.Strategy = StratPunch
	case multi:
		p.Strategy = StratVolumes
	default:
		p.Strategy, p.GobbleNeed, p.FitsGobble = StratNormal, total, p.FitsNormal
		p.Note = fmt.Sprintf("A single-part rar can't be eaten on a %s drive; it needs the normal amount of space.", info.Drive.FS)
		return nil
	}

	// Walk the archive in 64 MB steps: as data is read, the output grows and
	// (with punching) the consumed part of the archive is freed; without
	// punching, a whole part is freed once it has been read.
	scale := 1.0
	if packedSum > 0 {
		scale = float64(info.ArchiveBytes) / float64(packedSum)
	}
	var volEnds []int64
	var acc int64
	for _, v := range info.Volumes {
		if st, err := os.Stat(v); err == nil {
			acc += st.Size()
		}
		volEnds = append(volEnds, acc)
	}
	freedAt := func(pos int64) int64 {
		if p.Strategy == StratPunch {
			return max(0, pos-int64(4<<20))
		}
		var freed, start int64
		for _, end := range volEnds {
			if end <= pos {
				freed += end - start
			}
			start = end
		}
		return freed
	}
	var pos, out, peak int64
	const step = 64 << 20
	for _, it := range info.rar {
		if it.dir || it.link {
			continue
		}
		c := int64(float64(it.packed) * scale)
		u := platform.RoundUp(it.size, cluster)
		steps := max(1, max(c, u)/step)
		for s := int64(1); s <= steps; s++ {
			curPos := pos + c*s/steps
			curOut := out + u*s/steps
			peak = max(peak, curOut-freedAt(curPos))
		}
		pos += c
		out += u
	}
	p.GobbleNeed = peak + 64<<20
	p.FitsGobble = p.GobbleNeed <= avail
	p.Resumable = false
	p.Note = "Rar archives can't be resumed if interrupted: keep the PC on until it finishes."
	return nil
}
