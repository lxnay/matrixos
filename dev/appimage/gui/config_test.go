package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigRoundTripAndPermissions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "profile.conf")

	cfg := DefaultConfig()
	cfg.Subcommand = "images"
	cfg.Flavors = []string{"00-bedrock", "10-server"}
	cfg.Encryption = true
	cfg.EncryptionKey = "super-secret-pass"
	cfg.VMMemoryGiB = 12
	cfg.VMCPUs = 6
	cfg.DiskSizeGiB = 80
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
	if loaded.VMMemoryGiB != 12 || loaded.VMCPUs != 6 || loaded.DiskSizeGiB != 80 || !loaded.EnableGpg {
		t.Fatalf("unexpected loaded VM/GPG settings: %+v", loaded)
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
		{"tiny disk", func(c *BuilderConfig) { c.DiskSizeGiB = 10 }, "build"},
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
		if strings.Contains(cfg.CacheDir, ".cache/matrixos-builder") || strings.Contains(cfg.OutputDir, "matrixos-images") {
			t.Fatalf("unexpected legacy paths: CacheDir=%q OutputDir=%q", cfg.CacheDir, cfg.OutputDir)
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
