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
const Version = "1.0.0"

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

// PickFolder shows the folder dialog.
func (a *App) PickFolder(start string) string {
	p, err := a.host.PickFolder("Extract to…", start)
	if err != nil {
		return ""
	}
	return p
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
