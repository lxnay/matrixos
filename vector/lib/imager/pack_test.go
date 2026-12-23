package imager

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"matrixos/vector/lib/config"
	"matrixos/vector/lib/filesystems"
	"matrixos/vector/lib/ostree"
	"matrixos/vector/lib/runner"
)

func TestNewUUIDv4AndFatVolumeID(t *testing.T) {
	uuidRe := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	u1, err := newUUIDv4()
	if err != nil {
		t.Fatalf("newUUIDv4: %v", err)
	}
	u2, err := newUUIDv4()
	if err != nil {
		t.Fatalf("newUUIDv4: %v", err)
	}
	if !uuidRe.MatchString(u1) || !uuidRe.MatchString(u2) {
		t.Errorf("invalid UUIDv4 format: %q %q", u1, u2)
	}
	if u1 == u2 {
		t.Errorf("expected distinct UUIDs, both %q", u1)
	}

	volRe := regexp.MustCompile(`^[0-9A-F]{8}$`)
	vol, fsUUID, err := newFatVolumeID()
	if err != nil {
		t.Fatalf("newFatVolumeID: %v", err)
	}
	if !volRe.MatchString(vol) {
		t.Errorf("invalid FAT volume ID: %q", vol)
	}
	if fsUUID != vol[:4]+"-"+vol[4:] {
		t.Errorf("fsUUID %q does not match volID %q", fsUUID, vol)
	}
}

func TestParseSfdiskLayout(t *testing.T) {
	validJSON := `{
		"partitiontable": {
			"sectorsize": 512,
			"partitions": [
				{"start": 2048, "size": 1228800},
				{"start": 1230848, "size": 2097152},
				{"start": 3328000, "size": 63759360}
			]
		}
	}`
	efi, boot, root, err := parseSfdiskLayout([]byte(validJSON))
	if err != nil {
		t.Fatalf("parseSfdiskLayout valid: %v", err)
	}
	if efi.offsetBytes != 2048*512 || efi.sizeBytes != 1228800*512 {
		t.Errorf("unexpected efi extent: %+v", efi)
	}
	if boot.offsetBytes != 1230848*512 || boot.sizeBytes != 2097152*512 {
		t.Errorf("unexpected boot extent: %+v", boot)
	}
	if root.offsetBytes != 3328000*512 || root.sizeBytes != 63759360*512 {
		t.Errorf("unexpected root extent: %+v", root)
	}

	badCases := []struct {
		name string
		data string
	}{
		{"invalid_json", `{not json`},
		{"zero_sectorsize", `{"partitiontable":{"sectorsize":0,"partitions":[{"start":1,"size":2},{"start":3,"size":2},{"start":5,"size":2}]}}`},
		{"wrong_count", `{"partitiontable":{"sectorsize":512,"partitions":[{"start":2048,"size":10}]}}`},
		{"zero_size", `{"partitiontable":{"sectorsize":512,"partitions":[{"start":2048,"size":0},{"start":2048,"size":10},{"start":2058,"size":10}]}}`},
		{"overlap", `{"partitiontable":{"sectorsize":512,"partitions":[{"start":2048,"size":100},{"start":2100,"size":100},{"start":2200,"size":100}]}}`},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, _, err := parseSfdiskLayout([]byte(tc.data)); err == nil {
				t.Errorf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestMergeCaseInsensitiveDir(t *testing.T) {
	t.Run("MergesEfiDirectories", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "efi", "BOOT"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(root, "EFI", "systemd"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "efi", "BOOT", "BOOTX64.EFI"), []byte("boot"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "EFI", "systemd", "systemd-bootx64.efi"), []byte("sd"), 0o644); err != nil {
			t.Fatal(err)
		}

		if err := mergeCaseInsensitiveDir(root); err != nil {
			t.Fatalf("mergeCaseInsensitiveDir: %v", err)
		}
		if _, err := os.Stat(filepath.Join(root, "efi")); !os.IsNotExist(err) {
			// Verify only one directory entry survives at root.
			entries, _ := os.ReadDir(root)
			if len(entries) != 1 || entries[0].Name() != "EFI" {
				t.Fatalf("expected only EFI directory, got %v", entries)
			}
		}
		if data, err := os.ReadFile(filepath.Join(root, "EFI", "BOOT", "BOOTX64.EFI")); err != nil || string(data) != "boot" {
			t.Errorf("BOOTX64.EFI missing or corrupted: %q %v", data, err)
		}
		if data, err := os.ReadFile(filepath.Join(root, "EFI", "systemd", "systemd-bootx64.efi")); err != nil || string(data) != "sd" {
			t.Errorf("systemd-bootx64.efi missing or corrupted: %q %v", data, err)
		}
	})

	t.Run("RejectsFileCollision", func(t *testing.T) {
		root := t.TempDir()
		os.WriteFile(filepath.Join(root, "foo.efi"), []byte("1"), 0o644)
		os.WriteFile(filepath.Join(root, "FOO.EFI"), []byte("2"), 0o644)
		err := mergeCaseInsensitiveDir(root)
		if err == nil || !strings.Contains(err.Error(), "collision") {
			t.Fatalf("expected collision error, got %v", err)
		}
	})
}

func TestNormalizeOstreeBootForVfat(t *testing.T) {
	t.Run("PromotesLoaderAndRemovesBootSelfLink", func(t *testing.T) {
		boot := t.TempDir()
		if err := os.MkdirAll(filepath.Join(boot, "loader.1", "entries"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(boot, "loader.1", "entries", "ostree-1.conf"), []byte("title test\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("loader.1", filepath.Join(boot, "loader")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(".", filepath.Join(boot, "boot")); err != nil {
			t.Fatal(err)
		}

		if err := normalizeOstreeBootForVfat(boot); err != nil {
			t.Fatalf("normalizeOstreeBootForVfat: %v", err)
		}
		fi, err := os.Lstat(filepath.Join(boot, "loader"))
		if err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
			t.Fatalf("expected real loader dir, got fi=%v err=%v", fi, err)
		}
		if _, err := os.Lstat(filepath.Join(boot, "boot")); !os.IsNotExist(err) {
			t.Errorf("expected boot self-symlink removed, err=%v", err)
		}
		if _, err := os.Stat(filepath.Join(boot, "loader", "entries", "ostree-1.conf")); err != nil {
			t.Errorf("entry missing after promotion: %v", err)
		}
	})

	t.Run("RejectsEscapingLoaderSymlink", func(t *testing.T) {
		boot := t.TempDir()
		if err := os.Symlink("../outside", filepath.Join(boot, "loader")); err != nil {
			t.Fatal(err)
		}
		err := normalizeOstreeBootForVfat(boot)
		if err == nil || !strings.Contains(err.Error(), "escapes") {
			t.Fatalf("expected escaping symlink error, got %v", err)
		}
	})

	t.Run("RejectsUnexpectedSymlink", func(t *testing.T) {
		boot := t.TempDir()
		if err := os.WriteFile(filepath.Join(boot, "real"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("real", filepath.Join(boot, "extra")); err != nil {
			t.Fatal(err)
		}
		err := normalizeOstreeBootForVfat(boot)
		if err == nil || !strings.Contains(err.Error(), "unexpected symlink") {
			t.Fatalf("expected unexpected symlink error, got %v", err)
		}
	})
}

func TestWriteSparsePartition(t *testing.T) {
	tmp := t.TempDir()
	dst := filepath.Join(tmp, "disk.img")
	src := filepath.Join(tmp, "part.img")
	if err := createSparseFile(dst, 8*1024*1024); err != nil {
		t.Fatal(err)
	}
	if err := createSparseFile(src, 2*1024*1024); err != nil {
		t.Fatal(err)
	}
	sf, err := os.OpenFile(src, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	payload := []byte("MATRIXOS_SPARSE_MARKER")
	if _, err := sf.WriteAt(payload, 512*1024); err != nil {
		sf.Close()
		t.Fatal(err)
	}
	sf.Close()

	const partOffset = 1024 * 1024
	if err := writeSparsePartition(dst, partOffset, src, 2*1024*1024); err != nil {
		t.Fatalf("writeSparsePartition: %v", err)
	}

	df, err := os.Open(dst)
	if err != nil {
		t.Fatal(err)
	}
	defer df.Close()
	got := make([]byte, len(payload))
	if _, err := df.ReadAt(got, partOffset+512*1024); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Errorf("got %q, want %q", got, payload)
	}

	if err := writeSparsePartition(dst, partOffset, src, 1024); err == nil {
		t.Error("expected overflow error when src exceeds maxSize")
	}
}

func TestInstallImageFiles_SystemdBootAndGrub(t *testing.T) {
	t.Run("SystemdBootSignedAndRandomSeed", func(t *testing.T) {
		tmp := t.TempDir()
		rootfs := filepath.Join(tmp, "rootfs")
		efiDir := filepath.Join(tmp, "efi")
		bootDir := filepath.Join(tmp, "boot")
		srcDir := filepath.Join(rootfs, "usr", "lib", "systemd", "boot", "efi")
		os.MkdirAll(srcDir, 0o755)
		os.WriteFile(filepath.Join(srcDir, "systemd-bootx64.efi.signed"), []byte("signed-x64"), 0o644)
		os.WriteFile(filepath.Join(srcDir, "systemd-bootia32.efi.signed"), []byte("signed-ia32"), 0o644)

		cfg := baseImageConfig()
		cfg.Items["Imager.Bootloader"] = []string{"systemd-boot"}
		im := newTestImager(cfg, &ostree.MockOstree{})
		im.imageLayout = &imagePartitionLayout{}
		im.SetRootfs(rootfs)
		im.efifsMount = efiDir
		im.bootfsMount = bootDir
		im.devicePath = "/tmp/disk.img"

		if err := im.InstallBootloader(); err != nil {
			t.Fatalf("InstallBootloader (systemd-boot): %v", err)
		}
		for _, p := range []string{
			filepath.Join(efiDir, "EFI", "systemd", "systemd-bootx64.efi"),
			filepath.Join(efiDir, "EFI", "BOOT", "BOOTX64.EFI"),
		} {
			if data, err := os.ReadFile(p); err != nil || string(data) != "signed-x64" {
				t.Errorf("%s: got %q err=%v", p, data, err)
			}
		}
		if data, err := os.ReadFile(filepath.Join(efiDir, "EFI", "BOOT", "BOOTIA32.EFI")); err != nil || string(data) != "signed-ia32" {
			t.Errorf("BOOTIA32.EFI: got %q err=%v", data, err)
		}
		seedPath := filepath.Join(efiDir, "loader", "random-seed")
		fi, err := os.Stat(seedPath)
		if err != nil || fi.Size() != 32 || fi.Mode().Perm() != 0o600 {
			t.Errorf("random-seed invalid: fi=%v err=%v", fi, err)
		}
	})

	t.Run("GrubShimFontsAndModules", func(t *testing.T) {
		tmp := t.TempDir()
		rootfs := filepath.Join(tmp, "rootfs")
		efiDir := filepath.Join(tmp, "efi")
		bootDir := filepath.Join(tmp, "boot")
		os.MkdirAll(filepath.Join(rootfs, "usr", "lib", "grub", "x86_64-efi"), 0o755)
		os.MkdirAll(filepath.Join(rootfs, "usr", "share", "shim"), 0o755)
		os.MkdirAll(filepath.Join(rootfs, "usr", "share", "grub"), 0o755)
		os.WriteFile(filepath.Join(rootfs, "usr", "lib", "grub", "grub-x86_64.efi.signed"), []byte("grub-signed"), 0o644)
		os.WriteFile(filepath.Join(rootfs, "usr", "share", "shim", "BOOTX64.EFI"), []byte("shim"), 0o644)
		os.WriteFile(filepath.Join(rootfs, "usr", "share", "grub", "unicode.pf2"), []byte("font"), 0o644)
		os.WriteFile(filepath.Join(rootfs, "usr", "lib", "grub", "x86_64-efi", "btrfs.mod"), []byte("mod"), 0o644)

		cfg := baseImageConfig()
		cfg.Items["Imager.Bootloader"] = []string{"grub"}
		im := newTestImager(cfg, &ostree.MockOstree{})
		im.imageLayout = &imagePartitionLayout{}
		im.SetRootfs(rootfs)
		im.efifsMount = efiDir
		im.bootfsMount = bootDir
		im.devicePath = "/tmp/disk.img"

		if err := im.InstallBootloader(); err != nil {
			t.Fatalf("InstallBootloader (grub): %v", err)
		}
		if data, err := os.ReadFile(filepath.Join(efiDir, "EFI", "BOOT", "GRUBX64.EFI")); err != nil || string(data) != "grub-signed" {
			t.Errorf("GRUBX64.EFI: got %q err=%v", data, err)
		}
		if data, err := os.ReadFile(filepath.Join(efiDir, "EFI", "BOOT", "BOOTX64.EFI")); err != nil || string(data) != "shim" {
			t.Errorf("BOOTX64.EFI: got %q err=%v", data, err)
		}
		if _, err := os.Stat(filepath.Join(bootDir, "grub", "fonts", "unicode.pf2")); err != nil {
			t.Errorf("unicode.pf2 missing: %v", err)
		}
		if _, err := os.Stat(filepath.Join(bootDir, "grub", "x86_64-efi", "btrfs.mod")); err != nil {
			t.Errorf("btrfs.mod missing: %v", err)
		}
	})
}

func TestPackImagePartitions_EncryptedMock(t *testing.T) {
	tmp := t.TempDir()
	mountDir := filepath.Join(tmp, "mounts")
	stageRoot := filepath.Join(mountDir, "rootfs-test")
	efiDir := filepath.Join(stageRoot, "efi")
	bootDir := filepath.Join(stageRoot, "boot")
	os.MkdirAll(filepath.Join(efiDir, "EFI", "BOOT"), 0o755)
	os.MkdirAll(filepath.Join(bootDir, "loader.1"), 0o755)
	os.Symlink("loader.1", filepath.Join(bootDir, "loader"))
	os.WriteFile(filepath.Join(efiDir, "EFI", "BOOT", "BOOTX64.EFI"), []byte("efi"), 0o644)
	imgPath := filepath.Join(tmp, "disk.img")
	if err := createSparseFile(imgPath, 128*1024*1024); err != nil {
		t.Fatal(err)
	}

	mockRun := runner.NewMockRunner()
	cfg := baseImageConfig()
	cfg.Items["Imager.MountDir"] = []string{mountDir}
	cfg.Items["Imager.BootFilesystemType"] = []string{"vfat"}
	fsenc := &filesystems.MockFsenc{
		EncryptionEnabled_: true,
		EncryptionKey_:     "SecretPass",
	}
	im, err := NewImager(cfg, &ostree.MockOstree{}, fsenc, &NewImagerOptions{Mode: ModeCreateImageFile})
	if err != nil {
		t.Fatalf("NewImager: %v", err)
	}
	im.runner = mockRun.Run
	im.SetRef("matrixos/amd64/dev/bedrock")
	im.SetImagePath(imgPath)
	im.rootfsMount = stageRoot
	im.efifsMount = efiDir
	im.bootfsMount = bootDir
	im.imageLayout = &imagePartitionLayout{
		efi:        partitionExtent{offsetBytes: 1024 * 1024, sizeBytes: 4 * 1024 * 1024},
		boot:       partitionExtent{offsetBytes: 5 * 1024 * 1024, sizeBytes: 4 * 1024 * 1024},
		root:       partitionExtent{offsetBytes: 9 * 1024 * 1024, sizeBytes: 64 * 1024 * 1024},
		efiVolID:   "1234ABCD",
		bootVolID:  "ABCD1234",
		rootFsUUID: "11111111-1111-4111-8111-111111111111",
		luksUUID:   "22222222-2222-4222-8222-222222222222",
	}

	if err := im.packImagePartitions(); err != nil {
		t.Fatalf("packImagePartitions: %v", err)
	}

	var sawCrypt bool
	for _, c := range mockRun.Calls {
		if c.Name == "cryptsetup" {
			sawCrypt = true
			joined := strings.Join(c.Args, " ")
			if !strings.Contains(joined, "reencrypt --encrypt") || !strings.Contains(joined, "--disable-locks") || !strings.Contains(joined, "--uuid 22222222-2222-4222-8222-222222222222") {
				t.Errorf("unexpected cryptsetup args: %s", joined)
			}
		}
	}
	if !sawCrypt {
		t.Error("expected cryptsetup reencrypt invocation for encrypted root")
	}
	// Ensure empty mountpoint dirs remain in stageRoot.
	for _, d := range []string{efiDir, bootDir} {
		if entries, err := os.ReadDir(d); err != nil || len(entries) != 0 {
			t.Errorf("expected empty mountpoint dir %s, got entries=%v err=%v", d, entries, err)
		}
	}
	_ = config.MockConfig{}
}
