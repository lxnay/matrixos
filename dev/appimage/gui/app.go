package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

// App exposes backend methods to the Wails v2 frontend.
type App struct {
	mu      sync.Mutex
	ctx     context.Context
	closed  bool
	assets  AssetPaths
	runner  *Stage0Runner
	flasher *FlashRunner
	testVM  *TestVMRunner
	emitFn  func(context.Context, string, ...any)
	wg      sync.WaitGroup
}

// OutputImages groups bootable images, flashable images, and non-OS USB/EFI drives.
type OutputImages struct {
	Bootable  []ArtifactInfo `json:"bootable"`
	Flashable []ArtifactInfo `json:"flashable"`
	Disks     []BootableDisk `json:"disks"`
}

// StatusSnapshot reports live execution state to the UI.
type StatusSnapshot struct {
	Running bool   `json:"running"`
	Action  string `json:"action"`
}

// ConfigLoadResult distinguishes canceling the file dialog from loading a file.
type ConfigLoadResult struct {
	Loaded bool          `json:"loaded"`
	Path   string        `json:"path,omitempty"`
	Config BuilderConfig `json:"config"`
}

// NewApp constructs the Wails App with resolved Stage 0 runtime assets.
func NewApp() *App {
	assets := ResolveAssets()
	return &App{
		assets:  assets,
		runner:  NewStage0Runner(assets),
		flasher: &FlashRunner{},
		testVM:  NewTestVMRunner(assets),
		emitFn:  wailsRuntime.EventsEmit,
	}
}

func (a *App) getCtx() context.Context {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.ctx
}

func (a *App) emit(event string, data ...any) {
	if ctx := a.getCtx(); ctx != nil && a.emitFn != nil {
		a.emitFn(ctx, event, data...)
	}
}

func (a *App) startup(ctx context.Context) {
	a.mu.Lock()
	a.ctx = ctx
	a.mu.Unlock()
}

func (a *App) shutdown(_ context.Context) {
	a.mu.Lock()
	a.closed = true
	a.mu.Unlock()
	a.StopBuild()
	a.StopFlash()
	a.StopTestVM()
	a.wg.Wait()
}

// Preflight checks KVM, QEMU, Stage 0 assets, and host resources.
func (a *App) Preflight() PreflightResult {
	return PreflightCheck(a.assets)
}

// DefaultConfig returns default matrixOS Builder settings.
func (a *App) DefaultConfig() BuilderConfig {
	return DefaultConfig()
}

// ListFlavors returns available seed flavors discovered from localRepoPath, a
// detected host checkout, or the embedded repo snapshot.
func (a *App) ListFlavors(localRepoPath string) []string {
	return DiscoverFlavors(localRepoPath)
}

// GetStatus reports whether a Stage 0 job is currently running.
func (a *App) GetStatus() StatusSnapshot {
	running, action := a.runner.IsRunning()
	return StatusSnapshot{Running: running, Action: action}
}

// LoadConfigFile opens a file dialog and loads an INI config file.
func (a *App) LoadConfigFile() (ConfigLoadResult, error) {
	ctx := a.getCtx()
	if ctx == nil {
		return ConfigLoadResult{}, errors.New("application not initialized")
	}
	path, err := wailsRuntime.OpenFileDialog(ctx, wailsRuntime.OpenDialogOptions{
		Title: "Load matrixOS Builder Config",
		Filters: []wailsRuntime.FileFilter{
			{DisplayName: "INI Config (*.conf)", Pattern: "*.conf"},
			{DisplayName: "All Files (*)", Pattern: "*"},
		},
	})
	if err != nil {
		return ConfigLoadResult{}, err
	}
	if path == "" {
		return ConfigLoadResult{Loaded: false}, nil
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		return ConfigLoadResult{}, err
	}
	return ConfigLoadResult{Loaded: true, Path: path, Config: cfg}, nil
}

// SaveConfigFile opens a save dialog and writes the config as INI.
func (a *App) SaveConfigFile(cfg BuilderConfig) (string, error) {
	ctx := a.getCtx()
	if ctx == nil {
		return "", errors.New("application not initialized")
	}
	path, err := wailsRuntime.SaveFileDialog(ctx, wailsRuntime.SaveDialogOptions{
		Title:           "Save matrixOS Builder Config",
		DefaultFilename: "matrixos-builder.conf",
		Filters: []wailsRuntime.FileFilter{
			{DisplayName: "INI Config (*.conf)", Pattern: "*.conf"},
			{DisplayName: "All Files (*)", Pattern: "*"},
		},
	})
	if err != nil {
		return "", err
	}
	if path == "" {
		return "", nil
	}
	if err := SaveConfig(path, cfg); err != nil {
		return "", err
	}
	return path, nil
}

// BrowseDirectory lets the user select a host directory.
func (a *App) BrowseDirectory(title, defaultDir string) (string, error) {
	ctx := a.getCtx()
	if ctx == nil {
		return "", errors.New("application not initialized")
	}
	if defaultDir != "" {
		if _, err := os.Stat(defaultDir); err != nil {
			defaultDir = filepath.Dir(defaultDir)
		}
	}
	return wailsRuntime.OpenDirectoryDialog(ctx, wailsRuntime.OpenDialogOptions{
		Title:            title,
		DefaultDirectory: defaultDir,
	})
}

func (a *App) launch(action string, cfg BuilderConfig) error {
	if err := cfg.Validate(action); err != nil {
		return err
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return errors.New("application is shutting down")
	}
	runCtx, cancel, ok := a.runner.tryStart(a.ctx, action)
	if !ok {
		_, current := a.runner.IsRunning()
		a.mu.Unlock()
		return fmt.Errorf("already running %s", current)
	}
	a.wg.Add(1)
	a.mu.Unlock()
	a.emit("run:status", StatusSnapshot{Running: true, Action: action})
	go func() {
		defer a.wg.Done()
		var once sync.Once
		finish := func() { once.Do(func() { a.runner.finish(cancel) }) }
		defer finish()
		res := a.runner.runWithCtx(runCtx, action, cfg, func(line string) {
			a.emit("terminal:line", line)
		})
		finish()
		a.emit("run:status", StatusSnapshot{Running: false, Action: ""})
		a.emit("run:complete", res)
	}()
	return nil
}

// StartBuild runs the selected matrixOS build pipeline inside Stage 0.
func (a *App) StartBuild(cfg BuilderConfig) error {
	return a.launch("build", cfg)
}

// RunEnvCheck boots Stage 0 and runs environment verification checks.
func (a *App) RunEnvCheck(cfg BuilderConfig) error {
	return a.launch("check", cfg)
}

// CleanChroots deletes seed chroots inside the persistent Stage 0 workspace.
func (a *App) CleanChroots(cfg BuilderConfig) error {
	return a.launch("clean-chroots", cfg)
}

// WipeWorkspaceCache removes the persistent workspace.img file when idle.
func (a *App) WipeWorkspaceCache(cacheDir string) error {
	return a.runner.WipeWorkspaceCache(cacheDir)
}

// StopBuild cancels the active Stage 0 run.
func (a *App) StopBuild() {
	a.runner.Stop()
}

// ListUSBDevices returns removable non-OS USB whole disks.
func (a *App) ListUSBDevices() ([]USBDevice, error) {
	return ListUSBDevices()
}

// ListOutputImages returns bootable/flashable images in outDir plus non-OS USB/EFI drives.
func (a *App) ListOutputImages(outDir string) OutputImages {
	disks, _ := ListBootableDisks()
	return OutputImages{
		Bootable:  ListBootableImages(outDir),
		Flashable: ListFlashableImages(outDir),
		Disks:     disks,
	}
}

// BrowseImageFile opens a file dialog filtered to image files.
func (a *App) BrowseImageFile(title, pattern string) (string, error) {
	ctx := a.getCtx()
	if ctx == nil {
		return "", errors.New("application not initialized")
	}
	return wailsRuntime.OpenFileDialog(ctx, wailsRuntime.OpenDialogOptions{
		Title: title,
		Filters: []wailsRuntime.FileFilter{
			{DisplayName: "Disk Images", Pattern: pattern},
			{DisplayName: "All Files (*)", Pattern: "*"},
		},
	})
}

// StartFlash streams an .img/.img.xz/.img.gz/.img.bz2 image to a confirmed removable USB stick.
func (a *App) StartFlash(req FlashRequest) error {
	if err := ValidateFlashRequest(req, "/sys/block", "/proc/mounts"); err != nil {
		return err
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return errors.New("application is shutting down")
	}
	runCtx, cancel, ok := a.flasher.tryStart(a.ctx)
	if !ok {
		a.mu.Unlock()
		return errors.New("a flash operation is already running")
	}
	a.wg.Add(1)
	a.mu.Unlock()
	a.emit("flash:status", true)
	go func() {
		defer a.wg.Done()
		var once sync.Once
		finish := func() { once.Do(func() { a.flasher.finish(cancel) }) }
		defer finish()
		res := a.flasher.runWithCtx(runCtx, req, func(line string) {
			a.emit("flash:line", line)
		})
		finish()
		a.emit("flash:status", false)
		a.emit("flash:complete", res)
	}()
	return nil
}

// StopFlash cancels any active USB flash operation.
func (a *App) StopFlash() {
	a.flasher.Stop()
}

// StartTestVM boots a generated .qcow2/.img/.img.xz/.img.gz/.img.bz2 image or non-OS USB/EFI drive.
func (a *App) StartTestVM(opts TestVMOptions) error {
	if _, err := ValidateTestVMOptions(opts); err != nil {
		return err
	}
	if opts.CacheDir == "" {
		opts.CacheDir = DefaultConfig().CacheDir
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return errors.New("application is shutting down")
	}
	runCtx, cancel, ok := a.testVM.tryStart(a.ctx)
	if !ok {
		a.mu.Unlock()
		return errors.New("a test VM is already running")
	}
	a.wg.Add(1)
	a.mu.Unlock()
	a.emit("testvm:status", true)
	go func() {
		defer a.wg.Done()
		var once sync.Once
		finish := func() { once.Do(func() { a.testVM.finish(cancel) }) }
		defer finish()
		res := a.testVM.runWithCtx(runCtx, opts, func(line string) {
			a.emit("testvm:line", line)
		})
		finish()
		a.emit("testvm:status", false)
		a.emit("testvm:complete", res)
	}()
	return nil
}

// StopTestVM stops the running test VM, if any.
func (a *App) StopTestVM() {
	a.testVM.Stop()
}
