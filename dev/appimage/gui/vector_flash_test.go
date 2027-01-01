package main

import (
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
