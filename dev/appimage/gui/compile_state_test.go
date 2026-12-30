package main

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestCompileSettingsNormalizeEqualDiff(t *testing.T) {
	a := CompileSettingsFromConfig(BuilderConfig{
		CommonFlags:     "  -O2   -pipe  -march=native ",
		ExtraUse:        " lto   -debug ",
		CpuFlagsX86:     "aes   avx2",
		MakeOpts:        "-j2",
		PortageFeatures: "ccache   parallel-install",
		ExtraPackages: map[string]string{
			"22-kde": " app-editors/neovim \n sys-process/fastfetch ",
			"empty":  "   ",
		},
	})
	b := CompileSettingsFromConfig(BuilderConfig{
		CommonFlags:     "-O2 -pipe -march=native",
		ExtraUse:        "lto -debug",
		CpuFlagsX86:     "aes avx2",
		MakeOpts:        "-j16", // ignored
		PortageFeatures: "ccache parallel-install",
		ExtraPackages: map[string]string{
			"22-kde": "app-editors/neovim sys-process/fastfetch",
		},
	})
	if !a.Equal(b) {
		t.Fatalf("expected equal settings ignoring whitespace and MakeOpts: %+v vs %+v", a, b)
	}
	if diffs := a.DiffLabels(b); len(diffs) != 0 {
		t.Fatalf("expected no diffs, got %v", diffs)
	}
	c := b
	c.CommonFlags = "-O2 -pipe -march=x86-64-v2"
	c.ExtraUse = "lto"
	c.CpuFlagsX86 = "aes"
	c.PortageFeatures = "ccache"
	c.ExtraPackages = map[string]string{"20-gnome": "app-misc/tmux"}
	wantDiffs := []string{"COMMON_FLAGS", "Extra USE", "CPU_FLAGS_X86", "Portage FEATURES", "Extra Packages (20-gnome)", "Extra Packages (22-kde)"}
	if got := c.DiffLabels(a); !reflect.DeepEqual(got, wantDiffs) {
		t.Fatalf("DiffLabels = %v, want %v", got, wantDiffs)
	}
}

func TestSaveLoadCompileSettingsSafety(t *testing.T) {
	cache := t.TempDir()
	want := CompileSettings{CommonFlags: "-O2 -march=native", ExtraUse: "lto", ExtraPackages: map[string]string{"22-kde": "app-misc/tmux"}}
	if err := SaveCompileSettings(cache, want); err != nil {
		t.Fatal(err)
	}
	got, ok, err := LoadCompileSettings(cache)
	if err != nil || !ok || !got.Equal(want) {
		t.Fatalf("round-trip got (%+v, %v, %v), want %+v", got, ok, err, want)
	}
	st, err := os.Stat(filepath.Join(cache, compileFlagsStateFile))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Fatalf("expected mode 0600, got %o", st.Mode().Perm())
	}

	symCache := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret.json")
	_ = os.WriteFile(outside, []byte("{}"), 0o600)
	if err := os.Symlink(outside, filepath.Join(symCache, compileFlagsStateFile)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadCompileSettings(symCache); err == nil {
		t.Fatal("expected error reading symlinked compile-flags-state.json")
	}
	if err := SaveCompileSettings(symCache, CompileSettings{ExtraUse: "lto"}); err == nil {
		t.Fatal("expected error writing symlinked compile-flags-state.json")
	}
}

func TestCheckCompileFlagsConflict(t *testing.T) {
	t.Run("fresh cache has no conflict", func(t *testing.T) {
		cache := t.TempDir()
		cfg := BuilderConfig{Subcommand: "all", CacheDir: cache, CommonFlags: "-O2 -march=native"}
		res, err := CheckCompileFlagsConflict(cfg)
		if err != nil || res.HasConflict {
			t.Fatalf("got (%+v, %v), want no conflict", res, err)
		}
	})

	t.Run("images and releases subcommands skip check", func(t *testing.T) {
		cache := t.TempDir()
		_ = os.WriteFile(filepath.Join(cache, "workspace.img"), []byte("ws"), 0o600)
		for _, sub := range []string{"images", "releases"} {
			res, err := CheckCompileFlagsConflict(BuilderConfig{Subcommand: sub, CacheDir: cache, CommonFlags: "-O2 -march=native"})
			if err != nil || res.HasConflict {
				t.Fatalf("sub=%s got (%+v, %v), want no conflict", sub, res, err)
			}
		}
	})

	t.Run("default-to-custom with workspace conflicts", func(t *testing.T) {
		cache := t.TempDir()
		_ = os.WriteFile(filepath.Join(cache, "workspace.img"), []byte("ws"), 0o600)
		res, err := CheckCompileFlagsConflict(BuilderConfig{Subcommand: "", CacheDir: cache, CommonFlags: "-O2 -march=native"})
		if err != nil || !res.HasConflict || !res.WorkspaceExists {
			t.Fatalf("expected conflict with workspaceExists, got (%+v, %v)", res, err)
		}
		if !reflect.DeepEqual(res.ChangedFields, []string{"COMMON_FLAGS"}) {
			t.Fatalf("unexpected changedFields: %v", res.ChangedFields)
		}
	})

	t.Run("custom-to-default and custom-to-custom conflict", func(t *testing.T) {
		cache := t.TempDir()
		_ = os.WriteFile(filepath.Join(cache, "workspace.img"), []byte("ws"), 0o600)
		if err := SaveCompileSettings(cache, CompileSettings{CommonFlags: "-O2 -march=native"}); err != nil {
			t.Fatal(err)
		}
		if res, err := CheckCompileFlagsConflict(BuilderConfig{Subcommand: "seeds", CacheDir: cache}); err != nil || !res.HasConflict || res.Previous.CommonFlags != "-O2 -march=native" || res.Current.CommonFlags != "" || !reflect.DeepEqual(res.ChangedFields, []string{"COMMON_FLAGS"}) {
			t.Fatalf("expected custom-to-default conflict, got (%+v, %v)", res, err)
		}
		if res, err := CheckCompileFlagsConflict(BuilderConfig{Subcommand: "seeds", CacheDir: cache, CommonFlags: "-O2 -march=x86-64-v2"}); err != nil || !res.HasConflict || res.Current.CommonFlags != "-O2 -march=x86-64-v2" || !reflect.DeepEqual(res.ChangedFields, []string{"COMMON_FLAGS"}) {
			t.Fatalf("expected custom-to-custom conflict, got (%+v, %v)", res, err)
		}
		if res, err := CheckCompileFlagsConflict(BuilderConfig{Subcommand: "seeds", CacheDir: cache, CommonFlags: "-O2 -march=native", MakeOpts: "-j8"}); err != nil || res.HasConflict {
			t.Fatalf("expected matching settings (MakeOpts ignored), got (%+v, %v)", res, err)
		}
	})

	t.Run("host binpkgs checked only when PrivateKeysDir is set", func(t *testing.T) {
		cache := t.TempDir()
		priv := t.TempDir()
		binpkgDir := filepath.Join(cache, "seeder", "binpkgs", "app-misc")
		if err := os.MkdirAll(binpkgDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(binpkgDir, "foo-1.gpkg.tar"), []byte("pkg"), 0o644); err != nil {
			t.Fatal(err)
		}
		unsigned := BuilderConfig{Subcommand: "all", CacheDir: cache, ExtraUse: "lto"}
		if res, err := CheckCompileFlagsConflict(unsigned); err != nil || res.HasConflict {
			t.Fatalf("unsigned build should ignore host binpkgs, got (%+v, %v)", res, err)
		}
		signed := BuilderConfig{Subcommand: "all", CacheDir: cache, PrivateKeysDir: priv, ExtraUse: "lto"}
		res, err := CheckCompileFlagsConflict(signed)
		if err != nil || !res.HasConflict || res.WorkspaceExists || res.HostBinpkgsCount != 1 || res.HostBinpkgsBytes != 3 || res.HostBinpkgsPath != filepath.Join(cache, "seeder", "binpkgs") || !reflect.DeepEqual(res.ChangedFields, []string{"Extra USE"}) {
			t.Fatalf("expected signed conflict on host binpkgs, got (%+v, %v)", res, err)
		}
	})

	t.Run("corrupt json and symlinked localRepoPath fail closed", func(t *testing.T) {
		cache := t.TempDir()
		_ = os.WriteFile(filepath.Join(cache, "workspace.img"), []byte("ws"), 0o600)
		_ = os.WriteFile(filepath.Join(cache, compileFlagsStateFile), []byte("{bad"), 0o600)
		if _, err := CheckCompileFlagsConflict(BuilderConfig{Subcommand: "all", CacheDir: cache}); err == nil {
			t.Fatal("expected error for corrupt compile-flags-state.json")
		}

		cache2 := t.TempDir()
		symRepo := filepath.Join(t.TempDir(), "sym-repo")
		_ = os.Symlink(t.TempDir(), symRepo)
		if _, err := CheckCompileFlagsConflict(BuilderConfig{Subcommand: "all", CacheDir: cache2, PrivateKeysDir: t.TempDir(), LocalRepoPath: symRepo}); err == nil {
			t.Fatal("expected error for symlinked localRepoPath")
		}
	})
}

func TestCleanForCompileFlagsChangeAndWipeStamp(t *testing.T) {
	cache := t.TempDir()
	outDir := t.TempDir()
	priv := t.TempDir()
	ws := filepath.Join(cache, "workspace.img")
	if err := os.WriteFile(ws, []byte("ws"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SaveCompileSettings(cache, CompileSettings{CommonFlags: "-O2 -march=native"}); err != nil {
		t.Fatal(err)
	}
	binpkg := filepath.Join(cache, "seeder", "binpkgs", "app-misc", "foo-1.gpkg.tar")
	distfile := filepath.Join(cache, "seeder", "distfiles", "foo-1.tar.gz")
	download := filepath.Join(cache, "seeder", "downloads", "stage3.tar.xz")
	exported := filepath.Join(outDir, "matrixos_amd64_dev_kde-20261228.img.zst")
	for _, p := range []string{binpkg, distfile, download, exported} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	app := NewApp()
	app.emitFn = func(context.Context, string, ...any) {}
	app.startup(context.Background())
	defer app.shutdown(context.Background())

	// Invalid localRepoPath must fail before deleting workspace.img.
	symRepo := filepath.Join(t.TempDir(), "sym-repo")
	_ = os.Symlink(t.TempDir(), symRepo)
	if err := app.CleanForCompileFlagsChange(BuilderConfig{
		Subcommand: "all", CacheDir: cache, OutputDir: outDir, PrivateKeysDir: priv, LocalRepoPath: symRepo,
	}); err == nil {
		t.Fatal("expected error for symlinked localRepoPath")
	}
	if _, err := os.Stat(ws); err != nil {
		t.Fatalf("workspace.img must be preserved on validation failure: %v", err)
	}

	cfg := BuilderConfig{
		Subcommand:     "all",
		CacheDir:       cache,
		OutputDir:      outDir,
		PrivateKeysDir: priv,
		CommonFlags:    "-O2 -march=x86-64-v3",
	}
	if err := app.CleanForCompileFlagsChange(cfg); err != nil {
		t.Fatalf("CleanForCompileFlagsChange failed: %v", err)
	}
	if _, err := os.Stat(ws); !os.IsNotExist(err) {
		t.Fatalf("expected workspace.img removed, got err=%v", err)
	}
	if _, ok, err := LoadCompileSettings(cache); err != nil || ok {
		t.Fatalf("expected compile-flags-state.json removed, got ok=%v err=%v", ok, err)
	}
	if _, err := os.Stat(binpkg); !os.IsNotExist(err) {
		t.Fatalf("expected host binpkg removed, got err=%v", err)
	}
	for _, keep := range []string{distfile, download, exported} {
		if _, err := os.Stat(keep); err != nil {
			t.Fatalf("expected %s preserved, got err=%v", keep, err)
		}
	}

	// WipeWorkspaceCache alone preserves the stamp when host binpkgs remain,
	// and clears it when no host binpkgs remain.
	if err := os.WriteFile(ws, []byte("ws2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SaveCompileSettings(cache, CompileSettings{ExtraUse: "lto"}); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(binpkg), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binpkg, []byte("pkg"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := app.WipeWorkspaceCache(cache); err != nil {
		t.Fatalf("WipeWorkspaceCache failed: %v", err)
	}
	if _, ok, err := LoadCompileSettings(cache); err != nil || !ok {
		t.Fatalf("expected stamp preserved while host binpkgs exist, got ok=%v err=%v", ok, err)
	}
	if err := os.RemoveAll(filepath.Join(cache, "seeder", "binpkgs")); err != nil {
		t.Fatal(err)
	}
	// Empty category subdir must not keep the stamp alive.
	if err := os.MkdirAll(filepath.Join(cache, "seeder", "binpkgs", "empty-cat"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := app.WipeWorkspaceCache(cache); err != nil {
		t.Fatalf("WipeWorkspaceCache (absent ws, empty binpkgs dir) failed: %v", err)
	}
	if _, ok, err := LoadCompileSettings(cache); err != nil || ok {
		t.Fatalf("expected stamp cleared when no binpkg files remain, got ok=%v err=%v", ok, err)
	}
	// Repo-contained cacheDir resolves binpkgs via findCacheRepoRoot.
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, ".matrixos"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	confDir := filepath.Join(repo, "conf")
	if err := os.MkdirAll(confDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(confDir, "matrixos.conf"), []byte("[matrixOS]\nRoot=./\nConfRoot=./\nArtifactsRoot=out/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	repoCache := filepath.Join(repo, "out", "appimage-cache")
	repoBinpkg := filepath.Join(repo, "out", "seeder", "binpkgs", "cat", "p-1.gpkg.tar")
	if err := os.MkdirAll(repoCache, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(repoBinpkg), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(repoBinpkg, []byte("pkg"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := SaveCompileSettings(repoCache, CompileSettings{CommonFlags: "-O2 -march=native"}); err != nil {
		t.Fatal(err)
	}
	if err := app.WipeWorkspaceCache(repoCache); err != nil {
		t.Fatalf("WipeWorkspaceCache (repoCache) failed: %v", err)
	}
	if _, ok, err := LoadCompileSettings(repoCache); err != nil || !ok {
		t.Fatalf("expected stamp preserved for repo-contained host binpkgs, got ok=%v err=%v", ok, err)
	}
	if err := app.CleanForCompileFlagsChange(BuilderConfig{Subcommand: "all", CacheDir: cache, OutputDir: outDir}); err != nil {
		t.Fatalf("CleanForCompileFlagsChange should succeed when workspace.img is absent, got %v", err)
	}

	// Busy guard.
	_, cancel, ok := app.runner.tryStart(context.Background(), "build")
	if !ok {
		t.Fatal("failed to simulate running build")
	}
	defer app.runner.finish(cancel)
	if err := app.CleanForCompileFlagsChange(cfg); err == nil {
		t.Fatal("expected error while build is running")
	}
}
