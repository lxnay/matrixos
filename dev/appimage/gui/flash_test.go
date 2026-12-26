package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"github.com/godbus/dbus/v5"
)

func createFakeBlock(t *testing.T, sysBlock, name, targetSubpath, removable, sectors, vendor, model string) {
	t.Helper()
	realDir := filepath.Join(t.TempDir(), targetSubpath, name)
	if err := os.MkdirAll(filepath.Join(realDir, "device"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "removable"), []byte(removable+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "size"), []byte(sectors+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(realDir, "device", "vendor"), []byte(vendor+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(realDir, "device", "model"), []byte(model+"\n"), 0o644)
	if err := os.Symlink(realDir, filepath.Join(sysBlock, name)); err != nil {
		t.Fatal(err)
	}
}

func mountInfoLine(id int, target, source, fstype string) string {
	return fmt.Sprintf("%d 1 8:0 / %s rw - %s %s rw\n", id, target, fstype, source)
}

func TestListUSBDevicesFiltersNonUSBAndRootDisk(t *testing.T) {
	sysBlock := t.TempDir()
	mountsPath := filepath.Join(t.TempDir(), "mountinfo")

	createFakeBlock(t, sysBlock, "nvme0n1", "pci0000:00/nvme", "0", "1000000", "NVMe", "RootSSD")
	createFakeBlock(t, sysBlock, "sda", "pci0000:00/sata", "0", "1000000", "SATA", "DataHDD")
	createFakeBlock(t, sysBlock, "loop0", "virtual/block", "1", "10000", "", "")
	createFakeBlock(t, sysBlock, "sdb", "pci0000:00/usb1/1-1", "1", "62500000", "USB", "LiveRoot")
	createFakeBlock(t, sysBlock, "sdc", "pci0000:00/usb2/2-1", "1", "31250000", "SanDisk", "Ultra")

	mounts := mountInfoLine(1, "/", "/dev/nvme0n1p2", "ext4") +
		mountInfoLine(2, "/boot", "/dev/sdb2", "vfat") +
		mountInfoLine(3, "/run/media/user/STICK", "/dev/sdc1", "vfat")
	if err := os.WriteFile(mountsPath, []byte(mounts), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := listUSBDevicesFrom(sysBlock, mountsPath)
	if err != nil {
		t.Fatalf("listUSBDevicesFrom failed: %v", err)
	}
	if len(got) != 1 || got[0].Path != "/dev/sdc" {
		t.Fatalf("expected only /dev/sdc, got %+v", got)
	}
	if got[0].Vendor != "SanDisk" || got[0].Model != "Ultra" {
		t.Fatalf("unexpected vendor/model: %+v", got[0])
	}
	if !reflect.DeepEqual(got[0].Mounted, []string{"/dev/sdc1"}) {
		t.Fatalf("unexpected mounted list: %+v", got[0].Mounted)
	}
}

func TestValidateFlashRequest(t *testing.T) {
	dir := t.TempDir()
	sysBlock := filepath.Join(dir, "block")
	_ = os.MkdirAll(sysBlock, 0o755)
	mountsPath := filepath.Join(dir, "mounts")
	_ = os.WriteFile(mountsPath, nil, 0o644)
	createFakeBlock(t, sysBlock, "sdc", "pci/usb1/1-1", "1", "31250000", "Test", "USB")

	imgRaw := filepath.Join(dir, "matrixos.img")
	imgXZ := filepath.Join(dir, "matrixos.img.xz")
	imgGZ := filepath.Join(dir, "matrixos.img.gz")
	imgBZ2 := filepath.Join(dir, "matrixos.img.bz2")
	imgQcow := filepath.Join(dir, "matrixos.qcow2")
	for _, p := range []string{imgRaw, imgXZ, imgGZ, imgBZ2, imgQcow} {
		_ = os.WriteFile(p, []byte("data"), 0o644)
	}

	cases := []struct {
		name    string
		req     FlashRequest
		wantErr bool
	}{
		{"unconfirmed", FlashRequest{imgRaw, "/dev/sdc", false}, true},
		{"qcow2 rejected", FlashRequest{imgQcow, "/dev/sdc", true}, true},
		{"partition rejected", FlashRequest{imgRaw, "/dev/sdc1", true}, true},
		{"non-usb rejected", FlashRequest{imgRaw, "/dev/sda", true}, true},
		{"valid raw", FlashRequest{imgRaw, "/dev/sdc", true}, false},
		{"valid xz", FlashRequest{imgXZ, "/dev/sdc", true}, false},
		{"valid gz", FlashRequest{imgGZ, "/dev/sdc", true}, false},
		{"valid bz2", FlashRequest{imgBZ2, "/dev/sdc", true}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateFlashRequest(tc.req, sysBlock, mountsPath)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v wantErr=%v", err, tc.wantErr)
			}
		})
	}
}

func TestListFlashableImages(t *testing.T) {
	dir := t.TempDir()
	extDir := t.TempDir()
	for _, name := range []string{"a.img", "b.img.xz", "c.img.gz", "d.img.bz2", "e.qcow2", "b.img.xz.sha256", "b.img.xz.asc"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(extDir, "linked.img.xz")
	payload := bytes.Repeat([]byte("Z"), 2048)
	if err := os.WriteFile(target, payload, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "linked.img.xz")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(extDir, "missing.img.xz"), filepath.Join(dir, "broken.img.xz")); err != nil {
		t.Fatal(err)
	}

	got := ListFlashableImages(dir)
	sizes := make(map[string]int64)
	for _, it := range got {
		sizes[it.Name] = it.Size
	}
	if len(got) != 5 {
		t.Fatalf("expected 5 flashable images (excluding qcow2/sidecars/broken symlink), got %+v", got)
	}
	for _, want := range []string{"a.img", "b.img.xz", "c.img.gz", "d.img.bz2", "linked.img.xz"} {
		if _, ok := sizes[want]; !ok {
			t.Errorf("missing %q in %+v", want, got)
		}
	}
	if sizes["linked.img.xz"] != int64(len(payload)) {
		t.Errorf("expected symlinked image to report target size %d, got %d", len(payload), sizes["linked.img.xz"])
	}
}

func TestBuildPkexecDDArgs(t *testing.T) {
	args := BuildPkexecDDArgs("/usr/bin/dd", "/dev/sdc")
	want := []string{"/usr/bin/dd", "of=/dev/sdc", "bs=4M", "conv=fsync", "status=progress"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("got %v, want %v", args, want)
	}
}

func writeGzipFile(t *testing.T, dst string, data []byte) {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFlashDirectFormats(t *testing.T) {
	dir := t.TempDir()
	payload := bytes.Repeat([]byte("matrixOS-usb-test-"), 1024)
	rawSrc := filepath.Join(dir, "test.img")
	if err := os.WriteFile(rawSrc, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	checkStream := func(t *testing.T, src string) {
		t.Helper()
		dst := filepath.Join(t.TempDir(), "target")
		dstFile, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		stream, waitFn, err := openImageStream(context.Background(), src)
		if err != nil {
			_ = dstFile.Close()
			t.Fatal(err)
		}
		if err := copyStreamToFile(context.Background(), stream, dstFile, func(string) {}); err != nil {
			_ = stream.Close()
			t.Fatal(err)
		}
		if err := waitFn(); err != nil {
			_ = stream.Close()
			t.Fatal(err)
		}
		_ = stream.Close()
		got, err := os.ReadFile(dst)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, payload) {
			t.Fatalf("flashed payload mismatch for %s", filepath.Base(src))
		}
	}

	t.Run("raw", func(t *testing.T) {
		checkStream(t, rawSrc)
	})
	t.Run("gz", func(t *testing.T) {
		gzSrc := rawSrc + ".gz"
		writeGzipFile(t, gzSrc, payload)
		checkStream(t, gzSrc)
	})
	t.Run("zstd", func(t *testing.T) {
		zstdBin := resolveBundledBinary("matrixos-zstd", "zstd")
		if zstdBin == "" {
			t.Skip("zstd not available")
		}
		zstSrc := rawSrc + ".zst"
		if err := exec.Command(zstdBin, "-f", "-q", "-o", zstSrc, rawSrc).Run(); err != nil {
			t.Fatal(err)
		}
		checkStream(t, zstSrc)
		data, err := os.ReadFile(zstSrc)
		if err != nil {
			t.Fatal(err)
		}
		zstdSrc := rawSrc + ".zstd"
		if err := os.WriteFile(zstdSrc, data, 0o644); err != nil {
			t.Fatal(err)
		}
		checkStream(t, zstdSrc)
	})
	t.Run("xz", func(t *testing.T) {
		if _, err := exec.LookPath("xz"); err != nil {
			t.Skip("xz not available")
		}
		xzSrc := rawSrc + ".xz"
		if err := exec.Command("xz", "-k", "-f", rawSrc).Run(); err != nil {
			t.Fatal(err)
		}
		checkStream(t, xzSrc)
	})
	t.Run("bz2", func(t *testing.T) {
		if _, err := exec.LookPath("bzip2"); err != nil {
			t.Skip("bzip2 not available")
		}
		bz2Src := rawSrc + ".bz2"
		if err := exec.Command("bzip2", "-k", "-f", rawSrc).Run(); err != nil {
			t.Fatal(err)
		}
		checkStream(t, bz2Src)
	})
}

func TestParseMountsFailClosedAndProtection(t *testing.T) {
	if _, _, err := parseMountsForDisk("/nonexistent-mounts-file", "sdc"); err == nil {
		t.Fatal("expected error when mounts file cannot be opened (fail closed)")
	}
	// Passing /proc/mounts format (missing " - " separator) must fail closed.
	legacyMounts := filepath.Join(t.TempDir(), "legacy-mounts")
	if err := os.WriteFile(legacyMounts, []byte("/dev/sdb2 /sysroot btrfs ro 0 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := parseMountsForDisk(legacyMounts, "sdb"); err == nil {
		t.Fatal("expected error on malformed /proc/mounts-format line (fail closed)")
	}
	mounts := filepath.Join(t.TempDir(), "mountinfo")
	content := mountInfoLine(1, "/sysroot", "/dev/sdb2", "btrfs") +
		mountInfoLine(2, "/boot", "/dev/nvme0n1p2", "vfat") +
		mountInfoLine(3, "/mnt/other", "/dev/sdaa1", "ext4")
	if err := os.WriteFile(mounts, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, prot, err := parseMountsForDisk(mounts, "sdb"); err != nil || !prot {
		t.Fatalf("expected sdb (/sysroot) protected, got (prot=%t, err=%v)", prot, err)
	}
	if _, prot, err := parseMountsForDisk(mounts, "nvme0n1"); err != nil || !prot {
		t.Fatalf("expected nvme0n1 (nvme0n1p2 /boot) protected, got (prot=%t, err=%v)", prot, err)
	}
	if mounted, prot, err := parseMountsForDisk(mounts, "sda"); err != nil || prot || len(mounted) != 0 {
		t.Fatalf("expected sda unaffected by sdaa1, got (mounted=%v, prot=%t, err=%v)", mounted, prot, err)
	}
}

func TestListUSBDevicesExcludesBlockHolders(t *testing.T) {
	sysBlock := t.TempDir()
	mounts := filepath.Join(t.TempDir(), "mounts")
	if err := os.WriteFile(mounts, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	createFakeBlock(t, sysBlock, "sdb", "pci/usb1/1-1", "1", "31250000", "USB", "LuksRoot")
	holderDir := filepath.Join(sysBlock, "sdb", "sdb3", "holders")
	if err := os.MkdirAll(holderDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(holderDir, "dm-0"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	createFakeBlock(t, sysBlock, "sdc", "pci/usb2/2-1", "1", "31250000", "USB", "CleanStick")

	got, err := listUSBDevicesFrom(sysBlock, mounts)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Path != "/dev/sdc" {
		t.Fatalf("expected only /dev/sdc (sdb has dm-0 holder), got %+v", got)
	}
}

func TestCtxReaderCancelsImmediately(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := ctxReader{ctx: ctx, r: bytes.NewReader([]byte("data"))}
	buf := make([]byte, 4)
	if _, err := r.Read(buf); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestIsDiskOrPartition(t *testing.T) {
	cases := []struct {
		src, disk string
		want      bool
	}{
		{"/dev/nvme0n1", "nvme0n1", true},
		{"/dev/nvme0n1p1", "nvme0n1", true},
		{"/dev/nvme0n1p12", "nvme0n1", true},
		{"/dev/nvme0n10", "nvme0n1", false},
		{"/dev/nvme0n10p1", "nvme0n1", false},
		{"/dev/mmcblk1", "mmcblk1", true},
		{"/dev/mmcblk1p2", "mmcblk1", true},
		{"/dev/mmcblk10p1", "mmcblk1", false},
		{"/dev/sda", "sda", true},
		{"/dev/sda1", "sda", true},
		{"/dev/sda12", "sda", true},
		{"/dev/sdaa1", "sda", false},
		{"/dev/sda1p1", "sda", false},
		{"/dev/foo", "", false},
		{"/dev/", "", false},
	}
	for _, tc := range cases {
		if got := isDiskOrPartition(tc.src, tc.disk); got != tc.want {
			t.Errorf("isDiskOrPartition(%q, %q) = %t, want %t", tc.src, tc.disk, got, tc.want)
		}
	}
}

func TestParseMountsProtectedRootsAndUnescape(t *testing.T) {
	mounts := filepath.Join(t.TempDir(), "mountinfo")
	content := mountInfoLine(1, "/etc", "/dev/sdb1", "ext4") +
		mountInfoLine(2, "/ostree", "/dev/sdc1", "btrfs") +
		mountInfoLine(3, "/var/home", "/dev/sdd1", "btrfs") +
		mountInfoLine(4, `/run/media/user/MY\040USB\011\134\012\043`, "/dev/sdf1", "vfat") +
		mountInfoLine(5, "/boot", "/dev/nvme0n10p1", "vfat")
	if err := os.WriteFile(mounts, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, disk := range []string{"sdb", "sdc", "sdd"} {
		if _, prot, err := parseMountsForDisk(mounts, disk); err != nil || !prot {
			t.Fatalf("expected %s protected, got (prot=%t, err=%v)", disk, prot, err)
		}
	}
	if mounted, prot, err := parseMountsForDisk(mounts, "nvme0n1"); err != nil || prot || len(mounted) != 0 {
		t.Fatalf("expected nvme0n1 unaffected by nvme0n10p1, got (mounted=%v, prot=%t, err=%v)", mounted, prot, err)
	}
	// Verify filesystems.ParseMountInfoFile decodes \040, \011, \134, \012, and arbitrary \ooo (\043 -> '#').
	entries, prot, err := parseDiskMountEntries(mounts, "sdf")
	if err != nil || prot || len(entries) != 1 {
		t.Fatalf("parseDiskMountEntries(sdf) got (entries=%+v, prot=%t, err=%v)", entries, prot, err)
	}
	wantTarget := "/run/media/user/MY USB\t\\\n#"
	if entries[0].Target != wantTarget {
		t.Fatalf("got unescaped target %q, want %q", entries[0].Target, wantTarget)
	}
}

func TestParseDiskMountEntriesOrderingAndProtection(t *testing.T) {
	mounts := filepath.Join(t.TempDir(), "mountinfo")
	content := mountInfoLine(1, "/mnt/usb", "/dev/sdc", "ext4") +
		mountInfoLine(2, "/mnt/usb/boot", "/dev/sdc1", "vfat") +
		mountInfoLine(3, "/mnt/usb/boot/efi", "/dev/sdc2", "vfat") +
		mountInfoLine(4, "/mnt/over", "/dev/sdc3", "ext4") +
		mountInfoLine(5, "/mnt/over", "/dev/sdc4", "ext4") +
		mountInfoLine(6, "/boot/", "/dev/sdd1", "vfat")
	if err := os.WriteFile(mounts, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	entries, prot, err := parseDiskMountEntries(mounts, "sdc")
	if err != nil || prot {
		t.Fatalf("parseDiskMountEntries(sdc) got (prot=%t, err=%v)", prot, err)
	}
	want := []diskMount{
		{Device: "/dev/sdc2", Target: "/mnt/usb/boot/efi"},
		{Device: "/dev/sdc1", Target: "/mnt/usb/boot"},
		{Device: "/dev/sdc4", Target: "/mnt/over"},
		{Device: "/dev/sdc3", Target: "/mnt/over"},
		{Device: "/dev/sdc", Target: "/mnt/usb"},
	}
	if !reflect.DeepEqual(entries, want) {
		t.Fatalf("got entries %+v, want %+v", entries, want)
	}

	if _, prot, err := parseDiskMountEntries(mounts, "sdd"); err != nil || !prot {
		t.Fatalf("expected /boot/ trailing slash protected, got (prot=%t, err=%v)", prot, err)
	}
}

func TestUnmountDevicePartitionsWith(t *testing.T) {
	t.Run("nothing mounted", func(t *testing.T) {
		mounts := filepath.Join(t.TempDir(), "mounts")
		_ = os.WriteFile(mounts, nil, 0o644)
		called := 0
		ops := unmountOps{
			lookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
			run: func(context.Context, string, ...string) ([]byte, error) {
				called++
				return nil, nil
			},
			geteuid: func() int { return 1000 },
		}
		if err := unmountDevicePartitionsWith(context.Background(), "sdc", mounts, nil, ops); err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if called != 0 {
			t.Fatalf("expected 0 commands, got %d", called)
		}
	})

	t.Run("refuses protected OS mount", func(t *testing.T) {
		mounts := filepath.Join(t.TempDir(), "mountinfo")
		_ = os.WriteFile(mounts, []byte(mountInfoLine(1, "/boot", "/dev/sdc1", "vfat")), 0o644)
		called := 0
		ops := unmountOps{
			lookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
			run: func(context.Context, string, ...string) ([]byte, error) {
				called++
				return nil, nil
			},
			geteuid: func() int { return 1000 },
		}
		err := unmountDevicePartitionsWith(context.Background(), "sdc", mounts, nil, ops)
		if err == nil || !strings.Contains(err.Error(), "protected OS mount") {
			t.Fatalf("expected protected mount error, got %v", err)
		}
		if called != 0 {
			t.Fatalf("expected 0 commands, got %d", called)
		}
	})

	t.Run("nested partitions and whole disk via udisksctl", func(t *testing.T) {
		mounts := filepath.Join(t.TempDir(), "mountinfo")
		_ = os.WriteFile(mounts, []byte(mountInfoLine(1, "/mnt/usb", "/dev/sdc", "ext4")+mountInfoLine(2, "/mnt/usb/efi", "/dev/sdc1", "vfat")), 0o644)
		var calls []string
		ops := unmountOps{
			lookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
			run: func(_ context.Context, bin string, args ...string) ([]byte, error) {
				calls = append(calls, bin+" "+strings.Join(args, " "))
				if len(calls) == 2 {
					_ = os.WriteFile(mounts, nil, 0o644)
				}
				return nil, nil
			},
			geteuid: func() int { return 1000 },
		}
		if err := unmountDevicePartitionsWith(context.Background(), "sdc", mounts, nil, ops); err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		want := []string{
			"/usr/bin/udisksctl unmount -b /dev/sdc1",
			"/usr/bin/udisksctl unmount -b /dev/sdc",
		}
		if !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls = %v, want %v", calls, want)
		}
	})

	t.Run("fallback to pkexec umount when udisksctl missing or fails", func(t *testing.T) {
		mounts := filepath.Join(t.TempDir(), "mountinfo")
		_ = os.WriteFile(mounts, []byte(mountInfoLine(1, "/mnt/usb", "/dev/sdc", "ext4")+mountInfoLine(2, "/mnt/usb/efi", "/dev/sdc1", "vfat")), 0o644)
		var calls []string
		ops := unmountOps{
			lookPath: func(name string) (string, error) {
				if name == "udisksctl" {
					return "/usr/bin/udisksctl", nil
				}
				return "/usr/bin/" + name, nil
			},
			run: func(_ context.Context, bin string, args ...string) ([]byte, error) {
				calls = append(calls, bin+" "+strings.Join(args, " "))
				if bin == "/usr/bin/udisksctl" {
					return []byte("Error unmounting: not authorized"), errors.New("exit status 1")
				}
				_ = os.WriteFile(mounts, nil, 0o644)
				return nil, nil
			},
			geteuid: func() int { return 1000 },
		}
		if err := unmountDevicePartitionsWith(context.Background(), "sdc", mounts, nil, ops); err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		want := []string{
			"/usr/bin/udisksctl unmount -b /dev/sdc1",
			"/usr/bin/udisksctl unmount -b /dev/sdc",
			"/usr/bin/pkexec /usr/bin/umount -c -- /mnt/usb/efi /mnt/usb",
		}
		if !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls = %v, want %v", calls, want)
		}
	})

	t.Run("fallback to direct umount when running as root", func(t *testing.T) {
		mounts := filepath.Join(t.TempDir(), "mountinfo")
		_ = os.WriteFile(mounts, []byte(mountInfoLine(1, "/mnt/usb", "/dev/sdc1", "vfat")), 0o644)
		var calls []string
		ops := unmountOps{
			lookPath: func(name string) (string, error) {
				if name == "udisksctl" {
					return "", exec.ErrNotFound
				}
				return "/usr/bin/" + name, nil
			},
			run: func(_ context.Context, bin string, args ...string) ([]byte, error) {
				calls = append(calls, bin+" "+strings.Join(args, " "))
				_ = os.WriteFile(mounts, nil, 0o644)
				return nil, nil
			},
			geteuid: func() int { return 0 },
		}
		if err := unmountDevicePartitionsWith(context.Background(), "sdc", mounts, nil, ops); err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		want := []string{"/usr/bin/umount -c -- /mnt/usb"}
		if !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls = %v, want %v", calls, want)
		}
	})

	t.Run("cancelled context stops before pkexec fallback", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		mounts := filepath.Join(t.TempDir(), "mountinfo")
		_ = os.WriteFile(mounts, []byte(mountInfoLine(1, "/mnt/usb", "/dev/sdc1", "vfat")), 0o644)
		var calls []string
		ops := unmountOps{
			lookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
			run: func(_ context.Context, bin string, args ...string) ([]byte, error) {
				calls = append(calls, bin)
				cancel()
				return nil, context.Canceled
			},
			geteuid: func() int { return 1000 },
		}
		err := unmountDevicePartitionsWith(ctx, "sdc", mounts, nil, ops)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if len(calls) != 1 || calls[0] != "/usr/bin/udisksctl" {
			t.Fatalf("expected only udisksctl before cancel, got %v", calls)
		}
	})

	t.Run("pre-cancelled context skips all commands", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		mounts := filepath.Join(t.TempDir(), "mountinfo")
		_ = os.WriteFile(mounts, []byte(mountInfoLine(1, "/mnt/usb", "/dev/sdc1", "vfat")), 0o644)
		called := 0
		ops := unmountOps{
			lookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
			run: func(context.Context, string, ...string) ([]byte, error) {
				called++
				return nil, nil
			},
			geteuid: func() int { return 1000 },
		}
		if err := unmountDevicePartitionsWith(ctx, "sdc", mounts, nil, ops); !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if called != 0 {
			t.Fatalf("expected 0 commands for pre-cancelled ctx, got %d", called)
		}
	})

	t.Run("fail closed when mount persists", func(t *testing.T) {
		mounts := filepath.Join(t.TempDir(), "mountinfo")
		_ = os.WriteFile(mounts, []byte(mountInfoLine(1, "/mnt/usb", "/dev/sdc1", "vfat")), 0o644)
		ops := unmountOps{
			lookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
			run:      func(context.Context, string, ...string) ([]byte, error) { return nil, nil },
			geteuid:  func() int { return 1000 },
		}
		err := unmountDevicePartitionsWith(context.Background(), "sdc", mounts, nil, ops)
		if err == nil || !strings.Contains(err.Error(), "still mounted after unmount") {
			t.Fatalf("expected still mounted error, got %v", err)
		}
	})
}

func TestIsProtectedTargetSubpaths(t *testing.T) {
	protected := []string{"/", "/boot", "/boot/grub", "/home/alice", "/var/log", "/usr/local", "/sysroot/ostree", "/etc/matrixos"}
	for _, p := range protected {
		if !isProtectedTarget(p) {
			t.Errorf("expected %q to be protected", p)
		}
	}
	unprotected := []string{"/run/media/alice/USB", "/mnt/usb", "/tmp/mount", "/home2/disk"}
	for _, p := range unprotected {
		if isProtectedTarget(p) {
			t.Errorf("expected %q not to be protected", p)
		}
	}
}

type failingReader struct {
	sent bool
	err  error
}

func (f *failingReader) Read(p []byte) (int, error) {
	if !f.sent {
		f.sent = true
		return copy(p, "partial-data"), nil
	}
	return 0, f.err
}

type blockingReader struct {
	ctx context.Context
}

func (b *blockingReader) Read(_ []byte) (int, error) {
	<-b.ctx.Done()
	return 0, b.ctx.Err()
}

func TestStreamToCommandReportsReaderErrorAndCancelsOnEarlyExit(t *testing.T) {
	t.Run("reader error fails even when child exits 0", func(t *testing.T) {
		ctx := context.Background()
		cmd := exec.CommandContext(ctx, "cat")
		r := &failingReader{err: errors.New("corrupt gzip CRC")}
		err := streamToCommand(ctx, cmd, r, nil, nil)
		if err == nil || !strings.Contains(err.Error(), "corrupt gzip CRC") {
			t.Fatalf("expected corrupt gzip CRC error, got %v", err)
		}
	})

	t.Run("early child exit cancels blocking source reader", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		cancelled := false
		cancelSrc := func() {
			cancelled = true
			cancel()
		}
		cmd := exec.CommandContext(ctx, "false")
		err := streamToCommand(ctx, cmd, &blockingReader{ctx: ctx}, cancelSrc, nil)
		if err == nil {
			t.Fatal("expected error from false command")
		}
		if !cancelled {
			t.Fatal("expected cancelSrc to be invoked on early child failure")
		}
	})
}

func TestIsUDisksUnavailable(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"canceled", context.Canceled, false},
		{"deadline", context.DeadlineExceeded, false},
		{"auth dismissed", dbus.Error{Name: "org.freedesktop.UDisks2.Error.NotAuthorizedDismissed"}, false},
		{"auth denied", dbus.Error{Name: "org.freedesktop.UDisks2.Error.NotAuthorized"}, false},
		{"device busy", dbus.Error{Name: "org.freedesktop.UDisks2.Error.DeviceBusy"}, false},
		{"service unknown", dbus.Error{Name: "org.freedesktop.DBus.Error.ServiceUnknown"}, true},
		{"no owner", dbus.Error{Name: "org.freedesktop.DBus.Error.NameHasNoOwner"}, true},
		{"no server", dbus.Error{Name: "org.freedesktop.DBus.Error.NoServer"}, true},
		{"unknown method", dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownMethod"}, true},
		{"unknown interface", dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownInterface"}, true},
		{"unknown object fails closed", dbus.Error{Name: "org.freedesktop.DBus.Error.UnknownObject"}, false},
		{"wrapped unavailable sentinel", fmt.Errorf("%w: no bus", errUDisksUnavailable), true},
		{"io.EOF fails closed", io.EOF, false},
		{"dbus.ErrClosed fails closed", dbus.ErrClosed, false},
		{"generic error fails closed", errors.New("unexpected decode failure"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isUDisksUnavailable(tc.err); got != tc.want {
				t.Fatalf("isUDisksUnavailable(%v) = %t, want %t", tc.err, got, tc.want)
			}
		})
	}
}

func TestOpenBlockDeviceWithUDisks2PreCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f, err := openBlockDeviceWithUDisks2(ctx, "/dev/sdc")
	if f != nil {
		_ = f.Close()
		t.Fatal("expected nil file on pre-cancelled context")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestCopyStreamToFileCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f, err := os.CreateTemp(t.TempDir(), "flash-cancel-*")
	if err != nil {
		t.Fatal(err)
	}
	err = copyStreamToFile(ctx, bytes.NewReader([]byte("data")), f, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if _, cerr := f.Write([]byte("x")); cerr == nil {
		t.Fatal("expected file to be closed after copyStreamToFile returned")
	}
	st, err := os.Stat(f.Name())
	if err != nil || st.Size() != 0 {
		t.Fatalf("expected 0 bytes written on cancelled copy, got size=%v err=%v", st, err)
	}
}

func TestUnixFDGuard(t *testing.T) {
	t.Run("claimed fd survives abortAll", func(t *testing.T) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		defer w.Close()

		g := &unixFDGuard{}
		g.record(&dbus.Message{Type: dbus.TypeMethodReply, Body: []any{dbus.UnixFD(r.Fd())}})
		if !g.claim(int(r.Fd())) {
			t.Fatal("expected claim to succeed before abortAll")
		}
		g.abortAll()
		var buf [1]byte
		if _, err := w.Write([]byte("z")); err != nil {
			t.Fatalf("expected claimed fd to remain open: %v", err)
		}
		if n, err := r.Read(buf[:]); err != nil || n != 1 || buf[0] != 'z' {
			t.Fatalf("expected claimed fd readable, got n=%d err=%v", n, err)
		}
	})

	t.Run("unclaimed fd closed on abortAll", func(t *testing.T) {
		fds := make([]int, 2)
		if err := syscall.Pipe2(fds, syscall.O_CLOEXEC); err != nil {
			t.Fatal(err)
		}
		defer syscall.Close(fds[1])

		g := &unixFDGuard{}
		g.record(&dbus.Message{Type: dbus.TypeMethodReply, Body: []any{dbus.UnixFD(fds[0])}})
		g.abortAll()
		var buf [1]byte
		if _, err := syscall.Read(fds[0], buf[:]); !errors.Is(err, syscall.EBADF) {
			_ = syscall.Close(fds[0])
			t.Fatalf("expected unclaimed fd closed (EBADF), got %v", err)
		}
	})

	t.Run("late reply after abortAll closed immediately", func(t *testing.T) {
		fds := make([]int, 2)
		if err := syscall.Pipe2(fds, syscall.O_CLOEXEC); err != nil {
			t.Fatal(err)
		}
		defer syscall.Close(fds[1])

		g := &unixFDGuard{}
		g.abortAll()
		g.record(&dbus.Message{Type: dbus.TypeMethodReply, Body: []any{dbus.UnixFD(fds[0])}})
		if g.claim(fds[0]) {
			t.Fatal("expected claim after abortAll to return false")
		}
		var buf [1]byte
		if _, err := syscall.Read(fds[0], buf[:]); !errors.Is(err, syscall.EBADF) {
			_ = syscall.Close(fds[0])
			t.Fatalf("expected late fd closed (EBADF), got %v", err)
		}
	})
}
