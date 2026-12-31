package imager

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"matrixos/vector/lib/config"
	"matrixos/vector/lib/ostree"
	"matrixos/vector/lib/runner"
)

func TestLoadCustomProfile_ValidFull(t *testing.T) {
	dir := t.TempDir()
	conf := `[Profile]
Hostname = my-workstation
Kargs = amd_pstate=active mitigations=off
FlatpakMode = firstboot
FlatpakRemoteName = myremote
FlatpakRemoteURL = https://example.com/repo.flatpakrepo
`
	if err := os.WriteFile(filepath.Join(dir, "profile.conf"), []byte(conf), 0644); err != nil {
		t.Fatal(err)
	}
	flatpaks := `# Browsers
org.mozilla.firefox
com.obsproject.Studio # streaming
org.mozilla.firefox

`
	if err := os.WriteFile(filepath.Join(dir, "flatpaks.txt"), []byte(flatpaks), 0644); err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"usr/local/bin", "opt/app", "etc/motd.d"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0755); err != nil {
			t.Fatal(err)
		}
	}

	p, err := LoadCustomProfile(dir)
	if err != nil {
		t.Fatalf("LoadCustomProfile failed: %v", err)
	}
	if p.Hostname != "my-workstation" {
		t.Errorf("Hostname: got %q, want my-workstation", p.Hostname)
	}
	if !slices.Equal(p.Kargs, []string{"amd_pstate=active", "mitigations=off"}) {
		t.Errorf("Kargs: got %v", p.Kargs)
	}
	if p.FlatpakMode != FlatpakModeFirstboot {
		t.Errorf("FlatpakMode: got %q, want %q", p.FlatpakMode, FlatpakModeFirstboot)
	}
	if p.FlatpakRemoteName != "myremote" || p.FlatpakRemoteURL != "https://example.com/repo.flatpakrepo" {
		t.Errorf("unexpected remote: %q %q", p.FlatpakRemoteName, p.FlatpakRemoteURL)
	}
	wantApps := []string{"org.mozilla.firefox", "com.obsproject.Studio"}
	if !slices.Equal(p.Flatpaks, wantApps) {
		t.Errorf("Flatpaks: got %v, want %v", p.Flatpaks, wantApps)
	}
	if !p.HasUsr || !p.HasOpt || !p.HasEtc {
		t.Errorf("expected HasUsr/HasOpt/HasEtc true, got %+v", p)
	}
}

func TestLoadCustomProfile_DefaultsAndEmpty(t *testing.T) {
	dir := t.TempDir()
	p, err := LoadCustomProfile(dir)
	if err != nil {
		t.Fatalf("LoadCustomProfile failed: %v", err)
	}
	if p.FlatpakMode != FlatpakModeBundle {
		t.Errorf("default FlatpakMode: got %q, want %q", p.FlatpakMode, FlatpakModeBundle)
	}
	if p.FlatpakRemoteName != defaultFlatpakRemote {
		t.Errorf("default FlatpakRemoteName: got %q, want %q", p.FlatpakRemoteName, defaultFlatpakRemote)
	}
	if p.FlatpakRemoteURL != defaultFlatpakRemoteURL {
		t.Errorf("default FlatpakRemoteURL: got %q, want %q", p.FlatpakRemoteURL, defaultFlatpakRemoteURL)
	}
	if p.HasUsr || p.HasOpt || p.HasEtc || len(p.Flatpaks) != 0 {
		t.Errorf("expected empty profile flags, got %+v", p)
	}
}

func TestLoadCustomProfile_ValidationErrors(t *testing.T) {
	cases := []struct {
		name    string
		setup   func(t *testing.T, dir string)
		wantErr string
	}{
		{
			name: "unknown section",
			setup: func(t *testing.T, dir string) {
				os.WriteFile(filepath.Join(dir, "profile.conf"), []byte("[Other]\nFoo=bar\n"), 0644)
			},
			wantErr: "unknown section",
		},
		{
			name: "unknown key",
			setup: func(t *testing.T, dir string) {
				os.WriteFile(filepath.Join(dir, "profile.conf"), []byte("[Profile]\nBogus=1\n"), 0644)
			},
			wantErr: "unknown key",
		},
		{
			name: "invalid hostname",
			setup: func(t *testing.T, dir string) {
				os.WriteFile(filepath.Join(dir, "profile.conf"), []byte("[Profile]\nHostname=-bad_host\n"), 0644)
			},
			wantErr: "invalid Hostname",
		},
		{
			name: "invalid flatpak mode",
			setup: func(t *testing.T, dir string) {
				os.WriteFile(filepath.Join(dir, "profile.conf"), []byte("[Profile]\nFlatpakMode=sideload\n"), 0644)
			},
			wantErr: "invalid FlatpakMode",
		},
		{
			name: "flag injection remote name",
			setup: func(t *testing.T, dir string) {
				os.WriteFile(filepath.Join(dir, "profile.conf"), []byte("[Profile]\nFlatpakRemoteName=--evil\n"), 0644)
			},
			wantErr: "invalid FlatpakRemoteName",
		},
		{
			name: "flag injection remote url",
			setup: func(t *testing.T, dir string) {
				os.WriteFile(filepath.Join(dir, "profile.conf"), []byte("[Profile]\nFlatpakRemoteURL=--no-gpg-verify\n"), 0644)
			},
			wantErr: "invalid FlatpakRemoteURL",
		},
		{
			name: "invalid flatpak ref",
			setup: func(t *testing.T, dir string) {
				os.WriteFile(filepath.Join(dir, "flatpaks.txt"), []byte("--user\n"), 0644)
			},
			wantErr: "invalid Flatpak ref",
		},
		{
			name: "path traversal flatpak ref",
			setup: func(t *testing.T, dir string) {
				os.WriteFile(filepath.Join(dir, "flatpaks.txt"), []byte("org.foo/../bar\n"), 0644)
			},
			wantErr: "invalid Flatpak ref",
		},
		{
			name: "os-release inside usr",
			setup: func(t *testing.T, dir string) {
				os.MkdirAll(filepath.Join(dir, "usr", "lib"), 0755)
				os.WriteFile(filepath.Join(dir, "usr", "lib", "os-release"), []byte("ID=bad\n"), 0644)
			},
			wantErr: "os-release",
		},
		{
			name: "dangling os-release symlink inside usr",
			setup: func(t *testing.T, dir string) {
				os.MkdirAll(filepath.Join(dir, "usr", "lib"), 0755)
				os.Symlink("/nonexistent/os-release", filepath.Join(dir, "usr", "lib", "os-release"))
			},
			wantErr: "os-release",
		},
		{
			name: "hostname exceeds 63 chars",
			setup: func(t *testing.T, dir string) {
				os.WriteFile(filepath.Join(dir, "profile.conf"), []byte("[Profile]\nHostname="+strings.Repeat("a", 64)+"\n"), 0644)
			},
			wantErr: "invalid Hostname",
		},
		{
			name: "kargs control character",
			setup: func(t *testing.T, dir string) {
				os.WriteFile(filepath.Join(dir, "profile.conf"), []byte("[Profile]\nKargs=foo\x07bar\n"), 0644)
			},
			wantErr: "control character",
		},
		{
			name: "remote url whitespace",
			setup: func(t *testing.T, dir string) {
				os.WriteFile(filepath.Join(dir, "profile.conf"), []byte("[Profile]\nFlatpakRemoteURL=https://example.com/a b\n"), 0644)
			},
			wantErr: "invalid FlatpakRemoteURL",
		},
		{
			name: "usr is a regular file",
			setup: func(t *testing.T, dir string) {
				os.WriteFile(filepath.Join(dir, "usr"), []byte("not a dir"), 0644)
			},
			wantErr: "must be a real directory",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			tc.setup(t, dir)
			_, err := LoadCustomProfile(dir)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error %q does not contain %q", err.Error(), tc.wantErr)
			}
		})
	}
}

func TestValidateCustomProfile_ToolChecks(t *testing.T) {
	failLookPath := func(missing string) func(string) (string, error) {
		return func(bin string) (string, error) {
			if bin == missing {
				return "", errors.New("not found")
			}
			return "/usr/bin/" + bin, nil
		}
	}

	t.Run("EmptyCustomDirNoop", func(t *testing.T) {
		cfg := baseImageConfig()
		p, err := ValidateCustomProfile(NewImagerConfig(cfg), failLookPath("mksquashfs"))
		if err != nil || p != nil {
			t.Fatalf("expected (nil, nil), got (%v, %v)", p, err)
		}
	})

	t.Run("EtcOnlyNeedsNoExtraTools", func(t *testing.T) {
		dir := t.TempDir()
		os.MkdirAll(filepath.Join(dir, "etc"), 0755)
		cfg := baseImageConfig()
		cfg.Items["Imager.CustomDir"] = []string{dir}
		p, err := ValidateCustomProfile(NewImagerConfig(cfg), func(string) (string, error) {
			return "", errors.New("none installed")
		})
		if err != nil || p == nil {
			t.Fatalf("expected valid profile without tools, got (%v, %v)", p, err)
		}
	})

	t.Run("UsrRequiresMksquashfsAndSystemctl", func(t *testing.T) {
		dir := t.TempDir()
		os.MkdirAll(filepath.Join(dir, "usr"), 0755)
		cfg := baseImageConfig()
		cfg.Items["Imager.CustomDir"] = []string{dir}
		if _, err := ValidateCustomProfile(NewImagerConfig(cfg), failLookPath("mksquashfs")); err == nil || !strings.Contains(err.Error(), "mksquashfs") {
			t.Errorf("expected mksquashfs error, got %v", err)
		}
		if _, err := ValidateCustomProfile(NewImagerConfig(cfg), failLookPath("systemctl")); err == nil || !strings.Contains(err.Error(), "systemctl") {
			t.Errorf("expected systemctl error, got %v", err)
		}
	})

	t.Run("FlatpakBundleRequiresFlatpak", func(t *testing.T) {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "flatpaks.txt"), []byte("org.mozilla.firefox\n"), 0644)
		cfg := baseImageConfig()
		cfg.Items["Imager.CustomDir"] = []string{dir}
		if _, err := ValidateCustomProfile(NewImagerConfig(cfg), failLookPath("flatpak")); err == nil || !strings.Contains(err.Error(), "flatpak") {
			t.Errorf("expected flatpak error, got %v", err)
		}
	})

	t.Run("FlatpakFirstbootNeedsSystemctlNotFlatpak", func(t *testing.T) {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "profile.conf"), []byte("[Profile]\nFlatpakMode=firstboot\n"), 0644)
		os.WriteFile(filepath.Join(dir, "flatpaks.txt"), []byte("org.mozilla.firefox\n"), 0644)
		cfg := baseImageConfig()
		cfg.Items["Imager.CustomDir"] = []string{dir}
		if _, err := ValidateCustomProfile(NewImagerConfig(cfg), failLookPath("flatpak")); err != nil {
			t.Errorf("firstboot should not require host flatpak, got %v", err)
		}
		if _, err := ValidateCustomProfile(NewImagerConfig(cfg), failLookPath("systemctl")); err == nil || !strings.Contains(err.Error(), "systemctl") {
			t.Errorf("expected systemctl error, got %v", err)
		}
	})
}

func TestImagerConfig_CustomDirRelative(t *testing.T) {
	cfg := baseImageConfig()
	cfg.Items["matrixOS.Root"] = []string{"/repo"}
	cfg.Items["Imager.CustomDir"] = []string{"profiles/mybox"}
	got, err := NewImagerConfig(cfg).CustomDir()
	if err != nil {
		t.Fatalf("CustomDir failed: %v", err)
	}
	if got != "/repo/profiles/mybox" {
		t.Errorf("got %q, want /repo/profiles/mybox", got)
	}
}

func TestSetupCustomProfile_SysextEtcAndHostnameIntegration(t *testing.T) {
	if _, err := exec.LookPath("mksquashfs"); err != nil {
		t.Skip("mksquashfs not installed")
	}
	if _, err := exec.LookPath("unsquashfs"); err != nil {
		t.Skip("unsquashfs not installed")
	}

	tmp := t.TempDir()
	customDir := filepath.Join(tmp, "custom")
	rootfsMount := filepath.Join(tmp, "sysroot")
	rootfs := filepath.Join(rootfsMount, "ostree", "deploy", "matrixos", "deploy", "deadbeef.0")
	varDir := filepath.Join(rootfsMount, "ostree", "deploy", "matrixos", "var")

	// Prepare target rootfs/etc with an existing file and symlink to override.
	targetEtc := filepath.Join(rootfs, "etc")
	if err := os.MkdirAll(targetEtc, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetEtc, "keepme"), []byte("stay\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/old/target", filepath.Join(targetEtc, "linkoverride")); err != nil {
		t.Fatal(err)
	}

	// Prepare custom profile with restrictive 0700 dirs to verify normalization
	// on usr/ and usr/lib/, and preservation on etc/ subdirectories.
	if err := os.MkdirAll(filepath.Join(customDir, "usr", "local", "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(customDir, "usr", "lib"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(customDir, "usr"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customDir, "usr", "local", "bin", "hello"), []byte("#!/bin/sh\necho hi\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(customDir, "opt", "demo"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customDir, "opt", "demo", "app.txt"), []byte("demo\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(customDir, "etc", "motd.d"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(customDir, "etc", "secret.d"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customDir, "etc", "secret.d", "key"), []byte("secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(customDir, "etc"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customDir, "etc", "motd.d", "custom"), []byte("welcome\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(targetEtc, "readonly"), []byte("old\n"), 0444); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customDir, "etc", "readonly"), []byte("new\n"), 0444); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/new/target", filepath.Join(customDir, "etc", "linkoverride")); err != nil {
		t.Fatal(err)
	}
	outsideHostname := filepath.Join(tmp, "outside-hostname")
	if err := os.WriteFile(outsideHostname, []byte("untouched\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideHostname, filepath.Join(customDir, "etc", "hostname")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customDir, "profile.conf"), []byte("[Profile]\nHostname=custom-box\nKargs=foo=1 bar\n"), 0644); err != nil {
		t.Fatal(err)
	}

	cfg := baseImageConfig()
	cfg.Items["Imager.CustomDir"] = []string{customDir}

	var systemctlCalls []*runner.Cmd
	customRunner := func(cmd *runner.Cmd) error {
		if cmd.Name == "mksquashfs" {
			return runner.Run(cmd)
		}
		if cmd.Name == "systemctl" {
			systemctlCalls = append(systemctlCalls, cmd)
			return nil
		}
		t.Fatalf("unexpected command: %s %v", cmd.Name, cmd.Args)
		return nil
	}

	im := newTestImager(cfg, &ostree.MockOstree{})
	im.runner = customRunner
	im.SetRootfs(rootfs)
	im.rootfsMount = rootfsMount
	im.SetStdout(&bytes.Buffer{})
	im.SetStderr(&bytes.Buffer{})

	if err := im.SetupCustomProfile(); err != nil {
		t.Fatalf("SetupCustomProfile failed: %v", err)
	}

	// Verify sysext image contents in persistent OSTree /var.
	rawPath := filepath.Join(varDir, "lib", "extensions", customExtensionName+".raw")
	listOut, err := exec.Command("unsquashfs", "-l", rawPath).Output()
	if err != nil {
		t.Fatalf("unsquashfs -l failed: %v", err)
	}
	listing := string(listOut)
	for _, want := range []string{
		"usr/local/bin/hello",
		"opt/demo/app.txt",
		"usr/lib/extension-release.d/extension-release.matrixos-custom",
	} {
		if !strings.Contains(listing, want) {
			t.Errorf("squashfs missing %q; listing:\n%s", want, listing)
		}
	}
	relOut, err := exec.Command("unsquashfs", "-cat", rawPath, "usr/lib/extension-release.d/extension-release.matrixos-custom").Output()
	if err != nil {
		t.Fatalf("unsquashfs -cat failed: %v", err)
	}
	for _, line := range []string{"ID=matrixos", "VERSION_ID=_any", "EXTENSION_RELOAD_MANAGER=1"} {
		if !strings.Contains(string(relOut), line) {
			t.Errorf("extension-release missing %q: %s", line, relOut)
		}
	}

	// Verify squashfs top-level /usr and /usr/lib modes were normalized to 0755 (not 0700) on the same line.
	llOut, err := exec.Command("unsquashfs", "-ll", rawPath).Output()
	if err != nil {
		t.Fatalf("unsquashfs -ll failed: %v", err)
	}
	for _, wantSuffix := range []string{"squashfs-root/usr", "squashfs-root/usr/lib"} {
		matched := false
		for _, line := range strings.Split(string(llOut), "\n") {
			if strings.HasSuffix(line, wantSuffix) && strings.HasPrefix(line, "drwxr-xr-x root/root") {
				matched = true
				break
			}
		}
		if !matched {
			t.Errorf("expected normalized 0755 root/root for %s in:\n%s", wantSuffix, llOut)
		}
	}

	// Verify etc/ merge preserved rootfs/etc mode, 0700 subdir mode, existing files,
	// read-only file replacement, symlink override, and Hostname symlink safety.
	etcInfo, err := os.Stat(targetEtc)
	if err != nil {
		t.Fatal(err)
	}
	if etcInfo.Mode().Perm() != 0755 {
		t.Errorf("rootfs/etc mode clobbered: got %o, want 755", etcInfo.Mode().Perm())
	}
	secretInfo, err := os.Stat(filepath.Join(targetEtc, "secret.d"))
	if err != nil {
		t.Fatal(err)
	}
	if secretInfo.Mode().Perm() != 0700 {
		t.Errorf("etc/secret.d mode widened: got %o, want 700", secretInfo.Mode().Perm())
	}
	if data, err := os.ReadFile(filepath.Join(targetEtc, "readonly")); err != nil || string(data) != "new\n" {
		t.Errorf("readonly file replacement mismatch: %q %v", data, err)
	}
	if data, err := os.ReadFile(outsideHostname); err != nil || string(data) != "untouched\n" {
		t.Errorf("outside hostname target was modified: %q %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(targetEtc, "keepme")); err != nil || string(data) != "stay\n" {
		t.Errorf("existing etc file lost: %q %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(targetEtc, "motd.d", "custom")); err != nil || string(data) != "welcome\n" {
		t.Errorf("merged etc file mismatch: %q %v", data, err)
	}
	if target, err := os.Readlink(filepath.Join(targetEtc, "linkoverride")); err != nil || target != "/new/target" {
		t.Errorf("symlink override mismatch: %q %v", target, err)
	}
	if data, err := os.ReadFile(filepath.Join(targetEtc, "hostname")); err != nil || string(data) != "custom-box\n" {
		t.Errorf("hostname mismatch: %q %v", data, err)
	}

	// Verify systemctl enable ran with SYSTEMCTL_SKIP_SYSV=1.
	if len(systemctlCalls) != 1 {
		t.Fatalf("expected 1 systemctl call, got %d", len(systemctlCalls))
	}
	wantArgs := []string{"--root=" + rootfs, "enable", "--", "systemd-sysext.service"}
	if !slices.Equal(systemctlCalls[0].Args, wantArgs) {
		t.Errorf("systemctl args: got %v, want %v", systemctlCalls[0].Args, wantArgs)
	}
	if !slices.Contains(systemctlCalls[0].Env, "SYSTEMCTL_SKIP_SYSV=1") {
		t.Errorf("expected SYSTEMCTL_SKIP_SYSV=1 in systemctl env")
	}
}

func TestMergeDirIntoRoot_RejectsEscapingSymlink(t *testing.T) {
	t.Run("DirectDirSymlink", func(t *testing.T) {
		tmp := t.TempDir()
		outside := filepath.Join(tmp, "outside")
		os.MkdirAll(outside, 0755)
		rootfs := filepath.Join(tmp, "rootfs")
		targetEtc := filepath.Join(rootfs, "etc")
		os.MkdirAll(targetEtc, 0755)
		os.Symlink(outside, filepath.Join(targetEtc, "escape"))

		srcEtc := filepath.Join(tmp, "src")
		os.MkdirAll(filepath.Join(srcEtc, "escape"), 0755)
		os.WriteFile(filepath.Join(srcEtc, "escape", "pwned"), []byte("x"), 0644)

		err := mergeDirIntoRoot(srcEtc, targetEtc, rootfs)
		if err == nil || !strings.Contains(err.Error(), "cannot overlay directory") {
			t.Fatalf("expected non-directory overlay error, got %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(outside, "pwned")); !os.IsNotExist(statErr) {
			t.Fatal("file escaped outside rootfs!")
		}
	})

	t.Run("EscapingDstDir", func(t *testing.T) {
		tmp := t.TempDir()
		outside := filepath.Join(tmp, "outside")
		os.MkdirAll(outside, 0755)
		rootfs := filepath.Join(tmp, "rootfs")
		os.MkdirAll(rootfs, 0755)
		targetEtc := filepath.Join(rootfs, "etc")
		os.Symlink(outside, targetEtc)

		srcEtc := filepath.Join(tmp, "src")
		os.MkdirAll(srcEtc, 0755)
		os.WriteFile(filepath.Join(srcEtc, "pwned"), []byte("x"), 0644)

		err := mergeDirIntoRoot(srcEtc, targetEtc, rootfs)
		if err == nil || !strings.Contains(err.Error(), "escaping rootfs") {
			t.Fatalf("expected escaping rootfs error, got %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(outside, "pwned")); !os.IsNotExist(statErr) {
			t.Fatal("file escaped outside rootfs via dstDir!")
		}
	})
}

func TestSetupCustomProfile_FlatpakBundleAndFirstboot(t *testing.T) {
	t.Run("Bundle", func(t *testing.T) {
		tmp := t.TempDir()
		customDir := filepath.Join(tmp, "custom")
		os.MkdirAll(customDir, 0755)
		os.WriteFile(filepath.Join(customDir, "flatpaks.txt"), []byte("org.mozilla.firefox\ncom.obsproject.Studio\n"), 0644)

		rootfsMount := filepath.Join(tmp, "sysroot")
		rootfs := filepath.Join(rootfsMount, "ostree", "deploy", "matrixos", "deploy", "abc.0")
		os.MkdirAll(rootfs, 0755)

		cfg := baseImageConfig()
		cfg.Items["Imager.CustomDir"] = []string{customDir}

		var cmds []*runner.Cmd
		mockRunner := func(cmd *runner.Cmd) error {
			cmds = append(cmds, cmd)
			return nil
		}
		im := newTestImager(cfg, &ostree.MockOstree{})
		im.runner = mockRunner
		im.SetRootfs(rootfs)
		im.rootfsMount = rootfsMount
		im.SetStdout(&bytes.Buffer{})
		im.SetStderr(&bytes.Buffer{})

		if err := im.SetupCustomProfile(); err != nil {
			t.Fatalf("SetupCustomProfile failed: %v", err)
		}
		if len(cmds) != 2 {
			t.Fatalf("expected 2 flatpak calls, got %d", len(cmds))
		}
		wantVarFlatpak := filepath.Join(rootfsMount, "ostree", "deploy", "matrixos", "var", "lib", "flatpak")
		if !slices.Contains(cmds[0].Env, "FLATPAK_SYSTEM_DIR="+wantVarFlatpak) {
			t.Errorf("missing FLATPAK_SYSTEM_DIR=%s in env", wantVarFlatpak)
		}
		wantAdd := []string{"--system", "remote-add", "--if-not-exists", "--from", "flathub", defaultFlatpakRemoteURL}
		if !slices.Equal(cmds[0].Args, wantAdd) {
			t.Errorf("remote-add args: got %v, want %v", cmds[0].Args, wantAdd)
		}
		wantInstall := []string{"--system", "install", "-y", "--noninteractive", "flathub", "org.mozilla.firefox", "com.obsproject.Studio"}
		if !slices.Equal(cmds[1].Args, wantInstall) {
			t.Errorf("install args: got %v, want %v", cmds[1].Args, wantInstall)
		}
	})

	t.Run("FirstbootScriptIdempotent", func(t *testing.T) {
		tmp := t.TempDir()
		customDir := filepath.Join(tmp, "custom")
		os.MkdirAll(customDir, 0755)
		os.WriteFile(filepath.Join(customDir, "profile.conf"), []byte("[Profile]\nFlatpakMode=firstboot\nFlatpakRemoteURL=https://example.com/repo\n"), 0644)
		os.WriteFile(filepath.Join(customDir, "flatpaks.txt"), []byte("org.mozilla.firefox\n"), 0644)

		rootfsMount := filepath.Join(tmp, "sysroot")
		rootfs := filepath.Join(rootfsMount, "ostree", "deploy", "matrixos", "deploy", "abc.0")
		os.MkdirAll(rootfs, 0755)

		cfg := baseImageConfig()
		cfg.Items["Imager.CustomDir"] = []string{customDir}

		var cmds []*runner.Cmd
		mockRunner := func(cmd *runner.Cmd) error {
			cmds = append(cmds, cmd)
			return nil
		}
		im := newTestImager(cfg, &ostree.MockOstree{})
		im.runner = mockRunner
		im.SetRootfs(rootfs)
		im.rootfsMount = rootfsMount
		im.SetStdout(&bytes.Buffer{})
		im.SetStderr(&bytes.Buffer{})

		if err := im.SetupCustomProfile(); err != nil {
			t.Fatalf("SetupCustomProfile failed: %v", err)
		}
		if len(cmds) != 1 || cmds[0].Name != "systemctl" {
			t.Fatalf("expected 1 systemctl call, got %v", cmds)
		}
		wantEnable := []string{"--root=" + rootfs, "enable", "--", "matrixos-custom-flatpaks.service"}
		if !slices.Equal(cmds[0].Args, wantEnable) {
			t.Errorf("systemctl args: got %v, want %v", cmds[0].Args, wantEnable)
		}

		// Execute the generated custom-flatpaks.sh against a stub flatpak binary.
		stateDir := filepath.Join(rootfsMount, "ostree", "deploy", "matrixos", "var", "lib", "matrixos", "custom")
		scriptPath := filepath.Join(rootfs, "etc", "matrixos", "custom-flatpaks.sh")
		stubBin := filepath.Join(tmp, "bin")
		os.MkdirAll(stubBin, 0755)
		logFile := filepath.Join(tmp, "flatpak.log")
		stub := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"" + logFile + "\"\n"
		if err := os.WriteFile(filepath.Join(stubBin, "flatpak"), []byte(stub), 0755); err != nil {
			t.Fatal(err)
		}

		runScript := func() {
			t.Helper()
			c := exec.Command("bash", scriptPath)
			env := config.FilterEnvKey(os.Environ(), "MATRIXOS_CUSTOM_DIR")
			env = config.FilterEnvKey(env, "PATH")
			c.Env = append(env, "MATRIXOS_CUSTOM_DIR="+stateDir, "PATH="+stubBin+":"+os.Getenv("PATH"))
			if out, err := c.CombinedOutput(); err != nil {
				t.Fatalf("script failed: %v\n%s", err, out)
			}
		}

		// First run installs.
		runScript()
		log1, _ := os.ReadFile(logFile)
		if !strings.Contains(string(log1), "--system remote-add --if-not-exists flathub https://example.com/repo") {
			t.Errorf("unexpected remote-add log: %s", log1)
		}
		if !strings.Contains(string(log1), "--system install -y --noninteractive flathub org.mozilla.firefox") {
			t.Errorf("unexpected install log: %s", log1)
		}

		// Second run is a no-op (stamp matches).
		runScript()
		log2, _ := os.ReadFile(logFile)
		if string(log2) != string(log1) {
			t.Errorf("expected idempotent second run; got extra calls:\n%s", log2)
		}

		// Changing flatpaks.txt with comments/blank lines triggers re-run.
		if err := os.WriteFile(filepath.Join(stateDir, "flatpaks.txt"), []byte("\n# extra\norg.mozilla.firefox\norg.gimp.GIMP # image editor\n"), 0644); err != nil {
			t.Fatal(err)
		}
		runScript()
		log3, _ := os.ReadFile(logFile)
		if !strings.Contains(string(log3), "org.gimp.GIMP") {
			t.Errorf("expected updated flatpaks.txt to trigger install:\n%s", log3)
		}

		// Changing flatpak-remote.conf to a .flatpakrepo URL triggers re-run with --from.
		if err := os.WriteFile(filepath.Join(stateDir, "flatpak-remote.conf"), []byte("REMOTE_NAME=flathub\nREMOTE_URL=https://dl.flathub.org/repo/flathub.flatpakrepo\n"), 0644); err != nil {
			t.Fatal(err)
		}
		runScript()
		log4, _ := os.ReadFile(logFile)
		if !strings.Contains(string(log4), "--system remote-add --if-not-exists --from flathub https://dl.flathub.org/repo/flathub.flatpakrepo") {
			t.Errorf("expected .flatpakrepo remote change to re-run with --from:\n%s", log4)
		}
	})
}

func TestSetupCustomProfile_SymlinkEscapeGuards(t *testing.T) {
	t.Run("FirstbootRefusesSymlinkParent", func(t *testing.T) {
		tmp := t.TempDir()
		outside := filepath.Join(tmp, "outside")
		os.MkdirAll(outside, 0755)
		customDir := filepath.Join(tmp, "custom")
		os.MkdirAll(filepath.Join(customDir, "etc"), 0755)
		os.WriteFile(filepath.Join(customDir, "profile.conf"), []byte("[Profile]\nFlatpakMode=firstboot\n"), 0644)
		os.WriteFile(filepath.Join(customDir, "flatpaks.txt"), []byte("org.mozilla.firefox\n"), 0644)
		os.Symlink(outside, filepath.Join(customDir, "etc", "matrixos"))

		rootfsMount := filepath.Join(tmp, "sysroot")
		rootfs := filepath.Join(rootfsMount, "ostree", "deploy", "matrixos", "deploy", "abc.0")
		os.MkdirAll(rootfs, 0755)

		cfg := baseImageConfig()
		cfg.Items["Imager.CustomDir"] = []string{customDir}
		im := newTestImager(cfg, &ostree.MockOstree{})
		im.runner = func(*runner.Cmd) error { return nil }
		im.SetRootfs(rootfs)
		im.rootfsMount = rootfsMount
		im.SetStdout(&bytes.Buffer{})
		im.SetStderr(&bytes.Buffer{})

		err := im.SetupCustomProfile()
		if err == nil || !strings.Contains(err.Error(), "refusing symlink") {
			t.Fatalf("expected refusing symlink error, got %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(outside, "custom-flatpaks.sh")); !os.IsNotExist(statErr) {
			t.Fatal("custom-flatpaks.sh escaped outside rootfs!")
		}
	})

	t.Run("SysextRefusesSymlinkUsrLib", func(t *testing.T) {
		if _, err := exec.LookPath("mksquashfs"); err != nil {
			t.Skip("mksquashfs not installed")
		}
		tmp := t.TempDir()
		outside := filepath.Join(tmp, "outside")
		os.MkdirAll(outside, 0755)
		customDir := filepath.Join(tmp, "custom")
		os.MkdirAll(filepath.Join(customDir, "usr"), 0755)
		os.Symlink(outside, filepath.Join(customDir, "usr", "lib"))

		rootfsMount := filepath.Join(tmp, "sysroot")
		rootfs := filepath.Join(rootfsMount, "ostree", "deploy", "matrixos", "deploy", "abc.0")
		os.MkdirAll(rootfs, 0755)

		cfg := baseImageConfig()
		cfg.Items["Imager.CustomDir"] = []string{customDir}
		im := newTestImager(cfg, &ostree.MockOstree{})
		im.runner = func(*runner.Cmd) error { return nil }
		im.SetRootfs(rootfs)
		im.rootfsMount = rootfsMount
		im.SetStdout(&bytes.Buffer{})
		im.SetStderr(&bytes.Buffer{})

		err := im.SetupCustomProfile()
		if err == nil || !strings.Contains(err.Error(), "refusing symlink") {
			t.Fatalf("expected refusing symlink error, got %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(outside, "extension-release.d")); !os.IsNotExist(statErr) {
			t.Fatal("extension-release.d escaped outside stageDir!")
		}
	})

	t.Run("OptOnlyNormalizesStageAndUsrModes", func(t *testing.T) {
		if _, err := exec.LookPath("mksquashfs"); err != nil {
			t.Skip("mksquashfs not installed")
		}
		if _, err := exec.LookPath("unsquashfs"); err != nil {
			t.Skip("unsquashfs not installed")
		}
		tmp := t.TempDir()
		customDir := filepath.Join(tmp, "custom")
		os.MkdirAll(filepath.Join(customDir, "opt", "demo"), 0755)
		os.WriteFile(filepath.Join(customDir, "opt", "demo", "bin"), []byte("x"), 0755)

		rootfsMount := filepath.Join(tmp, "sysroot")
		rootfs := filepath.Join(rootfsMount, "ostree", "deploy", "matrixos", "deploy", "abc.0")
		os.MkdirAll(rootfs, 0755)

		cfg := baseImageConfig()
		cfg.Items["Imager.CustomDir"] = []string{customDir}
		im := newTestImager(cfg, &ostree.MockOstree{})
		im.runner = func(cmd *runner.Cmd) error {
			if cmd.Name == "mksquashfs" {
				return runner.Run(cmd)
			}
			return nil
		}
		im.SetRootfs(rootfs)
		im.rootfsMount = rootfsMount
		im.SetStdout(&bytes.Buffer{})
		im.SetStderr(&bytes.Buffer{})

		if err := im.SetupCustomProfile(); err != nil {
			t.Fatalf("SetupCustomProfile failed: %v", err)
		}
		rawPath := filepath.Join(rootfsMount, "ostree", "deploy", "matrixos", "var", "lib", "extensions", customExtensionName+".raw")
		llOut, err := exec.Command("unsquashfs", "-ll", rawPath).Output()
		if err != nil {
			t.Fatalf("unsquashfs -ll failed: %v", err)
		}
		for _, wantSuffix := range []string{"squashfs-root", "squashfs-root/usr", "squashfs-root/usr/lib", "squashfs-root/usr/lib/extension-release.d"} {
			matched := false
			for _, line := range strings.Split(string(llOut), "\n") {
				if strings.HasSuffix(line, " "+wantSuffix) && strings.HasPrefix(line, "drwxr-xr-x root/root") {
					matched = true
					break
				}
			}
			if !matched {
				t.Errorf("expected normalized 0755 root/root for %s in:\n%s", wantSuffix, llOut)
			}
		}
	})
}
