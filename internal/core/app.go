// Package core is the API the Gobble window talks to (bound by Wails on
// Windows, served over HTTP by cmd/devserver for development).
package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/HisokaDrip/Gobble/internal/engine"
	"github.com/HisokaDrip/Gobble/internal/platform"
)

// Version is shown in the window and stamped into the exe.
const Version = "1.0.2"

// Host is what the window provides to the app.
type Host struct {
	Emit       func(event string, data any)
	PickFile   func(title string) (string, error)
	PickFolder func(title, start string) (string, error)
	Quit       func()
}

// App is bound to the frontend; exported methods are callable from JS.
type App struct {
	host *Host

	mu        sync.Mutex
	infos     map[string]*engine.Info
	running   bool
	cancel    context.CancelFunc
	ctrl      *engine.Control
	quitAfter bool
	startArg  string

	runName, runKind string

	// WriteDelay slows extraction down (dev server demos only).
	WriteDelay time.Duration
}

func New(host *Host) *App {
	return &App{host: host, infos: map[string]*engine.Info{}}
}

// OpenOnStart remembers an archive passed on the command line ("Open with
// Gobble", or a file dropped onto the exe) so the window opens it.
func (a *App) OpenOnStart(args []string) {
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			continue
		}
		if st, err := os.Stat(arg); err == nil && !st.IsDir() {
			a.startArg = arg
			return
		}
	}
}

// Hello returns startup info.
func (a *App) Hello() map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	return map[string]any{"version": Version, "os": runtime.GOOS, "open": a.startArg, "running": a.running, "runName": a.runName, "runKind": a.runKind}
}

// PickArchive shows the open-file dialog.
func (a *App) PickArchive() string {
	p, err := a.host.PickFile("Choose a .zip or .rar to extract")
	if err != nil {
		return ""
	}
	return p
}

// ScreenReader reports whether a screen reader is running, so the window
// knows whether to announce through it or speak with the Windows voice.
func (a *App) ScreenReader() bool { return platform.ScreenReaderOn() }

// Speak reads text aloud with the Windows voice; false if there's no voice.
func (a *App) Speak(text string) bool { return platform.Speak(text) }

// FolderResult is the outcome of choosing or typing an output folder. Path is
// empty when the person cancelled; Error is a sentence to show them.
type FolderResult struct {
	Path  string `json:"path"`
	Error string `json:"error"`
}

// PickFolder shows the folder dialog. It opens at current if that exists,
// otherwise at its closest existing parent (the suggested folder usually
// doesn't exist yet, and the Windows dialog refuses to open at a missing one).
// An empty folder is used as is; otherwise the files go into a new folder
// named after the archive inside it.
func (a *App) PickFolder(current, archive string) FolderResult {
	start := nearestDir(current)
	p, err := a.host.PickFolder("Extract to…", start)
	if err != nil && start != "" {
		p, err = a.host.PickFolder("Extract to…", "")
	}
	if err != nil {
		return FolderResult{Error: "The folder window couldn't open (" + err.Error() + "). Type the folder's path in the box instead."}
	}
	if p == "" {
		return FolderResult{}
	}
	return FolderResult{Path: chooseOutDir(filepath.Clean(p), archive)}
}

// CheckFolder validates a folder path typed by the person. The folder may not
// exist yet; it's created when extraction starts.
func (a *App) CheckFolder(input string) FolderResult {
	return checkFolder(input)
}

func checkFolder(input string) FolderResult {
	p := strings.TrimSpace(strings.Trim(strings.TrimSpace(input), `"`))
	if p == "" {
		return FolderResult{Error: "Type the folder to extract to."}
	}
	if !filepath.IsAbs(p) {
		return FolderResult{Error: `Type the full path, starting with the drive, like D:\Games\My Game`}
	}
	p = filepath.Clean(p)
	vol := filepath.VolumeName(p)
	for _, part := range strings.Split(filepath.ToSlash(p[len(vol):]), "/") {
		if strings.ContainsAny(part, `<>:"|?*`) {
			return FolderResult{Error: `Folder names can't contain any of these: < > : " | ? *`}
		}
	}
	if st, err := os.Stat(p); err == nil && !st.IsDir() {
		return FolderResult{Error: "That's a file, not a folder."}
	}
	if nearestDir(p) == "" {
		return FolderResult{Error: "That drive can't be found."}
	}
	return FolderResult{Path: p}
}

// nearestDir returns p or its closest parent that exists as a folder.
func nearestDir(p string) string {
	if p == "" {
		return ""
	}
	p = filepath.Clean(p)
	for {
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			return p
		}
		parent := filepath.Dir(p)
		if parent == p {
			return ""
		}
		p = parent
	}
}

// chooseOutDir turns a folder picked in the dialog into the extraction folder.
func chooseOutDir(picked, archive string) string {
	stem := engine.ArchiveStem(archive)
	if archive == "" || strings.EqualFold(filepath.Base(picked), stem) || engine.FolderState(picked) != engine.FolderHasFiles {
		return picked
	}
	return engine.UniqueDir(filepath.Join(picked, stem))
}

// AnalyzeResult carries either the analysis or a friendly error.
type AnalyzeResult struct {
	Info  *engine.Info  `json:"info"`
	Error *engine.Error `json:"error"`
}

func asError(err error) *engine.Error {
	if err == nil {
		return nil
	}
	var e *engine.Error
	if errors.As(err, &e) {
		return e
	}
	return &engine.Error{Kind: engine.KindIO, Msg: err.Error()}
}

// Analyze inspects an archive and returns the space plan.
func (a *App) Analyze(path, password, outDir string) AnalyzeResult {
	path = strings.Trim(strings.TrimSpace(path), `"`)
	if path == "" {
		return AnalyzeResult{Error: &engine.Error{Kind: engine.KindIO, Msg: "no file chosen"}}
	}
	info, err := engine.Analyze(path, password, outDir)
	if err != nil {
		return AnalyzeResult{Error: asError(err)}
	}
	a.mu.Lock()
	a.infos[info.Path] = info
	a.mu.Unlock()
	return AnalyzeResult{Info: info}
}

// DoneEvent is emitted when a job finishes, fails or is stopped.
type DoneEvent struct {
	Result *engine.Result `json:"result"`
	Error  *engine.Error  `json:"error"`
}

// StartResult reports whether the job started.
type StartResult struct {
	Error *engine.Error `json:"error"`
}

// Start begins extraction in the background. Progress arrives as "progress"
// events and the outcome as a "done" event. (It returns a struct rather than
// an error so a nil result is never mistaken for a failure by the bridge.)
func (a *App) Start(opts engine.Options) StartResult {
	a.mu.Lock()
	if a.running {
		a.mu.Unlock()
		return StartResult{&engine.Error{Kind: engine.KindIO, Msg: "already extracting"}}
	}
	info := a.infos[opts.Archive]
	a.mu.Unlock()
	if info == nil || info.Kind == "rar" && opts.Password != "" || info.OutDir != opts.OutDir && opts.OutDir != "" && info.Resume == nil {
		res := a.Analyze(opts.Archive, opts.Password, opts.OutDir)
		if res.Error != nil {
			return StartResult{res.Error}
		}
		info = res.Info
	}
	ctx, cancel := context.WithCancel(context.Background())
	ctrl := engine.NewControl()
	a.mu.Lock()
	a.running, a.cancel, a.ctrl = true, cancel, ctrl
	a.runName, a.runKind = info.Name, info.Kind
	a.mu.Unlock()

	go func() {
		res, err := engine.Run(ctx, info, opts, engine.Hooks{
			Progress: func(p engine.Progress) { a.host.Emit("progress", p) },
			OnWrite: func() {
				if a.WriteDelay > 0 {
					time.Sleep(a.WriteDelay)
				}
			},
		}, ctrl)
		cancel()
		a.mu.Lock()
		a.running, a.cancel, a.ctrl = false, nil, nil
		delete(a.infos, info.Path)
		quit := a.quitAfter
		a.mu.Unlock()
		a.host.Emit("done", DoneEvent{Result: res, Error: asError(err)})
		if quit && a.host.Quit != nil {
			a.host.Quit()
		}
	}()
	return StartResult{}
}

func (a *App) Pause() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ctrl != nil {
		a.ctrl.Pause()
	}
}

func (a *App) Resume() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ctrl != nil {
		a.ctrl.Resume()
	}
}

// Cancel stops the running job (finished files stay; zip jobs can resume).
func (a *App) Cancel() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ctrl != nil {
		a.ctrl.Resume()
	}
	if a.cancel != nil {
		a.cancel()
	}
}

// Running reports whether a job is in progress (used before closing).
func (a *App) Running() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.running
}

// StopAndQuit stops the job and closes the window once it has wound down.
func (a *App) StopAndQuit() {
	a.mu.Lock()
	running := a.running
	a.quitAfter = true
	if a.cancel != nil {
		a.cancel()
	}
	if a.ctrl != nil {
		a.ctrl.Resume()
	}
	a.mu.Unlock()
	if !running && a.host.Quit != nil {
		a.host.Quit()
	}
}

// Reveal opens Explorer at path.
func (a *App) Reveal(path string) {
	if path == "" {
		return
	}
	if _, err := os.Stat(path); err != nil {
		path = filepath.Dir(path)
	}
	platform.Reveal(path)
}

// Drive returns free-space info for the drive holding path.
func (a *App) Drive(path string) *platform.Volume {
	v, err := platform.VolumeOf(path)
	if err != nil {
		return nil
	}
	return &v
}
