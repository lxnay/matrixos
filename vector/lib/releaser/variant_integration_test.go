package releaser

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"matrixos/vector/lib/config"
	"matrixos/vector/lib/ostree"
	"matrixos/vector/lib/runner"
)

func requireVariantTools(t *testing.T, bins ...string) {
	t.Helper()
	for _, bin := range bins {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("skipping integration test: %s not found", bin)
		}
	}
}

func runOstree(t *testing.T, tmpDir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("ostree", args...)
	cmd.Env = append(config.FilterEnvKey(os.Environ(), "TMPDIR"), "TMPDIR="+tmpDir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("ostree %s failed: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func populateBaseChroot(t *testing.T, dir string) {
	t.Helper()
	writeVariantFile(t, filepath.Join(dir, "etc", "hostname"), "default\n", 0o644)
	unitBase := "[Unit]\nDescription=cups\n[Install]\nWantedBy=multi-user.target\n"
	writeVariantFile(t, filepath.Join(dir, "usr", "lib", "systemd", "system", "cups.service"), unitBase, 0o644)
	writeVariantFile(t, filepath.Join(dir, "usr", "lib", "os-release"), "ID=matrixos\n", 0o644)
	writeVariantFile(t, filepath.Join(dir, "usr", "bin", "base-app"), "base\n", 0o755)
	if err := os.MkdirAll(filepath.Join(dir, "etc", "systemd", "system"), 0o755); err != nil {
		t.Fatal(err)
	}
}

// TestIntegrationVariant_OneSeedTwoBranches verifies end-to-end with real
// ostree, host systemctl --root=, and bash hooks that a single base chroot
// produces an untouched base branch and an overlaid variant branch.
func TestIntegrationVariant_OneSeedTwoBranches(t *testing.T) {
	requireVariantTools(t, "ostree", "systemctl", "bash")

	root := t.TempDir()
	ostreeTmp := filepath.Join(root, "tmp")
	if err := os.MkdirAll(ostreeTmp, 0o755); err != nil {
		t.Fatal(err)
	}
	repoDir := filepath.Join(root, "repo")
	runOstree(t, ostreeTmp, "init", "--repo="+repoDir, "--mode=archive")

	// Base release hooks and services.
	writeVariantFile(t, filepath.Join(root, "release", "services", "matrixos", "amd64", "dev", "gnome.conf"),
		"enable cups.service\n", 0o644)
	writeVariantFile(t, filepath.Join(root, "release", "hooks", "matrixos", "amd64", "dev", "gnome.sh"),
		"#!/usr/bin/bash\nset -eu\nmkdir -p \"${CHROOT_DIR}/usr/share\"\necho \"base:${REF}\" >> \"${CHROOT_DIR}/usr/share/hook-log\"\n", 0o755)

	// Variant overlay (gnome-htpc layered on 20-gnome).
	vDir := filepath.Join(root, "release", "variants", "gnome-htpc")
	writeVariantFile(t, filepath.Join(vDir, "variant.conf"),
		"[Variant]\nBaseSeeder=20-gnome\nHostname=matrixos-htpc\n", 0o644)
	writeVariantFile(t, filepath.Join(vDir, "rootfs", "usr", "local", "bin", "htpc-tool"),
		"#!/bin/sh\necho htpc\n", 0o755)
	writeVariantFile(t, filepath.Join(vDir, "rootfs", "etc", "htpc.conf"),
		"mode=tv\n", 0o644)
	writeVariantFile(t, filepath.Join(vDir, "rootfs", "usr", "lib", "systemd", "system", "htpc.service"),
		"[Unit]\nDescription=htpc\n[Service]\nType=oneshot\nExecStart=/bin/true\n[Install]\nWantedBy=multi-user.target\n", 0o644)
	writeVariantFile(t, filepath.Join(vDir, "services.conf"),
		"disable cups.service\nenable htpc.service\n", 0o644)
	writeVariantFile(t, filepath.Join(vDir, "hook.sh"),
		"#!/usr/bin/bash\nset -eu\nmkdir -p \"${CHROOT_DIR}/usr/share\"\necho \"variant:${VARIANT_NAME}:${BASE_REF}:${REF}\" >> \"${CHROOT_DIR}/usr/share/hook-log\"\n", 0o755)

	variant, err := LoadVariant(vDir)
	if err != nil {
		t.Fatalf("LoadVariant failed: %v", err)
	}
	cfg := baseVariantTestConfig(root)

	buildBranch := func(ref string, v *VariantInfo) {
		t.Helper()
		imageDir := filepath.Join(root, "stage-"+strings.ReplaceAll(ref, "/", "_"))
		populateBaseChroot(t, imageDir)
		ot := &ostree.MockOstree{Ref_: ref}
		r, err := NewReleaser(cfg, ot, &NewReleaserOptions{
			ImageDir: imageDir,
			Ref:      ref,
			Variant:  v,
		})
		if err != nil {
			t.Fatal(err)
		}
		r.SetStdout(&bytes.Buffer{})
		r.SetStderr(&bytes.Buffer{})
		if err := r.ApplyVariantOverlay(); err != nil {
			t.Fatalf("%s ApplyVariantOverlay: %v", ref, err)
		}
		if err := r.SetupServices(); err != nil {
			t.Fatalf("%s SetupServices: %v", ref, err)
		}
		if err := r.SetupHostname(); err != nil {
			t.Fatalf("%s SetupHostname: %v", ref, err)
		}
		if err := r.ReleaseHook(); err != nil {
			t.Fatalf("%s ReleaseHook: %v", ref, err)
		}
		// Move /etc -> /usr/etc to mirror OSTree commit layout.
		if err := os.Rename(filepath.Join(imageDir, "etc"), filepath.Join(imageDir, "usr", "etc")); err != nil {
			t.Fatal(err)
		}
		runOstree(t, ostreeTmp, "commit", "--repo="+repoDir, "--branch="+ref, imageDir)
	}

	const (
		baseRef    = "matrixos/amd64/dev/gnome"
		variantRef = "matrixos/amd64/dev/gnome-htpc"
	)
	buildBranch(baseRef, nil)
	buildBranch(variantRef, variant)

	// Assert base branch is untouched by variant.
	if got := runOstree(t, ostreeTmp, "cat", "--repo="+repoDir, baseRef, "/usr/etc/hostname"); got != "matrixos" {
		t.Errorf("base hostname = %q, want matrixos", got)
	}
	if got := runOstree(t, ostreeTmp, "cat", "--repo="+repoDir, baseRef, "/usr/share/hook-log"); got != "base:"+baseRef {
		t.Errorf("base hook-log = %q", got)
	}
	if out, err := exec.Command("ostree", "cat", "--repo="+repoDir, baseRef, "/usr/etc/htpc.conf").CombinedOutput(); err == nil {
		t.Fatalf("base branch leaked variant file: %s", out)
	}

	// Assert variant branch carries overlay, hostname, service overrides, and ordered hook execution.
	if got := runOstree(t, ostreeTmp, "cat", "--repo="+repoDir, variantRef, "/usr/etc/hostname"); got != "matrixos-htpc" {
		t.Errorf("variant hostname = %q, want matrixos-htpc", got)
	}
	if got := runOstree(t, ostreeTmp, "cat", "--repo="+repoDir, variantRef, "/usr/etc/htpc.conf"); got != "mode=tv" {
		t.Errorf("variant htpc.conf = %q, want mode=tv", got)
	}
	if got := runOstree(t, ostreeTmp, "cat", "--repo="+repoDir, variantRef, "/usr/local/bin/htpc-tool"); !strings.Contains(got, "echo htpc") {
		t.Errorf("variant htpc-tool = %q", got)
	}
	wantHookLog := "base:" + variantRef + "\nvariant:gnome-htpc:" + baseRef + ":" + variantRef
	if got := runOstree(t, ostreeTmp, "cat", "--repo="+repoDir, variantRef, "/usr/share/hook-log"); got != wantHookLog {
		t.Errorf("variant hook-log = %q, want %q", got, wantHookLog)
	}

	// Check enabled services on variant branch via real systemctl --root=.
	variantStage := filepath.Join(root, "stage-"+strings.ReplaceAll(variantRef, "/", "_"))
	if err := os.Rename(filepath.Join(variantStage, "usr", "etc"), filepath.Join(variantStage, "etc")); err != nil {
		t.Fatal(err)
	}
	cmdEnabled := exec.Command("systemctl", "--root="+variantStage, "is-enabled", "htpc.service")
	cmdEnabled.Env = runner.SystemctlRootEnv(os.Environ())
	if out, err := cmdEnabled.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "enabled" {
		t.Errorf("expected htpc.service enabled, got %q (%v)", out, err)
	}
	cmdDisabled := exec.Command("systemctl", "--root="+variantStage, "is-enabled", "cups.service")
	cmdDisabled.Env = runner.SystemctlRootEnv(os.Environ())
	if out, _ := cmdDisabled.CombinedOutput(); strings.TrimSpace(string(out)) != "disabled" {
		t.Errorf("expected cups.service disabled, got %q", out)
	}
}
