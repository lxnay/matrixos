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
		cfg.Items["Imager.BootFilesystemType"] = []string{"vfat"}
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

func TestPackImagePartitionsEncryptedUnalignedRoot(t *testing.T) {
	tmp := t.TempDir()
	mountDir := filepath.Join(tmp, "mounts")
	stageRoot := filepath.Join(mountDir, "stage")
	efiDir := filepath.Join(stageRoot, "efi")
	bootDir := filepath.Join(stageRoot, "boot")
	for _, d := range []string{efiDir, bootDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	imgPath := filepath.Join(tmp, "disk.img")
	if err := createSparseFile(imgPath, 80*1024*1024); err != nil {
		t.Fatal(err)
	}

	mockRun := runner.NewMockRunner()
	var sawShrink bool
	var plainImgSize int64
	var cryptContainerSize int64
	var sawCrypt bool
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
	im.runner = func(cmd *runner.Cmd) error {
		if err := mockRun.Run(cmd); err != nil {
			return err
		}
		if cmd.Name == "mkfs.btrfs" && len(cmd.Args) > 0 {
			for _, arg := range cmd.Args {
				if arg == "--shrink" {
					sawShrink = true
				}
			}
			plainPath := cmd.Args[len(cmd.Args)-1]
			// Simulate mkfs.btrfs --shrink reducing the plain image to 16 MiB.
			if err := os.Truncate(plainPath, 16*1024*1024); err != nil {
				return err
			}
			info, err := os.Stat(plainPath)
			if err != nil {
				return err
			}
			plainImgSize = info.Size()
		}
		if cmd.Name == "cryptsetup" && len(cmd.Args) > 0 {
			sawCrypt = true
			luksPath := cmd.Args[len(cmd.Args)-1]
			info, err := os.Stat(luksPath)
			if err != nil {
				return err
			}
			cryptContainerSize = info.Size()
			// Simulate cryptsetup reencrypt writing a header byte at offset 0.
			f, err := os.OpenFile(luksPath, os.O_RDWR, 0)
			if err != nil {
				return err
			}
			_, werr := f.WriteAt([]byte("LUKS"), 0)
			_ = f.Close()
			if werr != nil {
				return werr
			}
			// Simulate cryptsetup reencrypt rounding regular file sizes up to 4 KiB.
			if rem := cryptContainerSize % 4096; rem != 0 {
				if err := os.Truncate(luksPath, cryptContainerSize+(4096-rem)); err != nil {
					return err
				}
			}
		}
		return nil
	}
	im.SetRef("matrixos/amd64/dev/server")
	im.SetImagePath(imgPath)
	im.rootfsMount = stageRoot
	im.efifsMount = efiDir
	im.bootfsMount = bootDir
	rootPartSize := int64(64*1024*1024 - 512)
	im.imageLayout = &imagePartitionLayout{
		efi:        partitionExtent{offsetBytes: 1024 * 1024, sizeBytes: 4 * 1024 * 1024},
		boot:       partitionExtent{offsetBytes: 5 * 1024 * 1024, sizeBytes: 4 * 1024 * 1024},
		root:       partitionExtent{offsetBytes: 9 * 1024 * 1024, sizeBytes: rootPartSize},
		efiVolID:   "1234ABCD",
		bootVolID:  "ABCD1234",
		rootFsUUID: "11111111-1111-4111-8111-111111111111",
		luksUUID:   "22222222-2222-4222-8222-222222222222",
	}

	if err := im.packImagePartitions(); err != nil {
		t.Fatalf("packImagePartitions: %v", err)
	}
	if !sawShrink {
		t.Fatal("expected mkfs.btrfs --shrink for encrypted root")
	}
	if !sawCrypt {
		t.Fatal("expected cryptsetup reencrypt invocation")
	}
	wantLuksSize := int64(16*1024*1024) + luksReduceBytes
	if cryptContainerSize != wantLuksSize {
		t.Errorf("expected compact LUKS container size %d, got %d", wantLuksSize, cryptContainerSize)
	}
	if plainImgSize != 16*1024*1024 {
		t.Errorf("expected shrunk plain btrfs image size %d, got %d", 16*1024*1024, plainImgSize)
	}
	if cryptContainerSize >= rootPartSize {
		t.Errorf("expected compact LUKS container %d to be smaller than partition %d", cryptContainerSize, rootPartSize)
	}
	// Verify encrypted prefix landed at offset 0 of p3 and tail stayed zero.
	f, err := os.Open(imgPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	head := make([]byte, 4)
	if _, err := f.ReadAt(head, im.imageLayout.root.offsetBytes); err != nil {
		t.Fatal(err)
	}
	if string(head) != "LUKS" {
		t.Errorf("expected LUKS header bytes at p3 start, got %q", head)
	}
	tail := make([]byte, 16)
	if _, err := f.ReadAt(tail, im.imageLayout.root.offsetBytes+wantLuksSize); err != nil {
		t.Fatal(err)
	}
	for i, b := range tail {
		if b != 0 {
			t.Fatalf("expected sparse zero tail byte at %d, got 0x%02x", i, b)
		}
	}
}

func TestCompactLuksContainerSize(t *testing.T) {
	tmp := t.TempDir()
	maxLuks := int64(64*1024*1024 - 4096)

	makeFile := func(name string, size int64) string {
		p := filepath.Join(tmp, name)
		if err := createSparseFile(p, size); err != nil {
			t.Fatal(err)
		}
		return p
	}

	cases := []struct {
		name    string
		plain   string
		max     int64
		want    int64
		wantErr bool
	}{
		{name: "exact_4k", plain: makeFile("exact", 16*1024*1024), max: maxLuks, want: 16*1024*1024 + luksReduceBytes},
		{name: "rounds_up_4k", plain: makeFile("unaligned", 16*1024*1024+1), max: maxLuks, want: 16*1024*1024 + luksAlignBytes + luksReduceBytes},
		{name: "empty", plain: makeFile("empty", 0), max: maxLuks, wantErr: true},
		{name: "exact_fit", plain: makeFile("fit", maxLuks-luksReduceBytes), max: maxLuks, want: maxLuks},
		{name: "exceeds_max", plain: makeFile("big", maxLuks-luksReduceBytes+1), max: maxLuks, wantErr: true},
		{name: "invalid_max_unaligned", plain: makeFile("ok", 4096), max: maxLuks + 512, wantErr: true},
		{name: "invalid_max_too_small", plain: makeFile("ok2", 4096), max: luksReduceBytes, wantErr: true},
		{name: "missing_file", plain: filepath.Join(tmp, "does-not-exist"), max: maxLuks, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := compactLuksContainerSize(tc.plain, tc.max)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %d", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Errorf("compactLuksContainerSize = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestAlignedLuksContainerSize(t *testing.T) {
	cases := []struct {
		name    string
		in      int64
		want    int64
		wantErr bool
	}{
		{name: "zero", in: 0, wantErr: true},
		{name: "negative", in: -4096, wantErr: true},
		{name: "equal_reduce", in: luksReduceBytes, wantErr: true},
		{name: "rounds_down_to_reduce", in: luksReduceBytes + 512, wantErr: true},
		{name: "min_valid", in: luksReduceBytes + luksAlignBytes, want: luksReduceBytes + luksAlignBytes},
		{name: "unaligned_64m", in: 64*1024*1024 - 512, want: 64*1024*1024 - 4096},
		{name: "aligned_64m", in: 64 * 1024 * 1024, want: 64 * 1024 * 1024},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := alignedLuksContainerSize(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error for input %d, got %d", tc.in, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error for input %d: %v", tc.in, err)
			}
			if got != tc.want {
				t.Errorf("alignedLuksContainerSize(%d) = %d, want %d", tc.in, got, tc.want)
			}
		})
	}
}

func TestEncryptPartitionRootlessRejectsUnalignedSize(t *testing.T) {
	tmp := t.TempDir()
	plainPath := filepath.Join(tmp, "plain.img")
	luksPath := filepath.Join(tmp, "luks.img")
	if err := createSparseFile(plainPath, 4*1024*1024); err != nil {
		t.Fatal(err)
	}
	fsenc := &filesystems.MockFsenc{
		EncryptionEnabled_: true,
		EncryptionKey_:     "SecretPass",
	}
	im, err := NewImager(baseImageConfig(), &ostree.MockOstree{}, fsenc, &NewImagerOptions{Mode: ModeCreateImageFile})
	if err != nil {
		t.Fatalf("NewImager: %v", err)
	}
	err = im.encryptPartitionRootless(plainPath, luksPath, 64*1024*1024-512, "22222222-2222-4222-8222-222222222222")
	if err == nil {
		t.Fatal("expected error for unaligned totalSize")
	}
	if !strings.Contains(err.Error(), "multiple of 4096") {
		t.Errorf("expected alignment error, got: %v", err)
	}
}

func TestMoveDirContents_ExactNameCollisionError(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "efi")
	dst := filepath.Join(tmp, "EFI")
	for _, d := range []string{filepath.Join(src, "BOOT"), filepath.Join(dst, "BOOT")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(src, "BOOT", "same.efi"), []byte("src"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, "BOOT", "same.efi"), []byte("dst"), 0o644); err != nil {
		t.Fatal(err)
	}

	err := moveDirContents(src, dst)
	if err == nil {
		t.Fatal("expected collision error for exact-name file conflict")
	}
	// Original destination file must remain untouched.
	got, rErr := os.ReadFile(filepath.Join(dst, "BOOT", "same.efi"))
	if rErr != nil || string(got) != "dst" {
		t.Errorf("dst file overwritten: got=%q err=%v", got, rErr)
	}
}

func TestPackBtrfsPartition_ChmodsRootDirTo0755(t *testing.T) {
	tmp := t.TempDir()
	srcDir := filepath.Join(tmp, "rootfs")
	if err := os.Mkdir(srcDir, 0o700); err != nil {
		t.Fatal(err)
	}
	mockRun := runner.NewMockRunner()
	im := newTestImagerWithRunner(baseImageConfig(), &ostree.MockOstree{}, mockRun)
	partImg := filepath.Join(tmp, "root.img")
	if err := im.packBtrfsPartition(partImg, srcDir, "MRTEST", "11111111-1111-4111-8111-111111111111", 4*1024*1024, "", false); err != nil {
		t.Fatalf("packBtrfsPartition: %v", err)
	}
	fi, err := os.Stat(srcDir)
	if err != nil {
		t.Fatal(err)
	}
	if mode := fi.Mode().Perm(); mode != 0o755 {
		t.Errorf("srcDir mode = %o, want 0755", mode)
	}
}

func TestWriteSparsePartition_RejectsExceedingDstSize(t *testing.T) {
	tmp := t.TempDir()
	src := filepath.Join(tmp, "src.img")
	dst := filepath.Join(tmp, "dst.img")
	if err := createSparseFile(src, 8192); err != nil {
		t.Fatal(err)
	}
	if err := createSparseFile(dst, 12288); err != nil {
		t.Fatal(err)
	}
	err := writeSparsePartition(dst, 8192, src, 8192)
	if err == nil || !strings.Contains(err.Error(), "exceeds disk image size") {
		t.Fatalf("expected dst bounds error, got: %v", err)
	}
}

func TestPackImagePartitions_RefusesAfterCleanup(t *testing.T) {
	im := newTestImager(baseImageConfig(), &ostree.MockOstree{})
	im.Cleanup()
	err := im.packImagePartitions()
	if err == nil || !strings.Contains(err.Error(), "cleanup already ran") {
		t.Fatalf("expected cleanup refusal error, got: %v", err)
	}
}

func TestPackImagePartitions_UnencryptedRootShrinks(t *testing.T) {
	tmp := t.TempDir()
	mountDir := filepath.Join(tmp, "mounts")
	stageRoot := filepath.Join(mountDir, "stage")
	efiDir := filepath.Join(stageRoot, "efi")
	bootDir := filepath.Join(stageRoot, "boot")
	for _, d := range []string{efiDir, bootDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	imgPath := filepath.Join(tmp, "disk.img")
	if err := createSparseFile(imgPath, 80*1024*1024); err != nil {
		t.Fatal(err)
	}

	var sawShrink, sawCompress, sawCrypt bool
	cfg := baseImageConfig()
	cfg.Items["Imager.MountDir"] = []string{mountDir}
	cfg.Items["Imager.BootFilesystemType"] = []string{"vfat"}
	im, err := NewImager(cfg, &ostree.MockOstree{}, &filesystems.MockFsenc{EncryptionEnabled_: false}, &NewImagerOptions{Mode: ModeCreateImageFile})
	if err != nil {
		t.Fatalf("NewImager: %v", err)
	}
	im.runner = func(cmd *runner.Cmd) error {
		switch cmd.Name {
		case "mkfs.btrfs":
			for i, arg := range cmd.Args {
				if arg == "--shrink" {
					sawShrink = true
				}
				if arg == "--compress" && i+1 < len(cmd.Args) && cmd.Args[i+1] == "zstd:6" {
					sawCompress = true
				}
			}
			partPath := cmd.Args[len(cmd.Args)-1]
			return os.Truncate(partPath, 16*1024*1024)
		case "cryptsetup":
			sawCrypt = true
		}
		return nil
	}
	im.SetRef("matrixos/amd64/dev/gnome")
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
	}

	if err := im.packImagePartitions(); err != nil {
		t.Fatalf("packImagePartitions: %v", err)
	}
	if !sawShrink || !sawCompress {
		t.Fatalf("expected mkfs.btrfs --compress zstd:6 --shrink (got shrink=%v compress=%v)", sawShrink, sawCompress)
	}
	if sawCrypt {
		t.Fatal("unexpected cryptsetup invocation for unencrypted root")
	}
}
