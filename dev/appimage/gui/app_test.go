package main

import (
	"context"
	"strings"
	"sync"
	"testing"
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
