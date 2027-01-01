package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDefaultVMResourcesAndMissingINIKeys(t *testing.T) {
	memCases := []struct {
		avail    int
		hasAvail bool
		total    int
		want     int
	}{
		{24, true, 30, 12},
		{0, true, 32, minVMMemoryGiB}, // <1 GiB available must clamp to min, NOT fall back to total/2
		{0, false, 30, 15},            // absent MemAvailable falls back to total/2
		{3, true, 16, 2},
		{0, false, 0, defaultFallbackVMMemoryGiB},
		{0, false, -8, defaultFallbackVMMemoryGiB},
		{600, true, 600, maxVMMemoryGiB},
	}
	for _, tc := range memCases {
		if got := defaultVMMemoryGiB(tc.avail, tc.hasAvail, tc.total); got != tc.want {
			t.Errorf("defaultVMMemoryGiB(%d, %t, %d) = %d, want %d", tc.avail, tc.hasAvail, tc.total, got, tc.want)
		}
	}
	cpuCases := []struct {
		host, want int
	}{
		{12, 6},
		{1, 1},
		{0, defaultFallbackVMCPUs},
		{-4, defaultFallbackVMCPUs},
		{512, maxVMCPUs},
	}
	for _, tc := range cpuCases {
		if got := defaultVMCPUs(tc.host); got != tc.want {
			t.Errorf("defaultVMCPUs(%d) = %d, want %d", tc.host, got, tc.want)
		}
	}

	// Missing, zero, negative, or non-numeric [AppImage] VM keys fall back to valid defaults.
	dir := t.TempDir()
	cases := []struct {
		name string
		body string
	}{
		{"missing keys", "[Imager]\nBootloader=systemd-boot\n"},
		{"zero and non-numeric", "[AppImage]\nVMMemoryGiB=0\nVMCPUs=bad\n"},
		{"negative values", "[AppImage]\nVMMemoryGiB=-4\nVMCPUs=-2\n"},
	}
	for _, tc := range cases {
		path := filepath.Join(dir, tc.name+".conf")
		if err := os.WriteFile(path, []byte(tc.body), 0o644); err != nil {
			t.Fatal(err)
		}
		loaded, err := LoadConfig(path)
		if err != nil {
			t.Fatalf("%s: LoadConfig failed: %v", tc.name, err)
		}
		if err := validateVMResources(loaded.VMMemoryGiB, loaded.VMCPUs); err != nil {
			t.Fatalf("%s: loaded invalid VM resources (%d,%d): %v", tc.name, loaded.VMMemoryGiB, loaded.VMCPUs, err)
		}
	}
}

func TestConfigRoundTripAndPermissions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "profile.conf")

	cfg := DefaultConfig()
	if cfg.DiskSizeGiB != defaultDiskSizeGiB || defaultDiskSizeGiB != 300 {
		t.Fatalf("DefaultConfig().DiskSizeGiB = %d, want 300", cfg.DiskSizeGiB)
	}
	cfg.Subcommand = "images"
	cfg.Flavors = []string{"00-bedrock", "10-server"}
	cfg.Encryption = true
	cfg.EncryptionKey = "super-secret-pass"
	cfg.VMMemoryGiB = 12
	cfg.VMCPUs = 6
	cfg.DiskSizeGiB = 80
	cfg.DiskCacheMode = "unsafe"
	cfg.Bootloader = "grub"
	cfg.BootFilesystemType = "btrfs"
	cfg.ImageSize = "40G"
	cfg.EnableGpg = true
	cfg.CacheDir = filepath.Join(dir, "cache")
	cfg.OutputDir = filepath.Join(dir, "out")

	if err := SaveConfig(path, cfg); err != nil {
		t.Fatalf("SaveConfig failed: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat failed: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 for encrypted config, got %o", info.Mode().Perm())
	}

	loaded, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if loaded.Subcommand != "images" || loaded.Bootloader != "grub" || loaded.BootFilesystemType != "btrfs" {
		t.Fatalf("unexpected loaded config: %+v", loaded)
	}
	if loaded.VMMemoryGiB != 12 || loaded.VMCPUs != 6 || loaded.DiskSizeGiB != 80 || loaded.DiskCacheMode != "unsafe" || !loaded.EnableGpg {
		t.Fatalf("unexpected loaded VM/GPG settings: %+v", loaded)
	}
	if got := DefaultConfig().DiskCacheMode; got != "writeback" {
		t.Fatalf("DefaultConfig().DiskCacheMode = %q, want writeback", got)
	}
	for _, bad := range []string{"none", "writethrough", "unsafe,readonly=on"} {
		badCfg := DefaultConfig()
		badCfg.DiskCacheMode = bad
		if err := badCfg.Validate("build"); err == nil {
			t.Errorf("expected Validate error for DiskCacheMode=%q", bad)
		}
	}
	if strings.Join(loaded.Flavors, ",") != "00-bedrock,10-server" {
		t.Fatalf("unexpected flavors: %v", loaded.Flavors)
	}
}

func TestConfigSaveUnencryptedPermissions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "plain.conf")
	cfg := DefaultConfig()
	cfg.Encryption = false
	cfg.EncryptionKey = ""
	if err := SaveConfig(path, cfg); err != nil {
		t.Fatalf("SaveConfig failed: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat failed: %v", err)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("expected 0644 for unencrypted config, got %o", info.Mode().Perm())
	}

	// Overwriting an existing 0644 file with EncryptionKey must tighten to 0600.
	cfg.Encryption = true
	cfg.EncryptionKey = "super-secret"
	if err := SaveConfig(path, cfg); err != nil {
		t.Fatalf("SaveConfig encrypted overwrite failed: %v", err)
	}
	info, err = os.Stat(path)
	if err != nil {
		t.Fatalf("Stat after overwrite failed: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 after overwriting 0644 with EncryptionKey, got %o", info.Mode().Perm())
	}

	// Loading an unencrypted INI with EncryptionKey must not leak EncryptionKey.
	unenc := filepath.Join(dir, "unenc.conf")
	if err := os.WriteFile(unenc, []byte("[Imager]\nEncryption=false\nEncryptionKey=LeakMe\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadConfig(unenc)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if loaded.EncryptionKey != "" {
		t.Fatalf("expected empty EncryptionKey when Encryption=false, got %q", loaded.EncryptionKey)
	}

	// Duplicate flavors must be deduplicated instead of counting as all 4.
	dupCfg := DefaultConfig()
	dupCfg.Flavors = []string{"00-bedrock", "00-bedrock", "00-bedrock", "00-bedrock"}
	if got := dupCfg.onlySeedersCSV(); got != "00-bedrock" {
		t.Fatalf("expected deduplicated onlySeedersCSV=00-bedrock, got %q", got)
	}
}

func TestRenderRunEnvRejectsInjection(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*BuilderConfig)
		action string
	}{
		{"newline in git repo", func(c *BuilderConfig) { c.GitRepo = "https://x\nACTION=clean-chroots" }, "build"},
		{"invalid subcmd", func(c *BuilderConfig) { c.Subcommand = "all;id" }, "build"},
		{"invalid action", func(c *BuilderConfig) {}, "rm"},
		{"invalid flavor", func(c *BuilderConfig) { c.Flavors = []string{"00-bedrock;id"} }, "build"},
		{"invalid branch", func(c *BuilderConfig) { c.GitBranch = "main$(id)" }, "build"},
		{"leading dash branch", func(c *BuilderConfig) { c.GitBranch = "--all" }, "build"},
		{"dotdot branch", func(c *BuilderConfig) { c.GitBranch = "main..other" }, "build"},
		{"empty cache dir", func(c *BuilderConfig) { c.CacheDir = "  " }, "build"},
		{"empty output dir", func(c *BuilderConfig) { c.OutputDir = "" }, "build"},
		{"invalid git repo flag", func(c *BuilderConfig) { c.GitRepo = "--upload-pack=evil" }, "build"},
		{"encryption without key", func(c *BuilderConfig) { c.Encryption = true; c.EncryptionKey = "" }, "build"},
		{"tiny vm ram", func(c *BuilderConfig) { c.VMMemoryGiB = 1 }, "build"},
		{"oversized vm ram", func(c *BuilderConfig) { c.VMMemoryGiB = maxVMMemoryGiB + 1 }, "build"},
		{"zero vm cpus", func(c *BuilderConfig) { c.VMCPUs = 0 }, "build"},
		{"oversized vm cpus", func(c *BuilderConfig) { c.VMCPUs = maxVMCPUs + 1 }, "build"},
		{"tiny disk", func(c *BuilderConfig) { c.DiskSizeGiB = 10 }, "build"},
		{"oversized disk", func(c *BuilderConfig) { c.DiskSizeGiB = maxDiskSizeGiB + 1 }, "build"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultConfig()
			tc.mutate(&cfg)
			if _, err := RenderRunEnv(tc.action, cfg); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestRenderRunEnvAndDropInConf(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Flavors = []string{"00-bedrock", "21-cosmic"}
	cfg.LocalRepoPath = "/home/user/matrixos"
	cfg.Bootloader = "systemd-boot"
	cfg.EnableGpg = false
	cfg.Resume = true

	env, err := RenderRunEnv("build", cfg)
	if err != nil {
		t.Fatalf("RenderRunEnv failed: %v", err)
	}
	for _, want := range []string{
		"ACTION=build\n",
		"SUBCMD=all\n",
		"ONLY_SEEDERS=00-bedrock,21-cosmic\n",
		"RESUME=true\n",
		"GIT_REPO=\n",
	} {
		if !strings.Contains(env, want) {
			t.Errorf("run.env missing %q:\n%s", want, env)
		}
	}

	dropIn, err := RenderDropInConf(cfg)
	if err != nil {
		t.Fatalf("RenderDropInConf failed: %v", err)
	}
	if !strings.Contains(dropIn, "Bootloader=systemd-boot") || !strings.Contains(dropIn, "Gpg=false") {
		t.Fatalf("unexpected drop-in:\n%s", dropIn)
	}
	if !strings.Contains(dropIn, "UseLocalGitRepoInsideChroot=true") {
		t.Fatalf("expected UseLocalGitRepoInsideChroot=true when LocalRepoPath is set:\n%s", dropIn)
	}
	if strings.Contains(dropIn, "[AppImage]") {
		t.Fatalf("drop-in must not contain [AppImage] section:\n%s", dropIn)
	}

	t.Run("bootloader and boot filesystem compatibility", func(t *testing.T) {
		grubRepo := t.TempDir()
		if err := os.WriteFile(filepath.Join(grubRepo, ".matrixos"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(grubRepo, "conf"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(grubRepo, "conf", "matrixos.conf"), []byte("[Imager]\nBootloader=grub\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		unsetRepo := t.TempDir()
		if err := os.WriteFile(filepath.Join(unsetRepo, ".matrixos"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(unsetRepo, "conf"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(unsetRepo, "conf", "matrixos.conf"), []byte("[matrixOS]\nOsName=matrixos\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			bl, fs, localRepo string
			wantErr           bool
		}{
			{"", "", "", false},
			{"", "btrfs", "", true},        // default matrixos.conf uses systemd-boot
			{"", "btrfs", grubRepo, false}, // local repo defaults to grub
			{"", "btrfs", unsetRepo, true}, // local repo omitting Bootloader uses systemd-boot (never falls through)
			{"systemd-boot", "", "", false},
			{"systemd-boot", "vfat", "", false},
			{"grub", "vfat", "", false},
			{"grub", "btrfs", "", false},
			{"systemd-boot", "btrfs", "", true},
			{"grub", "ext4", "", true},
			{"lilo", "vfat", "", true},
		} {
			c := cfg
			c.Bootloader = tc.bl
			c.BootFilesystemType = tc.fs
			c.LocalRepoPath = tc.localRepo
			err := c.Validate("build")
			if tc.wantErr && err == nil {
				t.Errorf("Validate(%q, %q, localRepo=%q): expected error, got nil", tc.bl, tc.fs, tc.localRepo)
			} else if !tc.wantErr && err != nil {
				t.Errorf("Validate(%q, %q, localRepo=%q): unexpected error: %v", tc.bl, tc.fs, tc.localRepo, err)
			}
		}
	})

	t.Run("empty imager fields validate and omit overrides", func(t *testing.T) {
		emptyCfg := cfg
		emptyCfg.Bootloader = ""
		emptyCfg.BootFilesystemType = ""
		emptyCfg.ImageSize = ""
		for _, act := range []string{"check", "clean-chroots", "build"} {
			if err := emptyCfg.Validate(act); err != nil {
				t.Fatalf("Validate(%q) with empty imager fields failed: %v", act, err)
			}
		}
		out, err := RenderDropInConf(emptyCfg)
		if err != nil {
			t.Fatalf("RenderDropInConf failed: %v", err)
		}
		for _, key := range []string{"Bootloader=", "BootFilesystemType=", "ImageSize="} {
			if strings.Contains(out, key) {
				t.Fatalf("expected %q omitted when empty, got:\n%s", key, out)
			}
		}
	})
}

func TestDefaultConfigDetectsMatrixOSRoot(t *testing.T) {
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()

	// Helper creating a synthetic matrixOS root with .matrixos + conf/matrixos.conf.
	makeRepo := func(t *testing.T, artifacts, images, bootloader, imgSize string) string {
		t.Helper()
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, ".matrixos"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(root, "conf"), 0o755); err != nil {
			t.Fatal(err)
		}
		conf := "[matrixOS]\nRoot=./\nArtifactsRoot=" + artifacts + "\n\n[Imager]\nImagesDir=" + images + "\nBootloader=" + bootloader + "\nImageSize=" + imgSize + "\nEncryption=false\nEncryptionKey=SecretShouldNotLeak\n"
		if err := os.WriteFile(filepath.Join(root, "conf", "matrixos.conf"), []byte(conf), 0o644); err != nil {
			t.Fatal(err)
		}
		return root
	}

	t.Run("from nested CWD inside repo", func(t *testing.T) {
		root := makeRepo(t, "custom-out/", "imgs/", "grub", "48G")
		nested := filepath.Join(root, "dev", "appimage")
		if err := os.MkdirAll(nested, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("APPIMAGE", "")
		if err := os.Chdir(nested); err != nil {
			t.Fatal(err)
		}
		cfg := DefaultConfig()
		wantCache := filepath.Join(root, "custom-out", "appimage", "cache")
		wantOut := filepath.Join(root, "custom-out", "imgs")
		if cfg.CacheDir != wantCache || cfg.OutputDir != wantOut {
			t.Fatalf("got CacheDir=%q OutputDir=%q, want %q and %q", cfg.CacheDir, cfg.OutputDir, wantCache, wantOut)
		}
		if cfg.Bootloader != "grub" || cfg.ImageSize != "48G" {
			t.Fatalf("expected conf/matrixos.conf defaults, got Bootloader=%q ImageSize=%q", cfg.Bootloader, cfg.ImageSize)
		}
		if cfg.EncryptionKey != "" {
			t.Fatalf("expected empty EncryptionKey when Encryption=false, got %q", cfg.EncryptionKey)
		}
	})

	t.Run("from APPIMAGE path when CWD is outside repo", func(t *testing.T) {
		root := makeRepo(t, "out/", "images/", "systemd-boot", "32G")
		outside := t.TempDir()
		appDir := filepath.Join(root, "out", "appimage")
		if err := os.MkdirAll(appDir, 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("APPIMAGE", filepath.Join(appDir, "matrixOS-Builder-x86_64.AppImage"))
		if err := os.Chdir(outside); err != nil {
			t.Fatal(err)
		}
		cfg := DefaultConfig()
		wantCache := filepath.Join(root, "out", "appimage", "cache")
		wantOut := filepath.Join(root, "out", "images")
		if cfg.CacheDir != wantCache || cfg.OutputDir != wantOut {
			t.Fatalf("got CacheDir=%q OutputDir=%q, want %q and %q", cfg.CacheDir, cfg.OutputDir, wantCache, wantOut)
		}
	})

	t.Run("standalone fallback outside any repo", func(t *testing.T) {
		outside := t.TempDir()
		fakeHome := t.TempDir()
		t.Setenv("APPIMAGE", "")
		t.Setenv("MATRIXOS_APPIMAGE_ASSETS", "")
		t.Setenv("HOME", fakeHome)
		if err := os.Chdir(outside); err != nil {
			t.Fatal(err)
		}
		cfg := DefaultConfig()
		wantCache := filepath.Join(fakeHome, "matrixos", "out", "appimage", "cache")
		wantOut := filepath.Join(fakeHome, "matrixos", "out", "images")
		if cfg.CacheDir != wantCache || cfg.OutputDir != wantOut {
			t.Fatalf("got CacheDir=%q OutputDir=%q, want %q and %q", cfg.CacheDir, cfg.OutputDir, wantCache, wantOut)
		}
		if len(cfg.Flavors) != 0 {
			t.Fatalf("expected no hardcoded flavors without a repo, got %v", cfg.Flavors)
		}
		if cfg.GitRepo != "" || cfg.Bootloader != "" || cfg.BootFilesystemType != "" || cfg.ImageSize != "" {
			t.Fatalf("expected empty repo defaults without a repo, got GitRepo=%q Bootloader=%q BootFS=%q ImageSize=%q",
				cfg.GitRepo, cfg.Bootloader, cfg.BootFilesystemType, cfg.ImageSize)
		}
		if strings.Contains(cfg.CacheDir, ".cache/matrixos-builder") || strings.Contains(cfg.OutputDir, "matrixos-images") {
			t.Fatalf("unexpected legacy paths: CacheDir=%q OutputDir=%q", cfg.CacheDir, cfg.OutputDir)
		}
	})

	t.Run("private keys auto-detection and confinement", func(t *testing.T) {
		root := makeRepo(t, "out/", "images/", "systemd-boot", "32G")
		if err := os.WriteFile(filepath.Join(root, "conf", "matrixos.conf"), []byte(
			"[matrixOS]\nRoot=./\nArtifactsRoot=out/\nPrivateGitRepoPath=private/\n\n[Ostree]\nGpg=true\n",
		), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Setenv("APPIMAGE", "")
		if err := os.Chdir(root); err != nil {
			t.Fatal(err)
		}
		// Missing private/ -> unsigned default.
		cfg := DefaultConfig()
		if cfg.PrivateKeysDir != "" || cfg.EnableGpg {
			t.Fatalf("missing private/ should stay unsigned, got PrivateKeysDir=%q EnableGpg=%t", cfg.PrivateKeysDir, cfg.EnableGpg)
		}
		// Empty private/ -> unsigned default.
		privDir := filepath.Join(root, "private")
		if err := os.MkdirAll(privDir, 0o700); err != nil {
			t.Fatal(err)
		}
		cfg = DefaultConfig()
		if cfg.PrivateKeysDir != "" || cfg.EnableGpg {
			t.Fatalf("empty private/ should stay unsigned, got PrivateKeysDir=%q EnableGpg=%t", cfg.PrivateKeysDir, cfg.EnableGpg)
		}
		// Non-empty private/ -> auto-detected and inherits Ostree.Gpg=true.
		if err := os.WriteFile(filepath.Join(privDir, "dummy"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		cfg = DefaultConfig()
		if cfg.PrivateKeysDir != privDir || !cfg.EnableGpg {
			t.Fatalf("non-empty private/ should auto-detect and enable GPG, got PrivateKeysDir=%q EnableGpg=%t", cfg.PrivateKeysDir, cfg.EnableGpg)
		}
		// Escaping PrivateGitRepoPath outside repo must be rejected.
		outside := t.TempDir()
		if err := os.WriteFile(filepath.Join(outside, "key"), []byte("k"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "conf", "matrixos.conf"), []byte(
			"[matrixOS]\nRoot=./\nArtifactsRoot=out/\nPrivateGitRepoPath="+outside+"\n\n[Ostree]\nGpg=true\n",
		), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg = DefaultConfig()
		if cfg.PrivateKeysDir != "" || cfg.EnableGpg {
			t.Fatalf("escaping PrivateGitRepoPath must not auto-detect, got PrivateKeysDir=%q EnableGpg=%t", cfg.PrivateKeysDir, cfg.EnableGpg)
		}
		// Hostile matrixOS.Root=/ with PrivateGitRepoPath=/etc must be confined to markerDir, not Root.
		for _, hostileConf := range []string{
			"[matrixOS]\nRoot=/\nArtifactsRoot=out/\nPrivateGitRepoPath=/etc\n\n[Ostree]\nGpg=true\n",
			"[matrixOS]\nRoot=../../\nArtifactsRoot=out/\nPrivateGitRepoPath=" + outside + "\n\n[Ostree]\nGpg=true\n",
		} {
			if err := os.WriteFile(filepath.Join(root, "conf", "matrixos.conf"), []byte(hostileConf), 0o644); err != nil {
				t.Fatal(err)
			}
			cfg = DefaultConfig()
			if cfg.PrivateKeysDir != "" || cfg.EnableGpg {
				t.Fatalf("hostile Root bypass detected: PrivateKeysDir=%q EnableGpg=%t for:\n%s", cfg.PrivateKeysDir, cfg.EnableGpg, hostileConf)
			}
		}
		// Symlinks pointing outside, to repo root, or to .git must be rejected.
		if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		for name, target := range map[string]string{
			"link-out":  outside,
			"link-root": ".",
			"link-git":  filepath.Join(root, ".git"),
		} {
			lp := filepath.Join(root, name)
			if err := os.Symlink(target, lp); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "conf", "matrixos.conf"), []byte(
				"[matrixOS]\nRoot=./\nArtifactsRoot=out/\nPrivateGitRepoPath="+name+"\n\n[Ostree]\nGpg=true\n",
			), 0o644); err != nil {
				t.Fatal(err)
			}
			cfg = DefaultConfig()
			if cfg.PrivateKeysDir != "" || cfg.EnableGpg {
				t.Fatalf("symlink %s -> %s must not auto-detect, got PrivateKeysDir=%q EnableGpg=%t", name, target, cfg.PrivateKeysDir, cfg.EnableGpg)
			}
		}
	})

	t.Run("embedded repo snapshot provides defaults and flavors", func(t *testing.T) {
		outside := t.TempDir()
		fakeHome := t.TempDir()
		assets := t.TempDir()
		repo := filepath.Join(assets, "repo")
		if err := os.MkdirAll(filepath.Join(repo, "conf"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, ".matrixos"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		ini := `[matrixOS]
Root=./
ArtifactsRoot=out/
GitRepo=https://example.com/custom.git

[Seeder]
SeedersDir=build/seeders
ChrootSeedersDir=/matrixos/build/seeders
SeederDisabledFileName=.disabled
ChrootExecutableName=chroot.sh
PrepperExecutableName=prepper.sh
PostBuildExecutableName=poster.sh

[Imager]
ImagesDir=images/
Bootloader=grub
ImageSize=48G
`
		if err := os.WriteFile(filepath.Join(repo, "conf", "matrixos.conf"), []byte(ini), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, fl := range []string{"00-base", "10-custom"} {
			sdir := filepath.Join(repo, "build", "seeders", fl)
			if err := os.MkdirAll(sdir, 0o755); err != nil {
				t.Fatal(err)
			}
			for _, f := range []string{"chroot.sh", "prepper.sh", "poster.sh"} {
				if err := os.WriteFile(filepath.Join(sdir, f), []byte("#!/bin/sh\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
		}

		t.Setenv("APPIMAGE", "")
		t.Setenv("HOME", fakeHome)
		t.Setenv("MATRIXOS_APPIMAGE_ASSETS", assets)
		if err := os.Chdir(outside); err != nil {
			t.Fatal(err)
		}
		cfg := DefaultConfig()
		wantCache := filepath.Join(fakeHome, "matrixos", "out", "appimage", "cache")
		wantOut := filepath.Join(fakeHome, "matrixos", "out", "images")
		if cfg.CacheDir != wantCache || cfg.OutputDir != wantOut {
			t.Fatalf("expected home paths when using embedded repo, got CacheDir=%q OutputDir=%q", cfg.CacheDir, cfg.OutputDir)
		}
		if cfg.GitRepo != "https://example.com/custom.git" || cfg.Bootloader != "grub" || cfg.ImageSize != "48G" {
			t.Fatalf("expected embedded config defaults, got %+v", cfg)
		}
		if strings.Join(cfg.Flavors, ",") != "00-base,10-custom" {
			t.Fatalf("expected discovered flavors [00-base 10-custom], got %v", cfg.Flavors)
		}
		if got := DiscoverFlavors(""); strings.Join(got, ",") != "00-base,10-custom" {
			t.Fatalf("DiscoverFlavors(\"\") = %v, want [00-base 10-custom]", got)
		}
	})

	t.Run("onlySeedersCSV checks set equality not just length", func(t *testing.T) {
		t.Setenv("APPIMAGE", "")
		t.Setenv("MATRIXOS_APPIMAGE_ASSETS", "")
		if err := os.Chdir(origWD); err != nil {
			t.Fatal(err)
		}
		cfg := DefaultConfig()
		all := DiscoverFlavors("")
		if len(all) < 2 {
			t.Fatalf("expected at least 2 flavors, got %v", all)
		}
		sameLenDifferent := append([]string(nil), all...)
		sameLenDifferent[len(sameLenDifferent)-1] = "99-other"
		cfg.Flavors = sameLenDifferent
		got := cfg.onlySeedersCSV()
		want := strings.Join(sameLenDifferent, ",")
		if got != want {
			t.Fatalf("onlySeedersCSV() = %q, want %q", got, want)
		}
	})
}

func TestValidateImageSize(t *testing.T) {
	base := DefaultConfig()
	base.CacheDir = "/tmp/c"
	base.OutputDir = "/tmp/o"
	base.Flavors = nil

	for _, valid := range []string{"", "32G", "32g", "512M", "1T", "1024K", "4096"} {
		cfg := base
		cfg.ImageSize = valid
		if err := cfg.Validate("build"); err != nil {
			t.Errorf("expected valid ImageSize %q, got error: %v", valid, err)
		}
	}
	for _, invalid := range []string{"0G", "-10G", "+32G", " 32G", "32G ", "32G\n", "abc", "32X", "32P", "16777217T", "17179869185G", "8388608T"} {
		cfg := base
		cfg.ImageSize = invalid
		if err := cfg.Validate("build"); err == nil {
			t.Errorf("expected error for invalid ImageSize %q", invalid)
		}
	}
}

func TestValidateAndRenderCleanAction(t *testing.T) {
	cfg := DefaultConfig()
	cfg.CacheDir = "/tmp/c"
	cfg.OutputDir = "/tmp/o"

	if err := cfg.Validate("clean"); err == nil {
		t.Fatal("expected error for clean action without CleanTargets")
	}
	cfg.CleanTargets = []string{"host-images"}
	if err := cfg.Validate("clean"); err == nil {
		t.Fatal("expected error for host target in Stage 0 clean validation")
	}
	cfg.CleanTargets = []string{"logs"}
	cfg.CleanChroots = []string{"bedrock-20261221"}
	if err := cfg.Validate("clean"); err == nil {
		t.Fatal("expected error for CleanChroots without chroots target")
	}
	cfg.CleanTargets = []string{"chroots"}
	cfg.CleanChroots = []string{"../evil"}
	if err := cfg.Validate("clean"); err == nil {
		t.Fatal("expected error for invalid CleanChroots entry")
	}
	cfg.CleanChroots = []string{"bedrock-20261221"}
	if err := cfg.Validate("build"); err == nil {
		t.Fatal("expected error for CleanChroots on non-clean action")
	}
	cfg.CleanTargets = []string{"logs", "chroots", "logs"}
	cfg.CleanChroots = []string{"bedrock-20261221", "server-20261221", "bedrock-20261221"}
	env, err := RenderRunEnv("clean", cfg)
	if err != nil {
		t.Fatalf("RenderRunEnv(clean) failed: %v", err)
	}
	for _, want := range []string{"ACTION=clean\n", "CLEAN_TARGETS=chroots,logs\n", "CLEAN_CHROOTS=bedrock-20261221,server-20261221\n"} {
		if !strings.Contains(env, want) {
			t.Errorf("missing %q in:\n%s", want, env)
		}
	}

	cfg.CleanImages = []string{"keep-me.img.xz"}
	if err := cfg.Validate("clean"); err == nil {
		t.Fatal("expected error for CleanImages without images target")
	}
	if err := cfg.Validate("build"); err == nil {
		t.Fatal("expected error for CleanImages on non-clean action")
	}
	cfg.CleanTargets = []string{"images", "chroots"}
	cfg.CleanImages = []string{"a-20261221.img.xz", "b-20261221.img.xz", "a-20261221.img.xz"}
	env, err = RenderRunEnv("clean", cfg)
	if err != nil {
		t.Fatalf("RenderRunEnv(clean images) failed: %v", err)
	}
	if !strings.Contains(env, "CLEAN_IMAGES=a-20261221.img.xz,b-20261221.img.xz\n") {
		t.Errorf("missing CLEAN_IMAGES in:\n%s", env)
	}
}

func TestValidateAndRenderShellAction(t *testing.T) {
	cfg := DefaultConfig()
	cfg.CacheDir = "/tmp/c"
	cfg.OutputDir = "/tmp/o"
	cfg.EnterTarget = "00-bedrock"
	if err := cfg.Validate("shell"); err == nil {
		t.Fatal("expected error for EnterTarget with shell action")
	}
	cfg.EnterTarget = ""
	cfg.EnterTerm = "xterm;id"
	if err := cfg.Validate("shell"); err == nil {
		t.Fatal("expected error for invalid EnterTerm with shell action")
	}
	cfg.EnterTerm = strings.Repeat("x", 65)
	if err := cfg.Validate("shell"); err == nil {
		t.Fatal("expected error for >64-char EnterTerm with shell action")
	}
	cfg.EnterTerm = "xterm-256color"
	cfg.EnterRows = 999
	if err := cfg.Validate("shell"); err == nil {
		t.Fatal("expected error for out-of-range EnterRows with shell action")
	}
	cfg.EnterRows = 36
	cfg.EnterCols = 110
	env, err := RenderRunEnv("shell", cfg)
	if err != nil {
		t.Fatalf("RenderRunEnv(shell) failed: %v", err)
	}
	for _, want := range []string{
		"ACTION=shell\n",
		"ENTER_TERM=xterm-256color\n",
		"ENTER_ROWS=36\n",
		"ENTER_COLS=110\n",
	} {
		if !strings.Contains(env, want) {
			t.Errorf("missing %q in:\n%s", want, env)
		}
	}
	if strings.Contains(env, "ENTER_TARGET=") {
		t.Errorf("unexpected ENTER_TARGET in shell run.env:\n%s", env)
	}
}

func TestValidateAndRenderEnterAndListActions(t *testing.T) {
	cfg := DefaultConfig()
	cfg.CacheDir = "/tmp/c"
	cfg.OutputDir = "/tmp/o"

	if err := cfg.Validate("list-chroots"); err != nil {
		t.Fatalf("Validate(list-chroots) failed: %v", err)
	}
	if err := cfg.Validate("grow-workspace"); err != nil {
		t.Fatalf("Validate(grow-workspace) failed: %v", err)
	}
	badDisk := cfg
	badDisk.DiskSizeGiB = minDiskSizeGiB - 1
	if err := badDisk.Validate("grow-workspace"); err == nil {
		t.Fatal("expected error for grow-workspace with undersized DiskSizeGiB")
	}
	badClean := cfg
	badClean.CleanChroots = []string{"bedrock-20261221"}
	if err := badClean.Validate("grow-workspace"); err == nil {
		t.Fatal("expected error for grow-workspace with CleanChroots set")
	}
	if err := cfg.Validate("enter"); err == nil {
		t.Fatal("expected error for enter without EnterTarget")
	}
	cfg.EnterTarget = "../escape"
	if err := cfg.Validate("enter"); err == nil {
		t.Fatal("expected error for invalid EnterTarget")
	}
	cfg.EnterTarget = "00-bedrock"
	cfg.EnterTerm = "xterm-256color"
	cfg.EnterRows = 40
	cfg.EnterCols = 120
	env, err := RenderRunEnv("enter", cfg)
	if err != nil {
		t.Fatalf("RenderRunEnv(enter) failed: %v", err)
	}
	for _, want := range []string{
		"ACTION=enter\n",
		"ENTER_TARGET=00-bedrock\n",
		"ENTER_TERM=xterm-256color\n",
		"ENTER_ROWS=40\n",
		"ENTER_COLS=120\n",
	} {
		if !strings.Contains(env, want) {
			t.Errorf("missing %q in:\n%s", want, env)
		}
	}
}

func TestDefaultBootVMResources(t *testing.T) {
	if got := defaultBootMemoryGiB(4, true, 16); got != 2 {
		t.Fatalf("low avail RAM: got %d, want 2", got)
	}
	if got := defaultBootMemoryGiB(12, true, 32); got != 6 {
		t.Fatalf("mid avail RAM: got %d, want 6", got)
	}
	if got := defaultBootMemoryGiB(64, true, 128); got != 8 {
		t.Fatalf("high avail RAM should cap at 8, got %d", got)
	}
	if got := defaultBootMemoryGiB(0, false, 0); got != defaultFallbackBootMemoryGiB {
		t.Fatalf("unreadable meminfo fallback: got %d, want %d", got, defaultFallbackBootMemoryGiB)
	}
	if got := defaultBootMemoryGiB(0, true, 32); got != minVMMemoryGiB {
		t.Fatalf("zero avail with hasAvail=true: got %d, want %d", got, minVMMemoryGiB)
	}
	if got := defaultBootMemoryGiB(0, false, 12); got != 6 {
		t.Fatalf("MemTotal fallback (12 GiB): got %d, want 6", got)
	}
	if got := defaultBootCPUs(1); got != minVMCPUs {
		t.Fatalf("1-core host: got %d, want %d", got, minVMCPUs)
	}
	if got := defaultBootCPUs(2); got != 1 {
		t.Fatalf("2-core host: got %d, want 1", got)
	}
	if got := defaultBootCPUs(12); got != 6 {
		t.Fatalf("12-core host: got %d, want 6", got)
	}
	if got := defaultBootCPUs(32); got != 8 {
		t.Fatalf("32-core host should cap at 8, got %d", got)
	}
	if got := defaultBootCPUs(0); got != defaultFallbackVMCPUs {
		t.Fatalf("unknown CPU fallback: got %d, want %d", got, defaultFallbackVMCPUs)
	}
}

func TestBootVMConfigSaveLoadAndValidate(t *testing.T) {
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.CacheDir = filepath.Join(dir, "cache")
	cfg.OutputDir = filepath.Join(dir, "out")
	cfg.BootMemoryGiB = 6
	cfg.BootCPUs = 5

	cfgPath := filepath.Join(dir, "profile.conf")
	if err := SaveConfig(cfgPath, cfg); err != nil {
		t.Fatalf("SaveConfig failed: %v", err)
	}
	loaded, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if loaded.BootMemoryGiB != 6 || loaded.BootCPUs != 5 {
		t.Fatalf("loaded Boot=(%d GiB, %d CPUs), want (6, 5)", loaded.BootMemoryGiB, loaded.BootCPUs)
	}

	// RenderDropInConf (Stage 0 99-appimage.conf) must never include Boot VM keys.
	dropIn, err := RenderDropInConf(cfg)
	if err != nil {
		t.Fatalf("RenderDropInConf failed: %v", err)
	}
	if strings.Contains(dropIn, "BootMemoryGiB") || strings.Contains(dropIn, "BootCPUs") {
		t.Fatalf("unexpected Boot VM keys in drop-in:\n%s", dropIn)
	}

	// Exact boundary round-trips.
	for _, tc := range []struct{ mem, cpus int }{
		{minVMMemoryGiB, minVMCPUs},
		{maxVMMemoryGiB, maxVMCPUs},
	} {
		bc := cfg
		bc.BootMemoryGiB, bc.BootCPUs = tc.mem, tc.cpus
		bp := filepath.Join(dir, fmt.Sprintf("b-%d-%d.conf", tc.mem, tc.cpus))
		if err := SaveConfig(bp, bc); err != nil {
			t.Fatalf("SaveConfig boundary (%d,%d): %v", tc.mem, tc.cpus, err)
		}
		bl, err := LoadConfig(bp)
		if err != nil {
			t.Fatalf("LoadConfig boundary (%d,%d): %v", tc.mem, tc.cpus, err)
		}
		if bl.BootMemoryGiB != tc.mem || bl.BootCPUs != tc.cpus {
			t.Fatalf("boundary round-trip got (%d,%d), want (%d,%d)", bl.BootMemoryGiB, bl.BootCPUs, tc.mem, tc.cpus)
		}
	}

	// Zero-value struct literal passes Validate and omits keys in SaveConfig.
	zeroCfg := cfg
	zeroCfg.BootMemoryGiB, zeroCfg.BootCPUs = 0, 0
	zeroPath := filepath.Join(dir, "zero.conf")
	if err := SaveConfig(zeroPath, zeroCfg); err != nil {
		t.Fatalf("SaveConfig(zero) failed: %v", err)
	}
	zeroBytes, err := os.ReadFile(zeroPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(zeroBytes), "BootMemoryGiB") || strings.Contains(string(zeroBytes), "BootCPUs") {
		t.Fatalf("expected zero Boot VM keys omitted from INI:\n%s", string(zeroBytes))
	}

	// Older / invalid INI files omitting or corrupting BootMemoryGiB/BootCPUs keep dynamic defaults.
	def := DefaultConfig()
	for _, body := range []string{
		"[AppImage]\nSubcommand=all\n",
		"[AppImage]\nSubcommand=all\nBootMemoryGiB=0\nBootCPUs=0\n",
		"[AppImage]\nSubcommand=all\nBootMemoryGiB=-2\nBootCPUs=abc\n",
	} {
		oldPath := filepath.Join(dir, "old.conf")
		if err := os.WriteFile(oldPath, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		oldCfg, err := LoadConfig(oldPath)
		if err != nil {
			t.Fatalf("LoadConfig(%q) failed: %v", body, err)
		}
		if oldCfg.BootMemoryGiB != def.BootMemoryGiB || oldCfg.BootCPUs != def.BootCPUs {
			t.Fatalf("body=%q Boot=(%d, %d), want defaults (%d, %d)", body, oldCfg.BootMemoryGiB, oldCfg.BootCPUs, def.BootMemoryGiB, def.BootCPUs)
		}
	}

	for _, bad := range []struct {
		name string
		mem  int
		cpus int
	}{
		{"negative mem", -1, 4},
		{"too low mem", 1, 4},
		{"too high mem", maxVMMemoryGiB + 1, 4},
		{"negative cpus", 4, -1},
		{"too high cpus", 4, maxVMCPUs + 1},
	} {
		bc := cfg
		bc.BootMemoryGiB = bad.mem
		bc.BootCPUs = bad.cpus
		if err := bc.Validate("build"); err == nil {
			t.Errorf("expected Validate error for %s", bad.name)
		}
	}
}

func TestSeederFsSyncConfig(t *testing.T) {
	if got := DefaultConfig().SeederFsSync; got {
		t.Fatalf("DefaultConfig().SeederFsSync = %t, want false", got)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "profile.conf")
	for _, want := range []bool{true, false} {
		cfg := DefaultConfig()
		cfg.SeederFsSync = want
		if err := SaveConfig(path, cfg); err != nil {
			t.Fatalf("SaveConfig(SeederFsSync=%t) failed: %v", want, err)
		}
		loaded, err := LoadConfig(path)
		if err != nil {
			t.Fatalf("LoadConfig(SeederFsSync=%t) failed: %v", want, err)
		}
		if loaded.SeederFsSync != want {
			t.Fatalf("loaded.SeederFsSync = %t, want %t", loaded.SeederFsSync, want)
		}
	}

	// RenderDropInConf emits a single [Seeder] section with FsSync and UseLocalGitRepoInsideChroot.
	cfg := DefaultConfig()
	cfg.LocalRepoPath = "/home/user/matrixos"
	cfg.SeederFsSync = true
	dropIn, err := RenderDropInConf(cfg)
	if err != nil {
		t.Fatalf("RenderDropInConf failed: %v", err)
	}
	if got := strings.Count(dropIn, "[Seeder]"); got != 1 {
		t.Fatalf("expected 1 [Seeder] header, got %d:\n%s", got, dropIn)
	}
	for _, want := range []string{"UseLocalGitRepoInsideChroot=true\n", "FsSync=true\n"} {
		if !strings.Contains(dropIn, want) {
			t.Fatalf("drop-in missing %q:\n%s", want, dropIn)
		}
	}

	// Invalid Seeder.FsSync fails closed on LoadConfig.
	badPath := filepath.Join(dir, "bad.conf")
	if err := os.WriteFile(badPath, []byte("[Seeder]\nFsSync=bogus\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadConfig(badPath); err == nil {
		t.Fatal("expected error loading invalid Seeder.FsSync, got nil")
	}

	// Base repo conf/matrixos.conf [Seeder] FsSync=true is picked up by DefaultConfig.
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(origWD) }()
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, ".matrixos"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "conf"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "conf", "matrixos.conf"), []byte("[Seeder]\nFsSync=true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(repo); err != nil {
		t.Fatal(err)
	}
	if got := DefaultConfig().SeederFsSync; !got {
		t.Fatal("expected DefaultConfig().SeederFsSync=true when repo matrixos.conf sets FsSync=true")
	}

	// Omitting Seeder.FsSync in an overlay INI keeps the base default (true from repo).
	overlayPath := filepath.Join(dir, "overlay.conf")
	if err := os.WriteFile(overlayPath, []byte("[AppImage]\nSubcommand=seeds\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	loadedOverlay, err := LoadConfig(overlayPath)
	if err != nil {
		t.Fatalf("LoadConfig(overlay) failed: %v", err)
	}
	if !loadedOverlay.SeederFsSync {
		t.Fatal("expected LoadConfig to keep base SeederFsSync=true when key is omitted")
	}

	// Invalid Seeder.FsSync in base conf/matrixos.conf fails safe to true (never silently disables fsync).
	if err := os.WriteFile(filepath.Join(repo, "conf", "matrixos.conf"), []byte("[Seeder]\nFsSync=bogus\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := DefaultConfig().SeederFsSync; !got {
		t.Fatal("expected DefaultConfig().SeederFsSync=true on invalid base FsSync")
	}
}

func TestCompileFlagsAndExtraPackagesRoundTripAndValidate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "compile.conf")

	cfg := DefaultConfig()
	cfg.CommonFlags = "-O2 -pipe -march=native"
	cfg.ExtraUse = "lto -debug"
	cfg.CpuFlagsX86 = "aes avx avx2"
	cfg.MakeOpts = "-j8 -l8"
	cfg.PortageFeatures = "ccache -test"
	cfg.ExtraPackages = map[string]string{
		"22-kde":    "app-editors/neovim  sys-process/fastfetch app-editors/neovim",
		"10-server": "",
	}

	dropIn, err := RenderDropInConf(cfg)
	if err != nil {
		t.Fatalf("RenderDropInConf: %v", err)
	}
	for _, want := range []string{
		"CommonFlags=-O2 -pipe -march=native\n",
		"ExtraUse=lto -debug\n",
		"CpuFlagsX86=aes avx avx2\n",
		"MakeOpts=-j8 -l8\n",
		"PortageFeatures=ccache -test\n",
		"[Seeder.ExtraPackages]\n",
		"22-kde=app-editors/neovim sys-process/fastfetch\n",
	} {
		if !strings.Contains(dropIn, want) {
			t.Errorf("RenderDropInConf missing %q:\n%s", want, dropIn)
		}
	}
	if strings.Contains(dropIn, "10-server=") {
		t.Errorf("RenderDropInConf should omit empty ExtraPackages entry:\n%s", dropIn)
	}

	if err := SaveConfig(path, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	loaded, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if loaded.CommonFlags != cfg.CommonFlags || loaded.ExtraUse != cfg.ExtraUse ||
		loaded.CpuFlagsX86 != cfg.CpuFlagsX86 || loaded.MakeOpts != cfg.MakeOpts ||
		loaded.PortageFeatures != cfg.PortageFeatures {
		t.Fatalf("loaded compile flags mismatch: %+v", loaded)
	}
	if got := loaded.ExtraPackages["22-kde"]; got != "app-editors/neovim sys-process/fastfetch" {
		t.Fatalf("loaded ExtraPackages[22-kde] = %q", got)
	}

	// Invalid compile flag & package validation.
	bad := DefaultConfig()
	bad.CommonFlags = "-O2 $(id)"
	if err := bad.Validate("build"); err == nil {
		t.Fatal("expected error for invalid CommonFlags")
	}
	bad = DefaultConfig()
	bad.ExtraPackages = map[string]string{"22-kde": "--depclean"}
	if err := bad.Validate("build"); err == nil {
		t.Fatal("expected error for flag injection in ExtraPackages")
	}
	bad = DefaultConfig()
	bad.ExtraPackages = map[string]string{"../evil": "app-editors/neovim"}
	if err := bad.Validate("build"); err == nil {
		t.Fatal("expected error for invalid flavor key in ExtraPackages")
	}
}

func TestConfigForceSeedsRoundTripRunEnvAndValidation(t *testing.T) {
	cfg := DefaultConfig()
	cfg.ForceSeeds = true
	cfg.Resume = false
	path := filepath.Join(t.TempDir(), "force-seeds.ini")
	if err := SaveConfig(path, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	loaded, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if !loaded.ForceSeeds {
		t.Fatal("expected loaded ForceSeeds=true")
	}
	env, err := RenderRunEnv("build", cfg)
	if err != nil {
		t.Fatalf("RenderRunEnv: %v", err)
	}
	if !strings.Contains(env, "FORCE_SEEDS=true\n") {
		t.Fatalf("RenderRunEnv missing FORCE_SEEDS=true:\n%s", env)
	}
	cfg.Resume = true
	if err := cfg.Validate("build"); err == nil {
		t.Fatal("expected error when both Resume and ForceSeeds are true")
	}
}

func TestConfigVariantsAndCustomProfileRoundTripAndValidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "variants-custom.ini")

	cfg := DefaultConfig()
	cfg.OnlyVariants = []string{"gnome-htpc", "gnome-htpc", "server-nas"}
	cfg.SkipVariants = []string{"kde-lite"}
	cfg.CustomDir = filepath.Join(dir, "my-profile")
	cfg.CustomHostname = "living-box"
	cfg.CustomKargs = "amd_pstate=active quiet"
	cfg.CustomFlatpakMode = "firstboot"
	cfg.CustomFlatpaks = "org.mozilla.firefox\ncom.obsproject.Studio # streaming\n"

	if err := SaveConfig(path, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	loaded, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if strings.Join(loaded.OnlyVariants, ",") != "gnome-htpc,server-nas" {
		t.Errorf("OnlyVariants = %v, want [gnome-htpc server-nas]", loaded.OnlyVariants)
	}
	if strings.Join(loaded.SkipVariants, ",") != "kde-lite" {
		t.Errorf("SkipVariants = %v, want [kde-lite]", loaded.SkipVariants)
	}
	if loaded.CustomDir != cfg.CustomDir || loaded.CustomHostname != "living-box" ||
		loaded.CustomKargs != "amd_pstate=active quiet" || loaded.CustomFlatpakMode != "firstboot" ||
		loaded.CustomFlatpaks != "org.mozilla.firefox com.obsproject.Studio" {
		t.Fatalf("unexpected loaded custom profile fields: %+v", loaded)
	}

	env, err := RenderRunEnv("build", cfg)
	if err != nil {
		t.Fatalf("RenderRunEnv: %v", err)
	}
	for _, want := range []string{"ONLY_VARIANTS=gnome-htpc,server-nas\n", "SKIP_VARIANTS=kde-lite\n"} {
		if !strings.Contains(env, want) {
			t.Errorf("RenderRunEnv missing %q:\n%s", want, env)
		}
	}

	dropIn, err := RenderDropInConf(cfg)
	if err != nil {
		t.Fatalf("RenderDropInConf: %v", err)
	}
	if !strings.Contains(dropIn, "CustomDir="+cfg.CustomDir+"\n") {
		t.Errorf("RenderDropInConf missing CustomDir:\n%s", dropIn)
	}

	// Reject overlap and invalid values.
	bad := DefaultConfig()
	bad.OnlyVariants = []string{"gnome-htpc"}
	bad.SkipVariants = []string{"gnome-htpc"}
	if err := bad.Validate("build"); err == nil {
		t.Error("expected error for overlapping OnlyVariants and SkipVariants")
	}
	bad = DefaultConfig()
	bad.OnlyVariants = []string{"../evil"}
	if err := bad.Validate("build"); err == nil {
		t.Error("expected error for invalid variant name")
	}
	bad = DefaultConfig()
	bad.CustomHostname = "-invalid"
	if err := bad.Validate("build"); err == nil {
		t.Error("expected error for invalid CustomHostname")
	}
	bad = DefaultConfig()
	bad.CustomKargs = "quiet\x07"
	if err := bad.Validate("build"); err == nil {
		t.Error("expected error for control char in CustomKargs")
	}
	bad = DefaultConfig()
	bad.CustomFlatpakMode = "bogus"
	if err := bad.Validate("build"); err == nil {
		t.Error("expected error for invalid CustomFlatpakMode")
	}
	bad = DefaultConfig()
	bad.CustomFlatpaks = "--user"
	if err := bad.Validate("build"); err == nil {
		t.Error("expected error for invalid CustomFlatpaks")
	}

	// Variant-only releases round-trip must preserve empty Flavors.
	voPath := filepath.Join(dir, "variant-only.ini")
	vo := DefaultConfig()
	vo.Subcommand = "releases"
	vo.Flavors = nil
	vo.OnlyVariants = []string{"gnome-htpc"}
	if err := SaveConfig(voPath, vo); err != nil {
		t.Fatalf("SaveConfig(variant-only): %v", err)
	}
	voLoaded, err := LoadConfig(voPath)
	if err != nil {
		t.Fatalf("LoadConfig(variant-only): %v", err)
	}
	if voLoaded.Subcommand != "releases" || len(voLoaded.Flavors) != 0 || strings.Join(voLoaded.OnlyVariants, ",") != "gnome-htpc" {
		t.Fatalf("variant-only round-trip lost empty Flavors: sub=%q flavors=%v onlyVariants=%v",
			voLoaded.Subcommand, voLoaded.Flavors, voLoaded.OnlyVariants)
	}

	// Comment-only CustomFlatpaks must not trigger inline staging.
	commentOnly := DefaultConfig()
	commentOnly.CustomFlatpaks = "# just a note\n"
	if hasInlineCustomTweaks(commentOnly) {
		t.Error("comment-only CustomFlatpaks should not count as inline tweaks")
	}
}

func TestDiscoverVariantsAndInspectCustomProfile(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, ".matrixos"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{
		"conf",
		"build/seeders/20-gnome",
		"release/variants/gnome-htpc",
	} {
		if err := os.MkdirAll(filepath.Join(repo, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	conf := "[matrixOS]\nRoot=.\nOsName=matrixos\n[Seeder]\nSeedersDir=build/seeders\nChrootSeedersDir=/build/seeders\nSeederDisabledFileName=.disabled\nChrootExecutableName=chroot.sh\nPrepperExecutableName=prepper.sh\nPostBuildExecutableName=post.sh\n[Releaser]\nVariantsDir=release/variants\n[Ostree]\nFullBranchSuffix=full\n"
	if err := os.WriteFile(filepath.Join(repo, "conf", "matrixos.conf"), []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "build", "seeders", "20-gnome", "chroot.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "build", "seeders", "20-gnome", "prepper.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "release", "variants", "gnome-htpc", "variant.conf"), []byte("[Variant]\nBaseSeeder=20-gnome\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	variants := DiscoverVariants(repo)
	if len(variants) != 1 || variants[0].Name != "gnome-htpc" || variants[0].BaseSeeder != "20-gnome" {
		t.Fatalf("DiscoverVariants = %+v, want [{gnome-htpc 20-gnome}]", variants)
	}

	profile := t.TempDir()
	if err := os.MkdirAll(filepath.Join(profile, "usr", "local", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile, "profile.conf"), []byte("[Profile]\nHostname=htpc\nKargs=quiet\nFlatpakMode=firstboot\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile, "flatpaks.txt"), []byte("org.mozilla.firefox\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := InspectCustomProfileDir(profile)
	if !sum.Valid || !sum.HasUsr || sum.Hostname != "htpc" || sum.FlatpakMode != "firstboot" || sum.FlatpakCount != 1 {
		t.Fatalf("InspectCustomProfileDir = %+v", sum)
	}
	if bad := InspectCustomProfileDir(filepath.Join(profile, "missing")); bad.Valid || bad.Error == "" {
		t.Fatalf("expected invalid summary for missing dir, got %+v", bad)
	}
}

func TestImagesOnlyRemoteAndReleaseFiltering(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, ".matrixos"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{
		"conf",
		"build/seeders/00-bedrock",
		"build/seeders/20-gnome",
		"release/variants/gnome-htpc",
	} {
		if err := os.MkdirAll(filepath.Join(repo, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	conf := "[matrixOS]\nRoot=.\nOsName=matrixos\n[Seeder]\nSeedersDir=build/seeders\nChrootSeedersDir=/build/seeders\nSeederDisabledFileName=.disabled\nChrootExecutableName=chroot.sh\nPrepperExecutableName=prepper.sh\nPostBuildExecutableName=post.sh\n[Releaser]\nVariantsDir=release/variants\n[Ostree]\nFullBranchSuffix=full\n"
	if err := os.WriteFile(filepath.Join(repo, "conf", "matrixos.conf"), []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"00-bedrock", "20-gnome"} {
		if err := os.WriteFile(filepath.Join(repo, "build", "seeders", s, "chroot.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, "build", "seeders", s, "prepper.sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "release", "variants", "gnome-htpc", "variant.conf"), []byte("[Variant]\nBaseSeeder=20-gnome\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := DefaultConfig()
	if !cfg.ImagesUseLocalOstree {
		t.Fatal("DefaultConfig().ImagesUseLocalOstree = false, want true")
	}
	cfg.LocalRepoPath = repo
	cfg.Subcommand = "images"
	cfg.ImagesUseLocalOstree = false
	cfg.IncludeFullBranches = true
	cfg.Flavors = []string{"00-bedrock", "20-gnome"}
	cfg.SkipVariants = nil

	// All flavors and variants selected -> no ONLY_RELEASES filter.
	env, err := RenderRunEnv("build", cfg)
	if err != nil {
		t.Fatalf("RenderRunEnv(all): %v", err)
	}
	if !strings.Contains(env, "IMAGES_LOCAL_OSTREE=false\n") || !strings.Contains(env, "INCLUDE_FULL_BRANCHES=true\n") {
		t.Fatalf("missing image flags in run.env:\n%s", env)
	}
	if strings.Contains(env, "ONLY_RELEASES=") {
		t.Fatalf("expected no ONLY_RELEASES when all selected, got:\n%s", env)
	}

	// Subset flavor + variant skipped -> ONLY_RELEASES=gnome
	cfg.Flavors = []string{"20-gnome"}
	cfg.SkipVariants = []string{"gnome-htpc"}
	env, err = RenderRunEnv("build", cfg)
	if err != nil {
		t.Fatalf("RenderRunEnv(subset): %v", err)
	}
	if !strings.Contains(env, "ONLY_RELEASES=gnome\n") {
		t.Fatalf("expected ONLY_RELEASES=gnome, got:\n%s", env)
	}

	// Variant-only images mode -> ONLY_RELEASES=gnome-htpc + round-trip preserves empty Flavors.
	cfg.Flavors = nil
	cfg.SkipVariants = nil
	cfg.OnlyVariants = []string{"gnome-htpc"}
	env, err = RenderRunEnv("build", cfg)
	if err != nil {
		t.Fatalf("RenderRunEnv(variant-only): %v", err)
	}
	if !strings.Contains(env, "ONLY_RELEASES=gnome-htpc\n") {
		t.Fatalf("expected ONLY_RELEASES=gnome-htpc, got:\n%s", env)
	}

	savePath := filepath.Join(t.TempDir(), "images.conf")
	if err := SaveConfig(savePath, cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	loaded, err := LoadConfig(savePath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if loaded.ImagesUseLocalOstree || !loaded.IncludeFullBranches || len(loaded.Flavors) != 0 || strings.Join(loaded.OnlyVariants, ",") != "gnome-htpc" {
		t.Fatalf("unexpected round-trip config: local=%t full=%t flavors=%v onlyVariants=%v",
			loaded.ImagesUseLocalOstree, loaded.IncludeFullBranches, loaded.Flavors, loaded.OnlyVariants)
	}
}

func TestConfigLosslessRoundTripAndBootPersistence(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "custom.conf")
	raw := strings.Join([]string{
		"[Seeder]",
		"Parallelism=2",
		"UseLocalGitRepoInsideChroot=true",
		"[Releaser]",
		"GenerateStaticDeltas=true",
		"[Ostree]",
		"Gpg=true",
		"RemoteUrl=https://ostree.example.com",
		"[AppImage]",
		"LocalRepoPath=/tmp/repo",
		"BootMemoryGiB=6",
		"BootCPUs=3",
		"BootDisplayMode=gtk",
		"BootGPUModel=virtio-vga-gl",
		"BootNetworkMode=bridge",
		"BootBridgeName=br0",
		"BootAudioBackend=pipewire",
		"BootSharedDir=/tmp/share",
		"BootUSBTablet=false",
		"BootEnableTPM=true",
		"BootUseKVM=false",
		"BootSSHPort=0",
		"BootPersistWrites=true",
		"CustomKey=custom-val",
		"",
	}, "\n")
	if err := os.WriteFile(src, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}

	loaded, err := LoadConfig(src)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if loaded.BootDisplayMode != "gtk" || loaded.BootGPUModel != "virtio-vga-gl" ||
		loaded.BootNetworkMode != "bridge" || loaded.BootBridgeName != "br0" ||
		loaded.BootAudioBackend != "pipewire" || loaded.BootSharedDir != "/tmp/share" ||
		loaded.BootUSBTablet || !loaded.BootEnableTPM || loaded.BootUseKVM ||
		loaded.BootSSHPort != 0 || !loaded.BootPersistWrites {
		t.Fatalf("unexpected Boot & Test loaded fields: %+v", loaded)
	}

	dropIn, err := RenderDropInConf(loaded)
	if err != nil {
		t.Fatalf("RenderDropInConf: %v", err)
	}
	for _, want := range []string{
		"Parallelism=2\n",
		"GenerateStaticDeltas=true\n",
		"RemoteUrl=https://ostree.example.com\n",
		"UseLocalGitRepoInsideChroot=true\n",
	} {
		if !strings.Contains(dropIn, want) {
			t.Errorf("RenderDropInConf missing %q:\n%s", want, dropIn)
		}
	}
	if strings.Contains(dropIn, "[AppImage]") || strings.Contains(dropIn, "CustomKey=") {
		t.Errorf("RenderDropInConf leaked [AppImage] keys:\n%s", dropIn)
	}
	if got := strings.Count(dropIn, "[Seeder]"); got != 1 {
		t.Errorf("expected single [Seeder] header, got %d:\n%s", got, dropIn)
	}
	if got := strings.Count(dropIn, "UseLocalGitRepoInsideChroot="); got != 1 {
		t.Errorf("expected single UseLocalGitRepoInsideChroot entry, got %d:\n%s", got, dropIn)
	}
	if got := strings.Count(dropIn, "[Ostree]"); got != 1 {
		t.Errorf("expected single [Ostree] header, got %d:\n%s", got, dropIn)
	}

	// SaveConfig -> LoadConfig round-trips extra sections + Boot & Test fields.
	dst := filepath.Join(dir, "saved.conf")
	if err := SaveConfig(dst, loaded); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	reloaded, err := LoadConfig(dst)
	if err != nil {
		t.Fatalf("LoadConfig(saved): %v", err)
	}
	if !reloaded.GenerateStaticDeltas ||
		reloaded.OstreeRemoteUrl != "https://ostree.example.com" {
		t.Fatalf("OSTree/Releaser fields lost on round-trip: %+v", reloaded)
	}
	if reloaded.ExtraSections["Seeder"]["Parallelism"] != "2" ||
		reloaded.ExtraSections["AppImage"]["CustomKey"] != "custom-val" {
		t.Fatalf("ExtraSections lost on round-trip: %+v", reloaded.ExtraSections)
	}
	if reloaded.BootSSHPort != 0 || reloaded.BootUSBTablet || !reloaded.BootPersistWrites || reloaded.BootBridgeName != "br0" {
		t.Fatalf("Boot fields lost on round-trip: %+v", reloaded)
	}

	// ExtraSections injection and managed-key override rejection.
	badCases := []map[string]map[string]string{
		{"Bad]Sec": {"K": "v"}},
		{"Bad\nSec": {"K": "v"}},
		{" LeadingSpace": {"K": "v"}},
		{"Good": {"Bad=Key": "v"}},
		{"Good": {"#Comment": "v"}},
		{"Good": {" #Comment": "v"}},
		{"Good": {"K": "line1\nline2"}},
		{"Imager": {"EncryptionKey": "leak-me"}},
		{"AppImage": {"Subcommand": "images"}},
		{"Seeder.ExtraPackages": {"20-gnome": "app-editors/vim"}},
	}
	for _, extra := range badCases {
		bad := DefaultConfig()
		bad.ExtraSections = extra
		if err := bad.Validate("build"); err == nil {
			t.Errorf("expected Validate error for ExtraSections=%+v", extra)
		}
		if _, err := RenderDropInConf(bad); err == nil {
			t.Errorf("expected RenderDropInConf error for ExtraSections=%+v", extra)
		}
		if err := SaveSessionConfig(filepath.Join(dir, "bad-session.conf"), bad); err == nil {
			t.Errorf("expected SaveSessionConfig error for ExtraSections=%+v", extra)
		}
	}

	// Global INI keys (empty section) must not be captured into ExtraSections.
	globalPath := filepath.Join(dir, "global.conf")
	if err := os.WriteFile(globalPath, []byte("TopLevel=ignored\n[Releaser]\nGenerateStaticDeltas=true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gLoaded, err := LoadConfig(globalPath)
	if err != nil {
		t.Fatalf("LoadConfig(global): %v", err)
	}
	if _, hasGlobal := gLoaded.ExtraSections[""]; hasGlobal {
		t.Fatalf("expected global empty section not to be captured: %+v", gLoaded.ExtraSections)
	}
	if err := gLoaded.Validate("build"); err != nil {
		t.Fatalf("expected loaded global config to validate cleanly: %v", err)
	}
}

func TestSessionConfigStripsEncryptionKeyAndUses0600(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "builder-session.conf")
	if _, existed, err := LoadSessionConfig(path); err != nil || existed {
		t.Fatalf("missing session config = (existed=%t, err=%v), want (false, nil)", existed, err)
	}

	cfg := DefaultConfig()
	cfg.Subcommand = "images"
	cfg.Encryption = true
	cfg.EncryptionKey = "top-secret-passphrase"
	cfg.BootDisplayMode = "spice"
	cfg.BootAudioBackend = "spice"
	cfg.BootSSHPort = 2229
	if err := SaveSessionConfig(path, cfg); err != nil {
		t.Fatalf("SaveSessionConfig: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("session file mode = %o, want 0600", info.Mode().Perm())
	}
	rawBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawBytes), "top-secret-passphrase") || strings.Contains(string(rawBytes), "EncryptionKey=") {
		t.Fatalf("session config leaked EncryptionKey:\n%s", rawBytes)
	}

	loaded, existed, err := LoadSessionConfig(path)
	if err != nil || !existed {
		t.Fatalf("LoadSessionConfig = (existed=%t, err=%v)", existed, err)
	}
	if loaded.Subcommand != "images" || loaded.BootDisplayMode != "spice" || loaded.BootAudioBackend != "spice" || loaded.BootSSHPort != 2229 || loaded.EncryptionKey != "" {
		t.Fatalf("unexpected loaded session config: %+v", loaded)
	}
}

func TestRenderSanitizedConfig_RedactsSecretsAndHostPaths(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Encryption = true
	cfg.EncryptionKey = "super-secret-luks"
	cfg.LocalRepoPath = "/home/alice/repos/matrixos"
	cfg.PrivateKeysDir = "/home/alice/private"
	cfg.CustomDir = "/home/alice/custom-profile"
	cfg.CacheDir = "/home/alice/.cache/matrixos"
	cfg.OutputDir = "~/Downloads/matrixos-images"
	cfg.BootSharedDir = "/home/alice/share"
	cfg.GitRepo = "https://alice:ghp_secret@github.com/alice/matrixos.git"
	cfg.OstreeRemoteUrl = "file:///home/alice/ostree/repo"
	cfg.ExtraSections = map[string]map[string]string{
		"Imager": {
			"EncryptionKey": "leaked-extra-key",
			"KeepFlag":      "yes",
		},
		"Custom": {
			"ApiToken":   "tok_live_123",
			"SecretVal":  "hunter2",
			"ProxyPass":  "pw123",
			"AuthHeader": "Bearer xyz",
			"HostPath":   "/opt/alice/tools",
			"FileUri":    "file:///tmp/alice/local",
			"MirrorUrl":  "https://user:pass@mirror.example.com/repo",
			"FtpUrl":     "ftp://u:p%ss@files.example.com/pub",
			"SafeOption": "enabled",
		},
		"AppImage": {
			"LastPath": "/home/alice/old",
		},
	}

	rendered, err := RenderSanitizedConfig(cfg)
	if err != nil {
		t.Fatalf("RenderSanitizedConfig: %v", err)
	}
	for _, forbidden := range []string{
		"super-secret-luks",
		"leaked-extra-key",
		"/home/alice",
		"~/Downloads",
		"ghp_secret",
		"tok_live_123",
		"hunter2",
		"pw123",
		"Bearer xyz",
		"/opt/alice/tools",
		"file:///tmp/alice/local",
		"user:pass@",
		"u:p%ss@",
	} {
		if strings.Contains(rendered, forbidden) {
			t.Errorf("sanitized config leaked %q:\n%s", forbidden, rendered)
		}
	}
	for _, want := range []string{
		"# Sanitized for sharing:",
		"GitRepo=https://github.com/alice/matrixos.git",
		"CacheDir=out/appimage/cache",
		"OutputDir=out/images",
		"ApiToken=<redacted>",
		"SecretVal=<redacted>",
		"ProxyPass=<redacted>",
		"AuthHeader=<redacted>",
		"HostPath=<redacted-path>",
		"FileUri=<redacted-path>",
		"LastPath=<redacted-path>",
		"MirrorUrl=https://mirror.example.com/repo",
		"FtpUrl=ftp://files.example.com/pub",
		"SafeOption=enabled",
		"KeepFlag=yes",
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("sanitized config missing %q:\n%s", want, rendered)
		}
	}

	// Malformed URL with unescaped '%' in password and file:// GitRepo must be sanitized.
	badURLCfg := DefaultConfig()
	badURLCfg.GitRepo = "https://alice:p%ss@github.com/alice/matrixos.git"
	gotBadURL, err := RenderSanitizedConfig(badURLCfg)
	if err != nil {
		t.Fatalf("RenderSanitizedConfig bad URL: %v", err)
	}
	if strings.Contains(gotBadURL, "p%ss") || !strings.Contains(gotBadURL, "GitRepo=https://github.com/alice/matrixos.git") {
		t.Fatalf("malformed GitRepo password leaked:\n%s", gotBadURL)
	}
	fileGitCfg := DefaultConfig()
	fileGitCfg.GitRepo = "file:///home/alice/repo"
	gotFileGit, err := RenderSanitizedConfig(fileGitCfg)
	if err != nil {
		t.Fatalf("RenderSanitizedConfig file GitRepo: %v", err)
	}
	if strings.Contains(gotFileGit, "/home/alice") || strings.Contains(gotFileGit, "GitRepo=") {
		t.Fatalf("file:// GitRepo leaked:\n%s", gotFileGit)
	}

	// Caller map must remain untouched.
	if cfg.ExtraSections["Custom"]["ApiToken"] != "tok_live_123" || cfg.EncryptionKey != "super-secret-luks" {
		t.Fatal("SanitizeConfigForSharing mutated caller config")
	}

	// Output must load cleanly back through LoadConfig.
	tmp := filepath.Join(t.TempDir(), "shared.conf")
	if err := os.WriteFile(tmp, []byte(rendered), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadConfig(tmp)
	if err != nil {
		t.Fatalf("LoadConfig on sanitized config failed: %v\n%s", err, rendered)
	}
	if loaded.EncryptionKey != "" || loaded.LocalRepoPath != "" || loaded.PrivateKeysDir != "" || loaded.CustomDir != "" || loaded.BootSharedDir != "" {
		t.Fatalf("loaded sanitized config retained host/secret values: %+v", loaded)
	}
	if strings.Contains(rendered, "RemoteUrl=") {
		t.Fatalf("sanitized config should omit cleared file:// OstreeRemoteUrl:\n%s", rendered)
	}
	if loaded.OstreeRemoteUrl != DefaultConfig().OstreeRemoteUrl {
		t.Fatalf("expected default OstreeRemoteUrl after clearing file://, got %q", loaded.OstreeRemoteUrl)
	}
	if loaded.CacheDir != "out/appimage/cache" || loaded.OutputDir != "out/images" {
		t.Fatalf("unexpected fallback CacheDir/OutputDir: %q / %q", loaded.CacheDir, loaded.OutputDir)
	}
}
