package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildQemuArgs(t *testing.T) {
	assets := AssetPaths{
		AssetsDir: "/a",
		Kernel:    "/a/vmlinuz",
		Initrd:    "/a/initrd.img",
		Rootfs:    "/a/rootfs.squashfs",
		QemuBin:   "/usr/bin/matrixos-qemu",
	}
	args, err := BuildQemuArgs(QemuOptions{
		Assets:        assets,
		WorkspaceDisk: "/cache/workspace.img",
		ConfigShare:   "/tmp/cfg",
		OutputShare:   "/out",
		LocalRepoDir:  "/repo",
		PrivateDir:    "/priv",
		MemoryGiB:     8,
		CPUs:          4,
		UseKVM:        true,
	})
	if err != nil {
		t.Fatalf("BuildQemuArgs failed: %v", err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-accel kvm -cpu host",
		"file=/a/rootfs.squashfs,if=virtio,format=raw,readonly=on",
		"file=/cache/workspace.img,if=virtio,format=raw,cache=writeback,discard=unmap",
		"mount_tag=hostcfg",
		"mount_tag=hostout",
		"mount_tag=hostrepo",
		"mount_tag=hostpriv",
		"-serial stdio",
		"-display none",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("QEMU args missing %q:\n%s", want, joined)
		}
	}

	tcgArgs, err := BuildQemuArgs(QemuOptions{
		Assets:        assets,
		WorkspaceDisk: "/cache/workspace.img",
		ConfigShare:   "/tmp/cfg",
		OutputShare:   "/out",
		MemoryGiB:     4,
		CPUs:          2,
		UseKVM:        false,
	})
	if err != nil {
		t.Fatalf("TCG BuildQemuArgs failed: %v", err)
	}
	tcgJoined := strings.Join(tcgArgs, " ")
	if !strings.Contains(tcgJoined, "-accel tcg -cpu max") {
		t.Errorf("expected TCG fallback args, got:\n%s", tcgJoined)
	}
	if strings.Contains(tcgJoined, "hostrepo") || strings.Contains(tcgJoined, "hostpriv") {
		t.Errorf("unexpected optional shares in minimal args:\n%s", tcgJoined)
	}
}

func TestParseStage0Exit(t *testing.T) {
	if code, ok := ParseStage0Exit("__MATRIXOS_STAGE0_EXIT=0__"); !ok || code != 0 {
		t.Fatalf("got (%d, %v), want (0, true)", code, ok)
	}
	if code, ok := ParseStage0Exit("  __MATRIXOS_STAGE0_EXIT=42__\r"); !ok || code != 42 {
		t.Fatalf("got (%d, %v), want (42, true)", code, ok)
	}
	if _, ok := ParseStage0Exit("__MATRIXOS_STAGE0_EXIT=nope__"); ok {
		t.Fatal("expected false for non-numeric code")
	}
	if _, ok := ParseStage0Exit("normal log line"); ok {
		t.Fatal("expected false for normal line")
	}
}

func TestEnsureWorkspaceDiskIdempotent(t *testing.T) {
	dir := t.TempDir()
	ws := filepath.Join(dir, "workspace.img")
	if err := EnsureWorkspaceDisk(ws, 1); err != nil {
		t.Fatalf("EnsureWorkspaceDisk failed: %v", err)
	}
	info, err := os.Stat(ws)
	if err != nil {
		t.Fatalf("Stat failed: %v", err)
	}
	if info.Size() != 1<<30 {
		t.Fatalf("expected 1 GiB sparse disk, got %d", info.Size())
	}
	// Write a marker and ensure subsequent call never truncates existing file.
	if err := os.WriteFile(ws, []byte("keep"), 0o600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
	if err := EnsureWorkspaceDisk(ws, 2); err != nil {
		t.Fatalf("second EnsureWorkspaceDisk failed: %v", err)
	}
	data, err := os.ReadFile(ws)
	if err != nil || string(data) != "keep" {
		t.Fatalf("expected existing disk preserved, got %q (err=%v)", string(data), err)
	}
}

func TestPreflightCheckMissingAssets(t *testing.T) {
	pf := PreflightCheck(AssetPaths{AssetsDir: t.TempDir()})
	if pf.AssetsReady {
		t.Fatal("expected AssetsReady=false for empty dir")
	}
	if len(pf.Warnings) == 0 {
		t.Fatal("expected warnings for missing assets/qemu")
	}
}

func TestBuildQemuArgsEscapesCommas(t *testing.T) {
	args, err := BuildQemuArgs(QemuOptions{
		Assets: AssetPaths{
			Kernel: "/a/vmlinuz",
			Initrd: "/a/initrd.img",
			Rootfs: "/a,b/rootfs.squashfs",
		},
		WorkspaceDisk: "/cache,1/workspace.img",
		ConfigShare:   "/tmp/cfg,x",
		OutputShare:   "/out,y",
		LocalRepoDir:  "/repo,z",
		PrivateDir:    "/priv,w",
		MemoryGiB:     4,
		CPUs:          2,
		UseKVM:        false,
	})
	if err != nil {
		t.Fatalf("BuildQemuArgs failed: %v", err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"file=/a,,b/rootfs.squashfs",
		"file=/cache,,1/workspace.img",
		"path=/tmp/cfg,,x,",
		"path=/out,,y,",
		"path=/repo,,z,",
		"path=/priv,,w,",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected escaped comma %q in args:\n%s", want, joined)
		}
	}
}

func TestWipeWorkspaceCacheRejectsEmptyDir(t *testing.T) {
	r := NewStage0Runner(AssetPaths{})
	if err := r.WipeWorkspaceCache("   "); err == nil {
		t.Fatal("expected error for empty cacheDir")
	}
	dir := t.TempDir()
	ws := filepath.Join(dir, "workspace.img")
	if err := os.WriteFile(ws, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.WipeWorkspaceCache("  " + dir + "  "); err != nil {
		t.Fatalf("expected trimmed WipeWorkspaceCache to succeed, got %v", err)
	}
	if _, err := os.Stat(ws); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected workspace.img removed, got err=%v", err)
	}
	if err := EnsureWorkspaceDisk(dir, 1); err == nil {
		t.Fatal("expected EnsureWorkspaceDisk to reject directory path")
	}
}
