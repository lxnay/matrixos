package main

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"matrixos/vector/lib/imager"
)

func TestTryStartWithNilContext(t *testing.T) {
	r := NewStage0Runner(AssetPaths{})
	ctx, cancel, ok := r.tryStart(nil, "check")
	if !ok || ctx == nil || cancel == nil {
		t.Fatalf("Stage0Runner.tryStart(nil) failed: ok=%t ctx=%v", ok, ctx)
	}
	r.finish(cancel)
	if ctx.Err() == nil {
		t.Fatal("expected cancelled context after Stage0Runner.finish")
	}

	f := &FlashRunner{}
	ctx, cancel, ok = f.tryStart(nil)
	if !ok || ctx == nil || cancel == nil {
		t.Fatalf("FlashRunner.tryStart(nil) failed: ok=%t ctx=%v", ok, ctx)
	}
	f.finish(cancel)
	if ctx.Err() == nil {
		t.Fatal("expected cancelled context after FlashRunner.finish")
	}

	vm := NewTestVMRunner(AssetPaths{})
	ctx, cancel, ok = vm.tryStart(nil)
	if !ok || ctx == nil || cancel == nil {
		t.Fatalf("TestVMRunner.tryStart(nil) failed: ok=%t ctx=%v", ok, ctx)
	}
	vm.finish(cancel)
	if ctx.Err() == nil {
		t.Fatal("expected cancelled context after TestVMRunner.finish")
	}
}

func TestAppDialogsBeforeStartup(t *testing.T) {
	a := NewApp()
	if _, err := a.LoadConfigFile(); err == nil || !strings.Contains(err.Error(), "not initialized") {
		t.Fatalf("LoadConfigFile err=%v, want not initialized", err)
	}
	if _, err := a.SaveConfigFile(DefaultConfig()); err == nil || !strings.Contains(err.Error(), "not initialized") {
		t.Fatalf("SaveConfigFile err=%v, want not initialized", err)
	}
	if _, err := a.BrowseDirectory("t", ""); err == nil || !strings.Contains(err.Error(), "not initialized") {
		t.Fatalf("BrowseDirectory err=%v, want not initialized", err)
	}
	if _, err := a.BrowseImageFile("t", "*.img"); err == nil || !strings.Contains(err.Error(), "not initialized") {
		t.Fatalf("BrowseImageFile err=%v, want not initialized", err)
	}
}

func TestAppStartupLaunchShutdownRace(t *testing.T) {
	a := NewApp()
	a.emitFn = func(context.Context, string, ...any) {}
	cfg := DefaultConfig()
	cfg.CacheDir = t.TempDir()
	cfg.OutputDir = t.TempDir()

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		a.startup(context.Background())
	}()
	go func() {
		defer wg.Done()
		// Exercise concurrent context read/launch against startup and shutdown.
		_ = a.launch("check", cfg)
	}()
	go func() {
		defer wg.Done()
		a.shutdown(context.Background())
	}()
	wg.Wait()

	if err := a.launch("check", cfg); err == nil || !strings.Contains(err.Error(), "shutting down") {
		t.Fatalf("expected shutting down error after shutdown, got %v", err)
	}
}

func TestAppStartCleanGuardsAndHostOnly(t *testing.T) {
	a := NewApp()
	a.startup(context.Background())
	defer a.shutdown(context.Background())
	a.emitFn = func(context.Context, string, ...any) {}

	cfg := DefaultConfig()
	cfg.CacheDir = t.TempDir()
	cfg.OutputDir = t.TempDir()

	if err := a.StartClean(CleanRequest{Config: cfg}); err == nil {
		t.Fatal("expected error for empty cleanup targets")
	}
	if err := a.StartClean(CleanRequest{Config: cfg, Targets: []string{"bogus"}}); err == nil {
		t.Fatal("expected error for unknown cleanup target")
	}
	if err := a.StartClean(CleanRequest{Config: cfg, Targets: []string{"logs"}, CleanChroots: []string{"bedrock-20261221"}}); err == nil {
		t.Fatal("expected error for CleanChroots without chroots target")
	}
	if err := a.StartClean(CleanRequest{Config: cfg, Targets: []string{"chroots"}, CleanChroots: []string{"../evil"}}); err == nil {
		t.Fatal("expected error for invalid CleanChroots name")
	}
	cfgWithChroots := cfg
	cfgWithChroots.CleanChroots = []string{"bedrock-20261221"}
	if err := a.StartClean(CleanRequest{Config: cfgWithChroots, Targets: []string{"chroots"}}); err == nil {
		t.Fatal("expected error when CleanChroots is set on Config instead of CleanRequest")
	}
	if err := a.StartClean(CleanRequest{Config: cfg, Targets: []string{"logs"}, CleanImages: []string{"a.img.xz"}}); err == nil {
		t.Fatal("expected error for CleanImages without images target")
	}
	if err := a.StartClean(CleanRequest{Config: cfg, Targets: []string{"images"}, CleanImages: []string{"../evil.img"}}); err == nil {
		t.Fatal("expected error for invalid CleanImages name")
	}
	cfgWithImages := cfg
	cfgWithImages.CleanImages = []string{"a.img.xz"}
	if err := a.StartClean(CleanRequest{Config: cfgWithImages, Targets: []string{"images"}}); err == nil {
		t.Fatal("expected error when CleanImages is set on Config instead of CleanRequest")
	}

	// Refuse host-images cleanup while Boot & Test or Flash USB is active.
	_, cancelFlash, ok := a.flasher.tryStart(context.Background())
	if !ok {
		t.Fatal("failed to acquire flasher")
	}
	if err := a.StartClean(CleanRequest{Config: cfg, Targets: []string{"host-images"}}); err == nil || !strings.Contains(err.Error(), "Flash USB") {
		a.flasher.finish(cancelFlash)
		t.Fatalf("expected busy error while flasher running, got %v", err)
	}
	a.flasher.finish(cancelFlash)

	_, cancelVM, ok := a.testVM.tryStart(context.Background())
	if !ok {
		t.Fatal("failed to acquire testVM")
	}
	if err := a.StartClean(CleanRequest{Config: cfg, Targets: []string{"host-images"}}); err == nil || !strings.Contains(err.Error(), "Boot & Test") {
		a.testVM.finish(cancelVM)
		t.Fatalf("expected busy error while testVM running, got %v", err)
	}
	a.testVM.finish(cancelVM)

	// Host-only cleanup runs cleanly without requiring Stage 0 assets.
	if err := a.StartClean(CleanRequest{Config: cfg, Targets: []string{"host-images", "host-binpkgs", "host-distfiles", "host-downloads"}}); err != nil {
		t.Fatalf("StartClean(host-images + host caches) failed: %v", err)
	}
	a.wg.Wait()

	badRepoCfg := cfg
	badRepoCfg.LocalRepoPath = "/tmp/repo\nEVIL=1"
	if err := a.StartClean(CleanRequest{Config: badRepoCfg, Targets: []string{"host-binpkgs"}}); err == nil {
		t.Fatal("expected error for control char in LocalRepoPath")
	}

	// Reverse mutual exclusion: StartFlash and StartTestVM reject while cleaningHostImages is set.
	a.mu.Lock()
	a.cleaningHostImages = true
	a.mu.Unlock()
	img := filepath.Join(cfg.OutputDir, "dummy.img")
	if err := os.WriteFile(img, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.StartTestVM(TestVMOptions{ImagePath: img, MemoryGiB: 2, CPUs: 2, DisplayMode: "serial"}); err == nil || !strings.Contains(err.Error(), "cleanup") {
		t.Fatalf("expected StartTestVM rejected during host-images cleanup, got %v", err)
	}
	a.mu.Lock()
	a.cleaningHostImages = false
	a.mu.Unlock()
}

func TestAppGetImagerOptions(t *testing.T) {
	opts := NewApp().GetImagerOptions()
	if !reflect.DeepEqual(opts.Bootloaders, imager.SupportedBootloaders()) {
		t.Fatalf("Bootloaders = %v, want %v", opts.Bootloaders, imager.SupportedBootloaders())
	}
	if !reflect.DeepEqual(opts.BootFilesystems, imager.SupportedBootFilesystems()) {
		t.Fatalf("BootFilesystems = %v, want %v", opts.BootFilesystems, imager.SupportedBootFilesystems())
	}
	wantByBL := map[string][]string{
		"systemd-boot": {"vfat"},
		"grub":         {"vfat", "btrfs"},
	}
	if !reflect.DeepEqual(opts.BootFilesystemsByBootloader, wantByBL) {
		t.Fatalf("BootFilesystemsByBootloader = %v, want %v", opts.BootFilesystemsByBootloader, wantByBL)
	}
	if want := resolveEffectiveBootloader(""); opts.DefaultBootloader != want {
		t.Fatalf("DefaultBootloader = %q, want %q", opts.DefaultBootloader, want)
	}
	if got := NewApp().GetDefaultBootloader(""); got != opts.DefaultBootloader {
		t.Fatalf("GetDefaultBootloader(\"\") = %q, want %q", got, opts.DefaultBootloader)
	}
	opts.BootFilesystemsByBootloader["systemd-boot"][0] = "mutated"
	if got := NewApp().GetImagerOptions().BootFilesystemsByBootloader["systemd-boot"][0]; got != "vfat" {
		t.Fatalf("BootFilesystemsByBootloader must return fresh slices, got %q", got)
	}
}

func TestAppOpenChrootShellGuards(t *testing.T) {
	a := NewApp()
	cfg := DefaultConfig()
	cfg.CacheDir = t.TempDir()
	cfg.OutputDir = t.TempDir()

	if err := a.OpenChrootShell(cfg, "../evil"); err == nil {
		t.Fatal("expected invalid chroot target error")
	}
	if err := a.OpenChrootShell(cfg, "00-bedrock"); err == nil || !strings.Contains(err.Error(), "workspace.img") {
		t.Fatalf("expected missing workspace.img error, got %v", err)
	}
	_, cancel, ok := a.runner.tryStart(context.Background(), "clean")
	if !ok {
		t.Fatal("failed to start mock clean")
	}
	defer a.runner.finish(cancel)
	if err := a.OpenChrootShell(cfg, "00-bedrock"); err == nil || !strings.Contains(err.Error(), "clean is running") {
		t.Fatalf("expected busy clean error, got %v", err)
	}
	if err := a.OpenStage0Shell(cfg); err == nil || !strings.Contains(err.Error(), "clean is running") {
		t.Fatalf("expected busy clean error for OpenStage0Shell, got %v", err)
	}
}

func TestAppOpenDirectoryAndLogFile(t *testing.T) {
	var opened []string
	a := NewApp()
	a.openPathFn = func(p string) error {
		opened = append(opened, p)
		return nil
	}

	tmp := t.TempDir()
	outDir := filepath.Join(tmp, "out")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	symDir := filepath.Join(tmp, "sym-out")
	if err := os.Symlink(outDir, symDir); err != nil {
		t.Fatal(err)
	}
	regFile := filepath.Join(outDir, "build.log")
	if err := os.WriteFile(regFile, []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	symLog := filepath.Join(outDir, "link.log")
	if err := os.Symlink(regFile, symLog); err != nil {
		t.Fatal(err)
	}
	desktopFile := filepath.Join(outDir, "evil.desktop")
	if err := os.WriteFile(desktopFile, []byte("[Desktop Entry]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	scriptFile := filepath.Join(outDir, "run.sh")
	if err := os.WriteFile(scriptFile, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	dirAsLog := filepath.Join(outDir, "dir.log")
	if err := os.Mkdir(dirAsLog, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := a.OpenDirectory(outDir + "/"); err != nil {
		t.Fatalf("OpenDirectory(valid) failed: %v", err)
	}
	if len(opened) != 1 || opened[0] != outDir {
		t.Fatalf("opened = %v, want [%s]", opened, outDir)
	}
	for _, bad := range []string{"", "   ", filepath.Join(tmp, "missing"), regFile, "/", symDir, outDir + "\n", outDir + "\x00"} {
		if err := a.OpenDirectory(bad); err == nil {
			t.Errorf("OpenDirectory(%q) expected error, got nil", bad)
		}
	}

	opened = nil
	if err := a.OpenLogFile(regFile); err != nil {
		t.Fatalf("OpenLogFile(valid) failed: %v", err)
	}
	if len(opened) != 1 || opened[0] != regFile {
		t.Fatalf("opened = %v, want [%s]", opened, regFile)
	}
	bareLog := filepath.Join(outDir, ".log")
	if err := os.WriteFile(bareLog, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		"",
		"   ",
		filepath.Join(tmp, "missing.log"),
		desktopFile,
		scriptFile,
		bareLog,
		dirAsLog,
		symLog,
		filepath.Join(symDir, "build.log"),
		regFile + "\n",
		regFile + "\x00",
	} {
		if err := a.OpenLogFile(bad); err == nil {
			t.Errorf("OpenLogFile(%q) expected error, got nil", bad)
		}
	}

	for _, bad := range []string{"", "relative/dir", "-flag", "--help", "https://example.com", "/tmp/a\nb", "/tmp/a\x00b"} {
		if err := launchDesktopOpen(bad); err == nil || !strings.Contains(err.Error(), "unsafe") {
			t.Errorf("launchDesktopOpen(%q) err=%v, want unsafe error", bad, err)
		}
	}
}

func TestStartCleanBootCacheMutuallyExclusiveWithTestVM(t *testing.T) {
	a := NewApp()
	a.ctx = context.Background()
	cfg := DefaultConfig()
	cfg.CacheDir = t.TempDir()
	cfg.OutputDir = t.TempDir()

	// Running testVM blocks boot-cache cleanup.
	_, cancel, ok := a.testVM.tryStart(context.Background())
	if !ok {
		t.Fatal("failed to start mock testVM")
	}
	if err := a.StartClean(CleanRequest{Config: cfg, Targets: []string{"boot-cache"}}); err == nil || !strings.Contains(err.Error(), "boot cache") {
		t.Fatalf("expected boot-cache busy error, got %v", err)
	}
	a.testVM.finish(cancel)

	// Active cleaningBootCache blocks StartTestVM.
	img := filepath.Join(cfg.OutputDir, "m.img")
	if err := os.WriteFile(img, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.mu.Lock()
	a.cleaningBootCache = true
	a.mu.Unlock()
	if err := a.StartTestVM(TestVMOptions{ImagePath: img, MemoryGiB: 2, CPUs: 2, DisplayMode: "graphical"}); err == nil || !strings.Contains(err.Error(), "boot cache") {
		t.Fatalf("expected StartTestVM blocked by boot cache cleanup, got %v", err)
	}
	a.mu.Lock()
	a.cleaningBootCache = false
	a.mu.Unlock()
}

func TestAppGrowWorkspaceGuards(t *testing.T) {
	a := NewApp()
	a.startup(context.Background())
	defer a.shutdown(context.Background())
	a.emitFn = func(context.Context, string, ...any) {}

	cfg := DefaultConfig()
	cfg.CacheDir = t.TempDir()
	cfg.OutputDir = t.TempDir()
	cfg.DiskSizeGiB = 24

	// Missing workspace.img fails fast.
	if _, err := a.GrowWorkspace(cfg); err == nil {
		t.Fatal("expected GrowWorkspace error when workspace.img is missing")
	}

	// Existing 24 GiB workspace.img rejects shrink to 20 GiB.
	ws := filepath.Join(cfg.CacheDir, "workspace.img")
	if err := EnsureWorkspaceDisk(ws, 24); err != nil {
		t.Fatal(err)
	}
	shrinkCfg := cfg
	shrinkCfg.DiskSizeGiB = 20
	if _, err := a.GrowWorkspace(shrinkCfg); err == nil || !strings.Contains(err.Error(), "shrink") {
		t.Fatalf("expected shrink error, got %v", err)
	}

	// Concurrent active Stage 0 run blocks GrowWorkspace.
	_, cancel, ok := a.runner.tryStart(context.Background(), "build")
	if !ok {
		t.Fatal("failed to acquire mock runner")
	}
	defer a.runner.finish(cancel)
	growCfg := cfg
	growCfg.DiskSizeGiB = 30
	if _, err := a.GrowWorkspace(growCfg); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("expected already running error, got %v", err)
	}
}

func TestAppListVariantsAndInspectCustomProfile(t *testing.T) {
	a := NewApp()
	if got := a.ListVariants(""); len(got) != 0 {
		// Default repo has no release/variants yet, or returns valid entries.
		for _, v := range got {
			if v.Name == "" || v.BaseSeeder == "" {
				t.Fatalf("unexpected empty variant summary: %+v", v)
			}
		}
	}
	if sum := a.InspectCustomProfile(""); sum.Valid || sum.Error != "" {
		t.Fatalf("expected empty summary for empty path, got %+v", sum)
	}
}

func TestAppSessionConfigPersistence(t *testing.T) {
	a := NewApp()
	a.sessionConfigPath = filepath.Join(t.TempDir(), "builder-session.conf")

	cfg := a.LoadSessionConfig()
	cfg.Subcommand = "images"
	cfg.BootNetworkMode = "none"
	cfg.BootSSHPort = 0
	cfg.Encryption = true
	cfg.EncryptionKey = "must-not-persist"
	if err := a.SaveSessionConfig(cfg); err != nil {
		t.Fatalf("SaveSessionConfig: %v", err)
	}

	loaded := a.LoadSessionConfig()
	if loaded.Subcommand != "images" || loaded.BootNetworkMode != "none" || loaded.BootSSHPort != 0 || loaded.EncryptionKey != "" {
		t.Fatalf("unexpected loaded app session config: %+v", loaded)
	}
}
