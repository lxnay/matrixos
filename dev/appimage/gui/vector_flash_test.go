package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestBuildVectorFlashArgs(t *testing.T) {
	args, err := BuildVectorFlashArgs(VectorFlashRequest{
		InstallDevice: "/dev/nvme0n1",
		CustomDir:     "/home/u/custom",
		DryRun:        true,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"flash", "--dry-run", "--batch", "--install-device=/dev/nvme0n1", "--custom-dir=/home/u/custom"}
	if !slices.Equal(args, want) {
		t.Fatalf("got %v, want %v", args, want)
	}

	args, err = BuildVectorFlashArgs(VectorFlashRequest{
		EfiDevicePath:  "/dev/nvme0n1p1",
		BootDevicePath: "/dev/nvme0n1p2",
		RootDevicePath: "/dev/nvme0n1p3",
		Ref:            "matrixos/amd64/dev/gnome",
		OstreeRepo:     "/var/lib/repo",
	})
	if err != nil {
		t.Fatalf("partition mode error: %v", err)
	}
	want = []string{
		"flash",
		"--efi-device-path=/dev/nvme0n1p1",
		"--boot-device-path=/dev/nvme0n1p2",
		"--root-device-path=/dev/nvme0n1p3",
		"--ref=matrixos/amd64/dev/gnome",
		"--ostree-repo=/var/lib/repo",
	}
	if !slices.Equal(args, want) {
		t.Fatalf("got %v, want %v", args, want)
	}

	for _, bad := range []VectorFlashRequest{
		{},
		{InstallDevice: "/dev/sda", EfiDevicePath: "/dev/sda1"},
		{EfiDevicePath: "/dev/sda1", BootDevicePath: "/dev/sda2"},
		{InstallDevice: "sda"},
		{InstallDevice: "/dev/"},
		{InstallDevice: "/dev/../etc/passwd"},
		{InstallDevice: "/dev/sda", Ref: "matrixos/amd64/dev/gnome"},
		{InstallDevice: "/dev/sda", OstreeRepo: "/var/lib/repo"},
		{InstallDevice: "/dev/sda", Ref: "--inject", OstreeRepo: "/var/lib/repo"},
		{InstallDevice: "/dev/sda", CustomDir: "bad\npath"},
	} {
		if _, err := BuildVectorFlashArgs(bad); err == nil {
			t.Errorf("expected error for %+v", bad)
		}
	}
}

func TestResolveVectorBinary_SkipsNonExecutable(t *testing.T) {
	repo := t.TempDir()
	vecDir := filepath.Join(repo, "vector")
	if err := os.MkdirAll(vecDir, 0o755); err != nil {
		t.Fatal(err)
	}
	vecBin := filepath.Join(vecDir, "vector")
	if err := os.WriteFile(vecBin, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := resolveVectorBinary(repo); err == nil {
		t.Fatal("expected non-executable vector/vector to be rejected")
	}
	if err := os.Chmod(vecBin, 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := resolveVectorBinary(repo)
	if err != nil || got != vecBin {
		t.Fatalf("got (%q, %v), want (%q, nil)", got, err, vecBin)
	}
}
