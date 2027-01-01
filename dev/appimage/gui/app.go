package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"matrixos/vector/lib/imager"
	"matrixos/vector/lib/seeder"
)

// App exposes backend methods to the Wails v2 frontend.
type App struct {
	mu                 sync.Mutex
	ctx                context.Context
	closed             bool
	cleaningHostImages bool
	cleaningBootCache  bool
	sessionConfigPath  string
	assets             AssetPaths
	runner             *Stage0Runner
	flasher            *FlashRunner
	testVM             *TestVMRunner
	converter          *ConvertRunner
	emitFn             func(context.Context, string, ...any)
	openPathFn         func(string) error
	wg                 sync.WaitGroup
	themeWG            sync.WaitGroup
	themeCtx           context.Context
	themeCancel        context.CancelFunc
}

// ImagerOptions exposes canonical bootloader and boot filesystem choices from vector/lib/imager.
type ImagerOptions struct {
	Bootloaders                 []string            `json:"bootloaders"`
	BootFilesystems             []string            `json:"bootFilesystems"`
	BootFilesystemsByBootloader map[string][]string `json:"bootFilesystemsByBootloader"`
	DefaultBootloader           string              `json:"defaultBootloader"`
}

// SeederOptions exposes canonical seeder presets from vector/lib/seeder.
type SeederOptions struct {
	CommonFlagsPresets []seeder.CommonFlagsPreset `json:"commonFlagsPresets"`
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
		assets:     assets,
		runner:     NewStage0Runner(assets),
		flasher:    &FlashRunner{},
		testVM:     NewTestVMRunner(assets),
		converter:  NewConvertRunner(assets),
		emitFn:     wailsRuntime.EventsEmit,
		openPathFn: launchDesktopOpen,
	}
}

func (a *App) getCtx() context.Context {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.ctx
}

func (a *App) emit(event string, data ...any) {
	a.mu.Lock()
	closed := a.closed
	ctx := a.ctx
	emitFn := a.emitFn
	a.mu.Unlock()
	if !closed && ctx != nil && emitFn != nil {
		emitFn(ctx, event, data...)
	}
}

func (a *App) isClosed() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.closed
}

func (a *App) startup(ctx context.Context) {
	themeCtx, themeCancel := context.WithCancel(ctx)
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		themeCancel()
		return
	}
	a.ctx = ctx
	prevCancel := a.themeCancel
	a.themeCtx = themeCtx
	a.themeCancel = themeCancel
	a.themeWG.Add(1)
	a.mu.Unlock()
	if prevCancel != nil {
		prevCancel()
	}

	go func() {
		defer a.themeWG.Done()
		if themeCtx.Err() != nil {
			return
		}
		if scheme := DetectSystemColorScheme(themeCtx); themeCtx.Err() == nil && !a.isClosed() {
			applyGTKDarkTheme(scheme)
		}
		watchSystemColorScheme(themeCtx, func(scheme string) {
			if themeCtx.Err() != nil || a.isClosed() {
				return
			}
			applyGTKDarkTheme(scheme)
			a.emit("theme:changed", scheme)
		})
	}()
}

func (a *App) shutdown(_ context.Context) {
	a.mu.Lock()
	a.closed = true
	cancel := a.themeCancel
	a.themeCancel = nil
	a.themeCtx = nil
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	a.runner.ForceStop()
	a.StopFlash()
	a.StopTestVM()
	a.StopConvert()
	a.wg.Wait()
	a.themeWG.Wait()
}

// GetSystemTheme returns the detected desktop color scheme ("dark", "light", or "")
// and synchronizes GTK3's dark-theme preference with it.
func (a *App) GetSystemTheme() string {
	a.mu.Lock()
	ctx := a.themeCtx
	closed := a.closed
	a.mu.Unlock()
	if closed {
		return ""
	}
	if ctx == nil {
		ctx = context.Background()
	}
	scheme := DetectSystemColorScheme(ctx)
	if ctx.Err() == nil && !a.isClosed() {
		applyGTKDarkTheme(scheme)
	}
	return scheme
}

// Preflight checks KVM, QEMU, Stage 0 assets, and host resources.
func (a *App) Preflight() PreflightResult {
	return PreflightCheck(a.assets)
}

// DefaultConfig returns default matrixOS Builder settings.
func (a *App) DefaultConfig() BuilderConfig {
	return DefaultConfig()
}

func (a *App) resolveSessionConfigPath() (string, error) {
	if a.sessionConfigPath != "" {
		return a.sessionConfigPath, nil
	}
	return DefaultSessionConfigPath()
}

// LoadSessionConfig restores the last auto-saved session config, falling back
// to DefaultConfig() if missing or unreadable.
func (a *App) LoadSessionConfig() BuilderConfig {
	path, err := a.resolveSessionConfigPath()
	if err != nil {
		return DefaultConfig()
	}
	cfg, _, err := LoadSessionConfig(path)
	if err != nil {
		return DefaultConfig()
	}
	return cfg
}

// SaveSessionConfig persists session preferences (excluding EncryptionKey).
func (a *App) SaveSessionConfig(cfg BuilderConfig) error {
	path, err := a.resolveSessionConfigPath()
	if err != nil {
		return err
	}
	return SaveSessionConfig(path, cfg)
}

// GetImagerOptions returns supported bootloader and boot filesystem options.
func (a *App) GetImagerOptions() ImagerOptions {
	bootloaders := imager.SupportedBootloaders()
	byBootloader := make(map[string][]string, len(bootloaders))
	for _, bl := range bootloaders {
		byBootloader[bl] = imager.SupportedBootFilesystemsForBootloader(bl)
	}
	return ImagerOptions{
		Bootloaders:                 bootloaders,
		BootFilesystems:             imager.SupportedBootFilesystems(),
		BootFilesystemsByBootloader: byBootloader,
		DefaultBootloader:           resolveEffectiveBootloader(""),
	}
}

// GetSeederOptions returns canonical seeder compile-flag presets.
func (a *App) GetSeederOptions() SeederOptions {
	return SeederOptions{
		CommonFlagsPresets: seeder.CommonFlagsPresets(),
	}
}

// GetDefaultBootloader returns the effective default bootloader for localRepoPath
// (falling back to the host/bundled matrixos.conf and imager default).
func (a *App) GetDefaultBootloader(localRepoPath string) string {
	return resolveEffectiveBootloader(localRepoPath)
}

// ListFlavors returns available seed flavors discovered from localRepoPath, a
// detected host checkout, or the embedded repo snapshot.
func (a *App) ListFlavors(localRepoPath string) []string {
	return DiscoverFlavors(localRepoPath)
}

// ListVariants returns validated release variants discovered from localRepoPath,
// a detected host checkout, or the embedded repo snapshot.
func (a *App) ListVariants(localRepoPath string) []VariantSummary {
	return DiscoverVariants(localRepoPath)
}

// InspectCustomProfile validates a host custom profile directory and returns its summary.
func (a *App) InspectCustomProfile(dir string) CustomProfileSummary {
	return InspectCustomProfileDir(dir)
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

// RenderSanitizedConfig returns a shareable INI config with secrets and
// host-specific paths redacted.
func (a *App) RenderSanitizedConfig(cfg BuilderConfig) (string, error) {
	return RenderSanitizedConfig(cfg)
}

func launchDesktopOpen(target string) error {
	if !strings.HasPrefix(target, "/") || strings.ContainsAny(target, "\x00\r\n") {
		return fmt.Errorf("refusing unsafe desktop open target %q", target)
	}
	bin, err := exec.LookPath("xdg-open")
	if err != nil {
		return errors.New("xdg-open not found; install xdg-utils to open folders and logs")
	}
	cmd := exec.Command(bin, target)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to launch xdg-open: %w", err)
	}
	go func() {
		_ = cmd.Wait()
	}()
	return nil
}

func (a *App) openPath(target string) error {
	fn := a.openPathFn
	if fn == nil {
		fn = launchDesktopOpen
	}
	return fn(target)
}

// OpenDirectory opens an existing non-symlink host directory in the desktop file manager.
func (a *App) OpenDirectory(dir string) error {
	if strings.ContainsAny(dir, "\x00\r\n") {
		return errors.New("directory path contains invalid control characters")
	}
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return errors.New("directory path is empty")
	}
	clean, exists, err := validateSafeHostDir(trimmed)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("directory does not exist yet: %s", clean)
	}
	return a.openPath(clean)
}

// OpenLogFile opens an existing regular .log file in the desktop default viewer.
func (a *App) OpenLogFile(path string) error {
	if strings.ContainsAny(path, "\x00\r\n") {
		return errors.New("log file path contains invalid control characters")
	}
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return errors.New("log file path is empty")
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return fmt.Errorf("invalid log file path %q: %w", path, err)
	}
	clean := filepath.Clean(abs)
	if !isHostLogFile(filepath.Base(clean)) {
		return fmt.Errorf("refusing to open non-log file: %s", filepath.Base(clean))
	}
	if _, parentExists, err := validateSafeHostDir(filepath.Dir(clean)); err != nil {
		return err
	} else if !parentExists {
		return fmt.Errorf("log file does not exist: %s", clean)
	}
	info, err := os.Lstat(clean)
	if err != nil {
		return fmt.Errorf("log file does not exist: %s", clean)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("refusing non-regular log file: %s", clean)
	}
	return a.openPath(clean)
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
		var progress BuildProgress
		res := a.runner.runWithCtx(runCtx, action, cfg, func(line string) {
			a.emit("terminal:line", line)
			if action == "build" {
				if next, changed := ParseBuildProgressLine(progress, line); changed {
					progress = next
					a.emit("build:progress", progress)
				}
			}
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

// GetCleanupUsage returns reclaimable space across workspace.img and host dirs.
func (a *App) GetCleanupUsage(cacheDir, outputDir, localRepoPath string) CleanupUsage {
	return InspectCleanupUsage(cacheDir, outputDir, localRepoPath)
}

// StartClean executes selective Stage 0 and/or host cleanup.
func (a *App) StartClean(req CleanRequest) error {
	s0Targets, hostTargets, err := SplitCleanTargets(req.Targets)
	if err != nil {
		return err
	}
	if len(req.Config.CleanChroots) > 0 {
		return errors.New("specify CleanChroots on CleanRequest, not Config")
	}
	if len(req.Config.CleanImages) > 0 {
		return errors.New("specify CleanImages on CleanRequest, not Config")
	}
	cleanChroots, cerr := normalizeAndValidateCleanChroots(s0Targets, req.CleanChroots)
	if cerr != nil {
		return cerr
	}
	cleanImages, ierr := normalizeAndValidateCleanImages(s0Targets, req.CleanImages)
	if ierr != nil {
		return ierr
	}
	req.Config.CleanChroots = cleanChroots
	req.Config.CleanImages = cleanImages
	if len(s0Targets) > 0 {
		s0Cfg := req.Config
		s0Cfg.CleanTargets = s0Targets
		if err := s0Cfg.Validate("clean"); err != nil {
			return err
		}
	} else {
		for _, pair := range []struct {
			name string
			val  string
		}{
			{"cacheDir", req.Config.CacheDir},
			{"outputDir", req.Config.OutputDir},
		} {
			if strings.TrimSpace(pair.val) == "" {
				return fmt.Errorf("%s cannot be empty", pair.name)
			}
			if hasControlChars(pair.val) {
				return fmt.Errorf("%s contains forbidden control character", pair.name)
			}
		}
		if hasControlChars(req.Config.LocalRepoPath) {
			return errors.New("localRepoPath contains forbidden control character")
		}
	}
	cleansHostImages := slices.Contains(hostTargets, "host-images")
	cleansBootCache := slices.Contains(hostTargets, "boot-cache")

	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return errors.New("application is shutting down")
	}
	if cleansHostImages && (a.flasher.IsRunning() || a.testVM.IsRunning() || a.converter.IsRunning()) {
		a.mu.Unlock()
		return errors.New("cannot delete host images while Boot & Test, Convert to QCOW2, or Flash USB is running")
	}
	if cleansBootCache && (a.testVM.IsRunning() || a.converter.IsRunning()) {
		a.mu.Unlock()
		return errors.New("cannot delete boot cache while Boot & Test or Convert to QCOW2 is running")
	}
	runCtx, cancel, ok := a.runner.tryStart(a.ctx, "clean")
	if !ok {
		_, current := a.runner.IsRunning()
		a.mu.Unlock()
		return fmt.Errorf("already running %s", current)
	}
	if cleansHostImages {
		a.cleaningHostImages = true
	}
	if cleansBootCache {
		a.cleaningBootCache = true
	}
	a.wg.Add(1)
	a.mu.Unlock()

	a.emit("run:status", StatusSnapshot{Running: true, Action: "clean"})
	a.emit("clean:status", true)
	go func() {
		defer a.wg.Done()
		var once sync.Once
		finish := func() {
			once.Do(func() {
				if cleansHostImages || cleansBootCache {
					a.mu.Lock()
					if cleansHostImages {
						a.cleaningHostImages = false
					}
					if cleansBootCache {
						a.cleaningBootCache = false
					}
					a.mu.Unlock()
				}
				a.runner.finish(cancel)
			})
		}
		defer finish()
		res := a.runner.runCleanWithCtx(runCtx, req.Config, req.Targets, func(line string) {
			a.emit("clean:line", line)
		})
		finish()
		a.emit("run:status", StatusSnapshot{Running: false, Action: ""})
		a.emit("clean:status", false)
		a.emit("clean:complete", res)
	}()
	return nil
}

// CleanChroots deletes seed chroots inside the persistent Stage 0 workspace.
func (a *App) CleanChroots(cfg BuilderConfig) error {
	return a.StartClean(CleanRequest{Config: cfg, Targets: []string{"chroots"}})
}

// ListChroots returns cached workspace chroot entries from chroots.json.
func (a *App) ListChroots(cacheDir string) []ChrootEntry {
	return LoadChrootsCache(cacheDir)
}

// ListStage0Images returns cached workspace staged image entries from stage0-images.json.
func (a *App) ListStage0Images(cacheDir string) []Stage0ImageEntry {
	return LoadStage0ImagesCache(cacheDir)
}

func (a *App) runStage0Sync(action string, cfg BuilderConfig, onLine func(string)) (RunResult, error) {
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return RunResult{}, errors.New("application is shutting down")
	}
	runCtx, cancel, ok := a.runner.tryStart(a.ctx, action)
	if !ok {
		_, current := a.runner.IsRunning()
		a.mu.Unlock()
		return RunResult{}, fmt.Errorf("already running %s", current)
	}
	a.wg.Add(1)
	a.mu.Unlock()

	defer a.wg.Done()
	var once sync.Once
	finish := func() { once.Do(func() { a.runner.finish(cancel) }) }
	defer finish()
	a.emit("run:status", StatusSnapshot{Running: true, Action: action})
	res := a.runner.runWithCtx(runCtx, action, cfg, onLine)
	finish()
	a.emit("run:status", StatusSnapshot{Running: false, Action: ""})
	return res, nil
}

// RefreshChroots boots Stage 0 briefly (when workspace.img exists) to refresh chroots.json and stage0-images.json (and clears stale workspace-space.json when absent).
func (a *App) RefreshChroots(cfg BuilderConfig) ([]ChrootEntry, error) {
	if _, err := ensureExistingWorkspace(cfg.CacheDir); err != nil {
		if strings.Contains(err.Error(), "no workspace.img") {
			_ = SaveChrootsCache(cfg.CacheDir, []ChrootEntry{})
			_ = SaveStage0ImagesCache(cfg.CacheDir, []Stage0ImageEntry{})
			removeCacheFile(cfg.CacheDir, workspaceSpaceCacheFile)
			return []ChrootEntry{}, nil
		}
		return nil, err
	}
	res, err := a.runStage0Sync("list-chroots", cfg, nil)
	if err != nil {
		return nil, err
	}
	if !res.Success {
		return nil, errors.New(res.Error)
	}
	return LoadChrootsCache(cfg.CacheDir), nil
}

// GrowWorkspace extends sparse workspace.img to cfg.DiskSizeGiB (grow-only)
// and boots Stage 0 briefly to expand the contained btrfs filesystem online.
func (a *App) GrowWorkspace(cfg BuilderConfig) (CleanupUsage, error) {
	if err := cfg.Validate("grow-workspace"); err != nil {
		return CleanupUsage{}, err
	}
	if err := openAndGrowWorkspaceDisk(cfg.CacheDir, cfg.DiskSizeGiB, false); err != nil {
		return CleanupUsage{}, err
	}
	res, err := a.runStage0Sync("grow-workspace", cfg, func(line string) {
		a.emit("terminal:line", line)
	})
	if err != nil {
		return CleanupUsage{}, err
	}
	usage := InspectCleanupUsage(cfg.CacheDir, cfg.OutputDir, cfg.LocalRepoPath)
	if !res.Success {
		return usage, errors.New(res.Error)
	}
	return usage, nil
}

func (a *App) openStage0Terminal(cfg BuilderConfig, chrootTarget string) error {
	self, err := resolveSelfExecutable()
	if err != nil {
		return err
	}
	running, action := a.runner.IsRunning()
	var args []string
	if running {
		if action != "build" {
			return fmt.Errorf("cannot open shell while %s is running", action)
		}
		args = []string{
			self,
			"--attach",
			"--cache=" + cfg.CacheDir,
		}
		if chrootTarget != "" {
			args = append(args, "--chroot="+chrootTarget)
		} else {
			args = append(args, "--stage0")
		}
	} else {
		mode := "shell"
		if chrootTarget != "" {
			if _, err := ensureExistingWorkspace(cfg.CacheDir); err != nil {
				return err
			}
			mode = "enter"
		}
		args = []string{
			self,
			"--headless",
			"--action=" + mode,
			"--cache=" + cfg.CacheDir,
			"--out=" + cfg.OutputDir,
			"--mem=" + strconv.Itoa(cfg.VMMemoryGiB),
			"--cpus=" + strconv.Itoa(cfg.VMCPUs),
			"--disk-gib=" + strconv.Itoa(cfg.DiskSizeGiB),
			"--private-keys=" + strings.TrimSpace(cfg.PrivateKeysDir),
		}
		if mode, err := normalizeDiskCacheMode(cfg.DiskCacheMode); err == nil && mode == diskCacheModeUnsafe {
			args = append(args, "--disk-cache="+mode)
		}
		if chrootTarget != "" {
			args = append(args, "--chroot="+chrootTarget)
		}
		if trimmedRepo := strings.TrimSpace(cfg.LocalRepoPath); trimmedRepo != "" {
			args = append(args, "--local-repo="+trimmedRepo)
		}
		if !cfg.UseKVM {
			args = append(args, "--no-kvm")
		}
	}
	return LaunchTerminal(args)
}

// OpenChrootShell opens a host terminal running an interactive `vector dev enter`
// session for target — live-attaching when a build is running or booting Stage 0
// interactively when idle.
func (a *App) OpenChrootShell(cfg BuilderConfig, target string) error {
	target = strings.TrimSpace(target)
	if !isValidChrootTarget(target) {
		return fmt.Errorf("invalid chroot target %q", target)
	}
	return a.openStage0Terminal(cfg, target)
}

// OpenStage0Shell opens a host terminal attached to a Stage 0 VM login shell —
// live-attaching when a build is running or booting Stage 0 interactively when idle.
func (a *App) OpenStage0Shell(cfg BuilderConfig) error {
	return a.openStage0Terminal(cfg, "")
}

// WipeWorkspaceCache removes the persistent workspace.img file when idle.
func (a *App) WipeWorkspaceCache(cacheDir string) error {
	return a.runner.WipeWorkspaceCache(cacheDir)
}

// CheckCompileFlagsConflict reports whether cfg's compile settings differ from
// existing Stage 0 / host binpkgs artifacts.
func (a *App) CheckCompileFlagsConflict(cfg BuilderConfig) (CompileFlagsConflict, error) {
	return CheckCompileFlagsConflict(cfg)
}

// CleanForCompileFlagsChange wipes workspace.img (and shared host binpkgs when
// PrivateKeysDir is set) while preserving distfiles, downloads, and Output Dir.
func (a *App) CleanForCompileFlagsChange(cfg BuilderConfig) error {
	if strings.TrimSpace(cfg.CacheDir) == "" {
		return errors.New("cacheDir cannot be empty")
	}
	if hasControlChars(cfg.CacheDir) || hasControlChars(cfg.OutputDir) || hasControlChars(cfg.LocalRepoPath) {
		return errors.New("path contains forbidden control character")
	}
	cleanHostBinpkgs := strings.TrimSpace(cfg.PrivateKeysDir) != ""
	if cleanHostBinpkgs {
		if _, _, _, err := validateCacheLayoutForClean(cfg.CacheDir, cfg.OutputDir, cfg.LocalRepoPath); err != nil {
			return err
		}
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return errors.New("application is shutting down")
	}
	runCtx, cancel, ok := a.runner.tryStart(a.ctx, "clean")
	if !ok {
		_, current := a.runner.IsRunning()
		a.mu.Unlock()
		return fmt.Errorf("cannot clean while running %s", current)
	}
	a.wg.Add(1)
	a.mu.Unlock()
	defer a.wg.Done()
	defer a.runner.finish(cancel)

	if cleanHostBinpkgs {
		if _, _, err := cleanHostTargetsWithCtx(runCtx, cfg.CacheDir, cfg.OutputDir, cfg.LocalRepoPath, []string{"host-binpkgs"}, "", func(line string) {
			a.emit("terminal:line", line)
		}); err != nil {
			return err
		}
	}
	return wipeWorkspaceCacheFile(cfg.CacheDir, true)
}

// StopBuild requests a graceful Stage 0 shutdown on the first call during a build,
// escalating to immediate termination on a second call or after the grace timeout.
func (a *App) StopBuild() {
	if a.runner.Stop() {
		a.emit("run:stopping", true)
	}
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

// StartFlash streams an .img/.img.zst/.img.zstd/.img.xz/.img.gz/.img.bz2 image to a confirmed removable USB stick.
func (a *App) StartFlash(req FlashRequest) error {
	if err := ValidateFlashRequest(req, "/sys/block", "/proc/self/mountinfo"); err != nil {
		return err
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return errors.New("application is shutting down")
	}
	if a.cleaningHostImages {
		a.mu.Unlock()
		return errors.New("cannot flash while host images cleanup is running")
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

// StartTestVM boots a generated .qcow2/.img/.img.zst/.img.zstd/.img.xz/.img.gz/.img.bz2 image or non-OS USB/EFI drive.
func (a *App) StartTestVM(opts TestVMOptions) error {
	if _, err := ValidateTestVMOptions(opts); err != nil {
		return err
	}
	if strings.TrimSpace(opts.CacheDir) == "" {
		opts.CacheDir = DefaultConfig().CacheDir
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return errors.New("application is shutting down")
	}
	if a.cleaningHostImages || a.cleaningBootCache {
		a.mu.Unlock()
		return errors.New("cannot start Boot & Test while host image or boot cache cleanup is running")
	}
	if a.converter.IsRunning() {
		a.mu.Unlock()
		return errors.New("cannot start Boot & Test while a QCOW2 conversion is running")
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

// SendTestVMInput writes text/control input to the running serial-mode test VM.
func (a *App) SendTestVMInput(data string) error {
	return a.testVM.SendInput(data)
}

// PreviewConvertQCOW2 returns the resolved .img.qcow2 destination path and whether it exists.
func (a *App) PreviewConvertQCOW2(imagePath, outputDir string) ConvertPreview {
	return PreviewConvertOutput(imagePath, outputDir)
}

// StartConvertQCOW2 converts an .img/.img.zst/.img.zstd/.img.xz/.img.gz/.img.bz2 image into QCOW2 format.
func (a *App) StartConvertQCOW2(opts ConvertOptions) error {
	if _, err := ValidateConvertOptions(opts, a.assets.QemuImgBin); err != nil {
		return err
	}
	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		return errors.New("application is shutting down")
	}
	if a.cleaningHostImages || a.cleaningBootCache {
		a.mu.Unlock()
		return errors.New("cannot convert to QCOW2 while host image or boot cache cleanup is running")
	}
	if a.testVM.IsRunning() {
		a.mu.Unlock()
		return errors.New("cannot convert to QCOW2 while Boot & Test is running")
	}
	runCtx, cancel, ok := a.converter.tryStart(a.ctx)
	if !ok {
		a.mu.Unlock()
		return errors.New("a QCOW2 conversion is already running")
	}
	a.wg.Add(1)
	a.mu.Unlock()
	a.emit("convert:status", true)
	go func() {
		defer a.wg.Done()
		var once sync.Once
		finish := func() { once.Do(func() { a.converter.finish(cancel) }) }
		defer finish()
		res := a.converter.runWithCtx(runCtx, opts, func(line string) {
			a.emit("convert:line", line)
		})
		finish()
		a.emit("convert:status", false)
		a.emit("convert:complete", res)
	}()
	return nil
}

// StopConvert cancels the running QCOW2 conversion, if any.
func (a *App) StopConvert() {
	a.converter.Stop()
}
