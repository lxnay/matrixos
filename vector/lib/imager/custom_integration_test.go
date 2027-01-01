package imager

import (
	"bytes"
	"crypto/sha256"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"matrixos/vector/lib/config"
	"matrixos/vector/lib/ostree"
	"matrixos/vector/lib/runner"
)

func requireTools(t *testing.T, bins ...string) {
	t.Helper()
	for _, bin := range bins {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("skipping integration test: %s not found in PATH", bin)
		}
	}
}

func runOstreeCmd(t *testing.T, tmpDir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("ostree", args...)
	env := config.FilterEnvKey(os.Environ(), "TMPDIR")
	cmd.Env = append(env, "TMPDIR="+tmpDir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ostree %s failed: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeFilePerm(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func commitMockOS(t *testing.T, tmpDir, repoDir, branch, version, baseToolBody, existingConf, extraConf string) string {
	t.Helper()
	tree := t.TempDir()
	writeFilePerm(t, filepath.Join(tree, "usr", "lib", "os-release"), "NAME=matrixOS\nID=matrixos\nVERSION="+version+"\n", 0o644)
	writeFilePerm(t, filepath.Join(tree, "usr", "etc", "hostname"), "matrixos\n", 0o644)
	writeFilePerm(t, filepath.Join(tree, "usr", "etc", "existing.conf"), existingConf, 0o644)
	if extraConf != "" {
		writeFilePerm(t, filepath.Join(tree, "usr", "etc", "new-upstream.conf"), extraConf, 0o644)
	}
	if err := os.Symlink("../lib/os-release", filepath.Join(tree, "usr", "etc", "os-release")); err != nil {
		t.Fatal(err)
	}
	writeFilePerm(t, filepath.Join(tree, "usr", "bin", "base-tool"), baseToolBody, 0o755)
	sysextUnit := "[Unit]\nDescription=Merge System Extension Images\n[Install]\nWantedBy=sysinit.target\n"
	writeFilePerm(t, filepath.Join(tree, "usr", "lib", "systemd", "system", "systemd-sysext.service"), sysextUnit, 0o644)
	writeFilePerm(t, filepath.Join(tree, "usr", "lib", "modules", "6.12.0-test", "vmlinuz"), "kernel-"+version, 0o644)
	writeFilePerm(t, filepath.Join(tree, "usr", "lib", "modules", "6.12.0-test", "initramfs.img"), "initramfs-"+version, 0o644)

	// Ensure ostree bare-user-only accepts all directory modes under strict/permissive umasks.
	if err := filepath.WalkDir(tree, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.Chmod(p, 0o755)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	return runOstreeCmd(t, tmpDir, "commit", "--repo="+repoDir, "--branch="+branch, "--subject="+version, tree)
}

func findDeploymentDir(t *testing.T, sysroot, osName, commit string) string {
	t.Helper()
	deployDir := filepath.Join(sysroot, "ostree", "deploy", osName, "deploy", commit+".0")
	if _, err := os.Stat(deployDir); err != nil {
		t.Fatalf("expected deployment dir %s: %v", deployDir, err)
	}
	return deployDir
}

func readBLSEntryForDeployment(t *testing.T, sysroot, deployDir string) string {
	t.Helper()
	// OSTree records the deployment's boot directory (containing bootcsum) inside
	// the BLS `ostree=` option rather than the OSTree commit hash.
	entries, err := filepath.Glob(filepath.Join(sysroot, "boot", "loader", "entries", "*.conf"))
	if err != nil || len(entries) == 0 {
		t.Fatalf("no BLS entries found under %s: %v", sysroot, err)
	}
	base := filepath.Base(deployDir)
	for _, entry := range entries {
		data, err := os.ReadFile(entry)
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		for _, line := range strings.Split(text, "\n") {
			if !strings.HasPrefix(line, "options ") {
				continue
			}
			for _, tok := range strings.Fields(line) {
				if !strings.HasPrefix(tok, "ostree=") {
					continue
				}
				// Resolve <sysroot>/<ostreePath> symlink to compare against deployDir.
				bootLink := filepath.Join(sysroot, strings.TrimPrefix(tok, "ostree="))
				if resolved, err := filepath.EvalSymlinks(bootLink); err == nil && filepath.Base(resolved) == base {
					return text
				}
			}
		}
	}
	t.Fatalf("no BLS entry resolving to deployment %s among %v", base, entries)
	return ""
}

func assertSystemctlEnabled(t *testing.T, root, unit string) {
	t.Helper()
	cmd := exec.Command("systemctl", "--root="+root, "is-enabled", unit)
	cmd.Env = runner.SystemctlRootEnv(os.Environ())
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "enabled" {
		t.Fatalf("expected %s enabled in %s, got %q (err=%v)", unit, root, strings.TrimSpace(string(out)), err)
	}
}

func assertCustomSysextContents(t *testing.T, rawPath string, wantEntries ...string) {
	t.Helper()
	listOut, err := exec.Command("unsquashfs", "-l", rawPath).Output()
	if err != nil {
		t.Fatalf("unsquashfs -l failed on %s: %v", rawPath, err)
	}
	releaseRel := "usr/lib/extension-release.d/extension-release." + customExtensionName
	for _, want := range append(append([]string{}, wantEntries...), releaseRel) {
		if !strings.Contains(string(listOut), want) {
			t.Errorf("squashfs %s missing %q:\n%s", rawPath, want, listOut)
		}
	}
	relOut, err := exec.Command("unsquashfs", "-cat", rawPath, releaseRel).Output()
	if err != nil {
		t.Fatalf("unsquashfs -cat failed on %s: %v", rawPath, err)
	}
	for _, line := range []string{"ID=matrixos", "VERSION_ID=_any", "EXTENSION_RELOAD_MANAGER=1"} {
		if !strings.Contains(string(relOut), line) {
			t.Errorf("extension-release in %s missing %q: %s", rawPath, line, relOut)
		}
	}
}

func assertSquashfsDirMode0755(t *testing.T, rawPath string, suffixes ...string) {
	t.Helper()
	out, err := exec.Command("unsquashfs", "-ll", rawPath).Output()
	if err != nil {
		t.Fatalf("unsquashfs -ll failed on %s: %v", rawPath, err)
	}
	lines := strings.Split(string(out), "\n")
	for _, suffix := range suffixes {
		matched := false
		for _, line := range lines {
			if strings.HasSuffix(line, " "+suffix) && strings.HasPrefix(line, "drwxr-xr-x root/root") {
				matched = true
				break
			}
		}
		if !matched {
			t.Errorf("expected drwxr-xr-x root/root for %s in %s:\n%s", suffix, rawPath, out)
		}
	}
}

// TestIntegrationCustomProfile_OstreeUpgradeAndBranchSwitchSurvival runs real
// ostree, mksquashfs, unsquashfs, and host systemctl --root= to prove that
// every --custom-dir artifact survives both an OSTree upgrade (v1 -> v2) and
// a branch switch (test -> other).
func TestIntegrationCustomProfile_OstreeUpgradeAndBranchSwitchSurvival(t *testing.T) {
	requireTools(t, "ostree", "mksquashfs", "unsquashfs", "systemctl")

	tmp := t.TempDir()
	ostreeTmp := filepath.Join(tmp, "tmp")
	if err := os.MkdirAll(ostreeTmp, 0o755); err != nil {
		t.Fatal(err)
	}
	repoDir := filepath.Join(tmp, "repo")
	sysroot := filepath.Join(tmp, "sysroot")
	// Clear FS_IMMUTABLE_FL set by `ostree admin deploy` when running as root
	// before t.TempDir() cleanup removes sysroot (LIFO order).
	t.Cleanup(func() { clearImmutableOnOstreeDeploys(sysroot) })
	const (
		osName      = "matrixos"
		mainBranch  = "matrixos/amd64/dev/test"
		otherBranch = "matrixos/amd64/dev/other"
	)

	runOstreeCmd(t, ostreeTmp, "init", "--repo="+repoDir, "--mode=archive")
	v1 := commitMockOS(t, ostreeTmp, repoDir, mainBranch, "v1", "base-v1\n", "upstream-v1\n", "")
	v2 := commitMockOS(t, ostreeTmp, repoDir, mainBranch, "v2", "base-v2\n", "upstream-v2\n", "from-v2\n")
	other := commitMockOS(t, ostreeTmp, repoDir, otherBranch, "other-v1", "base-other\n", "upstream-other\n", "")

	// Build a full declarative custom profile.
	customDir := filepath.Join(tmp, "custom")
	writeFilePerm(t, filepath.Join(customDir, "profile.conf"),
		"[Profile]\nHostname = custom-host\nKargs = matrixos.test_karg=1 amd_pstate=active\nFlatpakMode = firstboot\n", 0o644)
	writeFilePerm(t, filepath.Join(customDir, "usr", "local", "bin", "mytool"), "#!/bin/sh\necho ok\n", 0o755)
	writeFilePerm(t, filepath.Join(customDir, "opt", "myvendor", "data.txt"), "vendor-data\n", 0o644)
	writeFilePerm(t, filepath.Join(customDir, "etc", "custom.conf"), "custom=1\n", 0o644)
	writeFilePerm(t, filepath.Join(customDir, "etc", "secret.d", "key"), "top-secret\n", 0o600)
	if err := os.Chmod(filepath.Join(customDir, "etc", "secret.d"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFilePerm(t, filepath.Join(customDir, "etc", "systemd", "system", "custom-probe.service"),
		"[Unit]\nDescription=probe\n[Service]\nType=oneshot\nExecStart=/bin/true\n[Install]\nWantedBy=multi-user.target\n", 0o644)
	wantsDir := filepath.Join(customDir, "etc", "systemd", "system", "multi-user.target.wants")
	if err := os.MkdirAll(wantsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/systemd/system/custom-probe.service", filepath.Join(wantsDir, "custom-probe.service")); err != nil {
		t.Fatal(err)
	}
	writeFilePerm(t, filepath.Join(customDir, "flatpaks.txt"), "# apps\norg.mozilla.firefox\n", 0o644)

	// Initialize sysroot and deploy v1 using kernel args from GenerateKernelBootArgs().
	if err := os.MkdirAll(sysroot, 0o755); err != nil {
		t.Fatal(err)
	}
	runOstreeCmd(t, ostreeTmp, "admin", "init-fs", sysroot)
	runOstreeCmd(t, ostreeTmp, "admin", "os-init", osName, "--sysroot="+sysroot)
	sysRepo := filepath.Join(sysroot, "ostree", "repo")
	runOstreeCmd(t, ostreeTmp, "config", "--repo="+sysRepo, "set", "core.mode", "bare-user-only")
	runOstreeCmd(t, ostreeTmp, "config", "--repo="+sysRepo, "set", "sysroot.bootloader", "none")
	runOstreeCmd(t, ostreeTmp, "config", "--repo="+sysRepo, "set", "sysroot.bootprefix", "false")
	runOstreeCmd(t, ostreeTmp, "--repo="+sysRepo, "pull-local", repoDir, v1)
	runOstreeCmd(t, ostreeTmp, "refs", "--repo="+sysRepo, "--create=origin:"+mainBranch, v1)

	cfg := baseImageConfig()
	cfg.Items["matrixOS.Root"] = []string{t.TempDir()}
	cfg.Items["Imager.CustomDir"] = []string{customDir}
	im := newTestImager(cfg, &ostree.MockOstree{Ref_: mainBranch})
	im.ref = mainBranch
	im.efiDevice = "/dev/sda1"
	im.bootDevice = "/dev/sda2"
	im.rootDevice = "/dev/sda3"
	im.imageLayout = &imagePartitionLayout{
		efiFsUUID:  "1111-2222",
		bootFsUUID: "3333-4444",
		rootFsUUID: "5555-6666",
	}
	im.SetStdout(&bytes.Buffer{})
	im.SetStderr(&bytes.Buffer{})

	bootArgs, err := im.GenerateKernelBootArgs()
	if err != nil {
		t.Fatalf("GenerateKernelBootArgs failed: %v", err)
	}
	deployArgs := []string{"admin", "deploy", "--sysroot=" + sysroot, "--os=" + osName}
	for _, karg := range bootArgs {
		deployArgs = append(deployArgs, "--karg-append="+karg)
	}
	deployArgs = append(deployArgs, "origin:"+mainBranch)
	runOstreeCmd(t, ostreeTmp, deployArgs...)

	deploy1 := findDeploymentDir(t, sysroot, osName, v1)
	im.SetRootfs(deploy1)
	im.rootfsMount = sysroot

	// Apply custom profile with REAL runner (real mksquashfs + real systemctl --root=).
	if err := im.SetupCustomProfile(); err != nil {
		t.Fatalf("SetupCustomProfile failed: %v", err)
	}

	varDir := filepath.Join(sysroot, "ostree", "deploy", osName, "var")
	rawPath := filepath.Join(varDir, "lib", "extensions", customExtensionName+".raw")
	assertCustomSysextContents(t, rawPath, "usr/local/bin/mytool", "opt/myvendor/data.txt")
	assertSquashfsDirMode0755(t, rawPath,
		"squashfs-root", "squashfs-root/usr", "squashfs-root/usr/lib",
		"squashfs-root/usr/lib/extension-release.d", "squashfs-root/opt",
	)
	rawData, err := os.ReadFile(rawPath)
	if err != nil {
		t.Fatalf("failed to read %s: %v", rawPath, err)
	}
	rawHash := sha256.Sum256(rawData)
	// Confirm nothing was written into deploy1/var (which OSTree hides behind the persistent /var bind mount).
	if entries, err := os.ReadDir(filepath.Join(deploy1, "var")); err == nil && len(entries) != 0 {
		t.Fatalf("expected deploy1/var to remain empty, found %v", entries)
	}
	assertSystemctlEnabled(t, deploy1, "systemd-sysext.service")
	assertSystemctlEnabled(t, deploy1, "matrixos-custom-flatpaks.service")
	assertSystemctlEnabled(t, deploy1, "custom-probe.service")
	bls1 := readBLSEntryForDeployment(t, sysroot, deploy1)
	if !strings.Contains(bls1, "matrixos.test_karg=1") || !strings.Contains(bls1, "amd_pstate=active") {
		t.Fatalf("v1 BLS entry missing custom kargs:\n%s", bls1)
	}

	assertSurvived := func(label, deployDir, wantBase string) {
		t.Helper()
		if got, err := os.ReadFile(filepath.Join(deployDir, "usr", "bin", "base-tool")); err != nil || string(got) != wantBase {
			t.Errorf("%s: base-tool got %q (%v), want %q", label, got, err, wantBase)
		}
		if gotRaw, err := os.ReadFile(rawPath); err != nil {
			t.Errorf("%s: persistent sysext missing: %v", label, err)
		} else if sha256.Sum256(gotRaw) != rawHash {
			t.Errorf("%s: persistent sysext digest changed", label)
		}
		if got, err := os.ReadFile(filepath.Join(varDir, "lib", "matrixos", "custom", "flatpaks.txt")); err != nil || string(got) != "org.mozilla.firefox\n" {
			t.Errorf("%s: persistent flatpaks.txt mismatch: %q (%v)", label, got, err)
		}
		if got, err := os.ReadFile(filepath.Join(deployDir, "etc", "hostname")); err != nil || string(got) != "custom-host\n" {
			t.Errorf("%s: etc/hostname did not survive: %q (%v)", label, got, err)
		}
		if got, err := os.ReadFile(filepath.Join(deployDir, "etc", "custom.conf")); err != nil || string(got) != "custom=1\n" {
			t.Errorf("%s: etc/custom.conf did not survive: %q (%v)", label, got, err)
		}
		if fi, err := os.Stat(filepath.Join(deployDir, "etc", "secret.d")); err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("%s: etc/secret.d mode lost: %v (%v)", label, fi, err)
		}
		keyPath := filepath.Join(deployDir, "etc", "secret.d", "key")
		if got, err := os.ReadFile(keyPath); err != nil || string(got) != "top-secret\n" {
			t.Errorf("%s: etc/secret.d/key content lost: %q (%v)", label, got, err)
		} else if fi, err := os.Stat(keyPath); err != nil || fi.Mode().Perm() != 0o600 {
			t.Errorf("%s: etc/secret.d/key mode lost: %v (%v)", label, fi, err)
		}
		if _, err := os.Stat(filepath.Join(deployDir, "etc", "matrixos", "custom-flatpaks.sh")); err != nil {
			t.Errorf("%s: custom-flatpaks.sh missing: %v", label, err)
		}
		wantsLink := filepath.Join(deployDir, "etc", "systemd", "system", "multi-user.target.wants", "custom-probe.service")
		if target, err := os.Readlink(wantsLink); err != nil || target != "/etc/systemd/system/custom-probe.service" {
			t.Errorf("%s: custom-probe.service wants symlink mismatch: %q (%v)", label, target, err)
		}
		if _, err := os.Stat(filepath.Join(deployDir, "etc", "systemd", "system", "custom-probe.service")); err != nil {
			t.Errorf("%s: custom-probe.service unit missing: %v", label, err)
		}
		assertSystemctlEnabled(t, deployDir, "systemd-sysext.service")
		assertSystemctlEnabled(t, deployDir, "matrixos-custom-flatpaks.service")
		assertSystemctlEnabled(t, deployDir, "custom-probe.service")
		bls := readBLSEntryForDeployment(t, sysroot, deployDir)
		if !strings.Contains(bls, "matrixos.test_karg=1") || !strings.Contains(bls, "amd_pstate=active") {
			t.Errorf("%s: BLS entry lost custom kargs:\n%s", label, bls)
		}
	}

	// Simulate `vector upgrade` (v1 -> v2).
	runOstreeCmd(t, ostreeTmp, "--repo="+sysRepo, "pull-local", repoDir, v2)
	runOstreeCmd(t, ostreeTmp, "refs", "--repo="+sysRepo, "--create=origin:"+mainBranch, "--force", v2)
	runOstreeCmd(t, ostreeTmp, "admin", "deploy", "--sysroot="+sysroot, "--os="+osName, "--retain", "origin:"+mainBranch)
	deploy2 := findDeploymentDir(t, sysroot, osName, v2)
	assertSurvived("upgrade-v2", deploy2, "base-v2\n")
	if got, err := os.ReadFile(filepath.Join(deploy2, "etc", "new-upstream.conf")); err != nil || string(got) != "from-v2\n" {
		t.Errorf("upgrade-v2: missing new upstream etc file: %q (%v)", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(deploy2, "etc", "existing.conf")); err != nil || string(got) != "upstream-v2\n" {
		t.Errorf("upgrade-v2: unmodified etc file not updated: %q (%v)", got, err)
	}

	// Simulate `vector branch switch` (test -> other).
	runOstreeCmd(t, ostreeTmp, "--repo="+sysRepo, "pull-local", repoDir, other)
	runOstreeCmd(t, ostreeTmp, "refs", "--repo="+sysRepo, "--create=origin:"+otherBranch, "--force", other)
	runOstreeCmd(t, ostreeTmp, "admin", "deploy", "--sysroot="+sysroot, "--os="+osName, "--retain", "origin:"+otherBranch)
	deployOther := findDeploymentDir(t, sysroot, osName, other)
	assertSurvived("branch-switch-other", deployOther, "base-other\n")
	if _, err := os.Stat(filepath.Join(deployOther, "etc", "new-upstream.conf")); !os.IsNotExist(err) {
		t.Errorf("branch-switch-other: expected v2-only etc/new-upstream.conf absent, got err=%v", err)
	}
}

// TestIntegrationCustomProfile_UserspaceImagePack applies a real custom profile,
// partitions a real GPT disk image, packs FAT32 + Btrfs partitions in userspace,
// and extracts the Btrfs partition back out of disk.img via `btrfs restore` to
// verify the custom artifacts actually landed inside the disk image.
func TestIntegrationCustomProfile_UserspaceImagePack(t *testing.T) {
	requireTools(t, "mksquashfs", "systemctl", "mkfs.vfat", "mkfs.btrfs", "mcopy", "sgdisk", "sfdisk", "btrfs")

	tmp := t.TempDir()
	mountDir := filepath.Join(tmp, "mounts")
	stageRoot := filepath.Join(mountDir, "rootfs-custom-pack")
	efiDir := filepath.Join(stageRoot, "efi")
	bootDir := filepath.Join(stageRoot, "boot")
	rootfs := filepath.Join(stageRoot, "ostree", "deploy", "matrixos", "deploy", "deadbeef.0")

	writeFilePerm(t, filepath.Join(efiDir, "EFI", "BOOT", "BOOTX64.EFI"), "efi", 0o644)
	if err := os.MkdirAll(filepath.Join(bootDir, "loader.1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("loader.1", filepath.Join(bootDir, "loader")); err != nil {
		t.Fatal(err)
	}
	writeFilePerm(t, filepath.Join(rootfs, "usr", "lib", "systemd", "system", "systemd-sysext.service"),
		"[Unit]\nDescription=sysext\n[Install]\nWantedBy=sysinit.target\n", 0o644)
	if err := os.MkdirAll(filepath.Join(rootfs, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}

	customDir := filepath.Join(tmp, "custom")
	writeFilePerm(t, filepath.Join(customDir, "profile.conf"), "[Profile]\nHostname=pack-box\n", 0o644)
	writeFilePerm(t, filepath.Join(customDir, "usr", "local", "bin", "packed"), "#!/bin/sh\necho packed\n", 0o755)
	writeFilePerm(t, filepath.Join(customDir, "etc", "packed.conf"), "ok=1\n", 0o644)

	cfg := baseImageConfig()
	cfg.Items["Imager.MountDir"] = []string{mountDir}
	cfg.Items["Imager.BootFilesystemType"] = []string{"vfat"}
	cfg.Items["Imager.CustomDir"] = []string{customDir}

	imgPath := filepath.Join(tmp, "disk.img")
	if err := createSparseFile(imgPath, 200*1024*1024); err != nil {
		t.Fatal(err)
	}
	im := newTestImager(cfg, &ostree.MockOstree{})
	t.Cleanup(im.Cleanup)
	im.mode = ModeCreateImageFile
	im.SetRef("matrixos/amd64/dev/bedrock")
	im.SetImagePath(imgPath)
	im.SetStdout(&bytes.Buffer{})
	im.SetStderr(&bytes.Buffer{})

	layout, err := im.partitionImageFile("16M", "16M", "200M")
	if err != nil {
		t.Fatalf("partitionImageFile failed: %v", err)
	}
	im.imageLayout = layout
	im.SetRootfs(rootfs)
	im.rootfsMount = stageRoot
	im.efifsMount = efiDir
	im.bootfsMount = bootDir

	if err := im.SetupCustomProfile(); err != nil {
		t.Fatalf("SetupCustomProfile failed: %v", err)
	}
	if err := im.packImagePartitions(); err != nil {
		t.Fatalf("packImagePartitions failed: %v", err)
	}

	// Copy the Btrfs root partition out of disk.img and restore it with `btrfs restore`.
	rootPart := filepath.Join(tmp, "root-part.img")
	diskF, err := os.Open(imgPath)
	if err != nil {
		t.Fatal(err)
	}
	defer diskF.Close()
	if _, err := diskF.Seek(layout.root.offsetBytes, 0); err != nil {
		t.Fatal(err)
	}
	partF, err := os.Create(rootPart)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.CopyN(partF, diskF, layout.root.sizeBytes); err != nil {
		_ = partF.Close()
		t.Fatal(err)
	}
	if err := partF.Close(); err != nil {
		t.Fatal(err)
	}
	restored := filepath.Join(tmp, "restored")
	if err := os.MkdirAll(restored, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("btrfs", "restore", "-S", rootPart, restored).CombinedOutput(); err != nil {
		t.Fatalf("btrfs restore failed: %v\n%s", err, out)
	}

	rawInDisk := filepath.Join(restored, "ostree", "deploy", "matrixos", "var", "lib", "extensions", customExtensionName+".raw")
	assertCustomSysextContents(t, rawInDisk, "usr/local/bin/packed")
	restoredRootfs := filepath.Join(restored, "ostree", "deploy", "matrixos", "deploy", "deadbeef.0")
	if got, err := os.ReadFile(filepath.Join(restoredRootfs, "etc", "hostname")); err != nil || string(got) != "pack-box\n" {
		t.Errorf("packed image hostname mismatch: %q (%v)", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(restoredRootfs, "etc", "packed.conf")); err != nil || string(got) != "ok=1\n" {
		t.Errorf("packed image etc/packed.conf mismatch: %q (%v)", got, err)
	}
	assertSystemctlEnabled(t, restoredRootfs, "systemd-sysext.service")
}

// TestIntegrationCustomProfile_FirstbootScriptEdgeCases exercises the generated
// /etc/matrixos/custom-flatpaks.sh under bash across headless, failure/retry,
// missing trailing newline, and comments-only scenarios.
func TestIntegrationCustomProfile_FirstbootScriptEdgeCases(t *testing.T) {
	requireTools(t, "systemctl", "bash")

	tmp := t.TempDir()
	customDir := filepath.Join(tmp, "custom")
	writeFilePerm(t, filepath.Join(customDir, "profile.conf"), "[Profile]\nFlatpakMode=firstboot\n", 0o644)
	writeFilePerm(t, filepath.Join(customDir, "flatpaks.txt"), "org.mozilla.firefox\n", 0o644)

	rootfsMount := filepath.Join(tmp, "sysroot")
	rootfs := filepath.Join(rootfsMount, "ostree", "deploy", "matrixos", "deploy", "abc.0")
	if err := os.MkdirAll(rootfs, 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := baseImageConfig()
	cfg.Items["Imager.CustomDir"] = []string{customDir}
	im := newTestImager(cfg, &ostree.MockOstree{})
	im.SetRootfs(rootfs)
	im.rootfsMount = rootfsMount
	im.SetStdout(&bytes.Buffer{})
	im.SetStderr(&bytes.Buffer{})
	if err := im.SetupCustomProfile(); err != nil {
		t.Fatalf("SetupCustomProfile failed: %v", err)
	}

	stateDir := filepath.Join(rootfsMount, "ostree", "deploy", "matrixos", "var", "lib", "matrixos", "custom")
	stampFile := filepath.Join(stateDir, ".flatpaks-installed.sha256")
	scriptPath := filepath.Join(rootfs, "etc", "matrixos", "custom-flatpaks.sh")

	runWithPath := func(pathEnv string) (string, error) {
		c := exec.Command("bash", scriptPath)
		env := config.FilterEnvKey(os.Environ(), "MATRIXOS_CUSTOM_DIR")
		env = config.FilterEnvKey(env, "PATH")
		c.Env = append(env, "MATRIXOS_CUSTOM_DIR="+stateDir, "PATH="+pathEnv)
		out, err := c.CombinedOutput()
		return string(out), err
	}

	// 1. Headless (no flatpak in PATH): exits 0 and writes no stamp.
	emptyBin := filepath.Join(tmp, "empty-bin")
	if err := os.MkdirAll(emptyBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := runWithPath(emptyBin); err != nil {
		t.Fatalf("headless skip failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(stampFile); !os.IsNotExist(err) {
		t.Fatal("stamp should not be created when flatpak is unavailable")
	}

	// 2. Failing flatpak: exits non-zero and writes no stamp (retryable).
	failBin := filepath.Join(tmp, "fail-bin")
	writeFilePerm(t, filepath.Join(failBin, "flatpak"), "#!/bin/sh\nexit 42\n", 0o755)
	if _, err := runWithPath(failBin + ":" + os.Getenv("PATH")); err == nil {
		t.Fatal("expected error when flatpak fails")
	}
	if _, err := os.Stat(stampFile); !os.IsNotExist(err) {
		t.Fatal("stamp must not be written when flatpak fails")
	}

	// 3. Succeeding retry installs and stamps; second run is a no-op.
	okBin := filepath.Join(tmp, "ok-bin")
	logFile := filepath.Join(tmp, "flatpak.log")
	writeFilePerm(t, filepath.Join(okBin, "flatpak"), "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \""+logFile+"\"\n", 0o755)
	if out, err := runWithPath(okBin + ":" + os.Getenv("PATH")); err != nil {
		t.Fatalf("retry failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(stampFile); err != nil {
		t.Fatalf("expected stamp after success: %v", err)
	}
	log1, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("failed to read flatpak log: %v", err)
	}
	if !strings.Contains(string(log1), "install -y --noninteractive flathub org.mozilla.firefox") {
		t.Fatalf("expected install call in log1, got:\n%s", log1)
	}
	if out, err := runWithPath(okBin + ":" + os.Getenv("PATH")); err != nil {
		t.Fatalf("idempotent run failed: %v\n%s", err, out)
	}
	log2, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("failed to read flatpak log after idempotent run: %v", err)
	}
	if string(log2) != string(log1) {
		t.Fatalf("expected no-op second run; got:\n%s", log2)
	}

	// 4. Remote config without trailing newline still parses and invalidates stamp.
	writeFilePerm(t, filepath.Join(stateDir, "flatpak-remote.conf"),
		"REMOTE_NAME=custom\nREMOTE_URL=https://example.invalid/repo.flatpakrepo", 0o644)
	if out, err := runWithPath(okBin + ":" + os.Getenv("PATH")); err != nil {
		t.Fatalf("remote-change run failed: %v\n%s", err, out)
	}
	log3, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("failed to read flatpak log after remote change: %v", err)
	}
	if !strings.Contains(string(log3), "--system remote-add --if-not-exists --from custom https://example.invalid/repo.flatpakrepo") {
		t.Fatalf("missing expected remote-add without trailing newline:\n%s", log3)
	}

	// 5. Comments-only flatpaks.txt exits 0 without invoking flatpak.
	before := len(log3)
	writeFilePerm(t, filepath.Join(stateDir, "flatpaks.txt"), "# only comments\n   \n", 0o644)
	if out, err := runWithPath(okBin + ":" + os.Getenv("PATH")); err != nil {
		t.Fatalf("comments-only run failed: %v\n%s", err, out)
	}
	log4, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("failed to read flatpak log after comments-only run: %v", err)
	}
	if len(log4) != before {
		t.Fatalf("expected no flatpak invocations for comments-only list:\n%s", log4[before:])
	}
}

// TestIntegrationCustomProfile_CLIAndConfigResolution validates real host
// LookPath checks and relative/absolute Imager.CustomDir resolution.
func TestIntegrationCustomProfile_CLIAndConfigResolution(t *testing.T) {
	requireTools(t, "mksquashfs", "systemctl")

	root := t.TempDir()
	relProfile := filepath.Join("profiles", "demo")
	absProfile := filepath.Join(root, relProfile)
	writeFilePerm(t, filepath.Join(absProfile, "opt", "demo", "hello"), "hi\n", 0o644)

	cfg := baseImageConfig()
	cfg.Items["matrixOS.Root"] = []string{root}
	cfg.Items["Imager.CustomDir"] = []string{relProfile}
	p, err := ValidateCustomProfile(NewImagerConfig(cfg), exec.LookPath)
	if err != nil {
		t.Fatalf("ValidateCustomProfile (rel opt-only) failed: %v", err)
	}
	if p == nil || p.Dir != absProfile || !p.HasOpt || p.HasUsr || p.HasEtc {
		t.Fatalf("unexpected resolved profile: %+v", p)
	}

	etcOnly := t.TempDir()
	writeFilePerm(t, filepath.Join(etcOnly, "etc", "motd"), "welcome\n", 0o644)
	cfg.Items["Imager.CustomDir"] = []string{etcOnly}
	p2, err := ValidateCustomProfile(NewImagerConfig(cfg), exec.LookPath)
	if err != nil {
		t.Fatalf("ValidateCustomProfile (abs etc-only) failed: %v", err)
	}
	if p2 == nil || p2.Dir != etcOnly || !p2.HasEtc || p2.HasUsr || p2.HasOpt {
		t.Fatalf("unexpected resolved etc-only profile: %+v", p2)
	}
}
