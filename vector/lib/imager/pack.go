package imager

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"matrixos/vector/lib/config"
	"matrixos/vector/lib/filesystems"
	"matrixos/vector/lib/runner"
)

// luksReduceBytes reserves 32 MiB at the end of an encrypted root partition for
// the LUKS2 header created by `cryptsetup reencrypt --reduce-device-size 32M`.
const luksReduceBytes int64 = 32 * 1024 * 1024

// luksAlignBytes is the 4 KiB I/O alignment required by `cryptsetup reencrypt`
// on regular files so it does not extend the container image past the GPT
// partition size when the partition has an odd number of 512-byte sectors.
const luksAlignBytes int64 = 4096

// alignedLuksContainerSize rounds partSize down to luksAlignBytes and
// verifies enough room remains beyond luksReduceBytes for the payload.
func alignedLuksContainerSize(partSize int64) (int64, error) {
	if partSize <= 0 {
		return 0, fmt.Errorf("root partition too small for LUKS2 header (%d bytes)", partSize)
	}
	aligned := (partSize / luksAlignBytes) * luksAlignBytes
	if aligned <= luksReduceBytes {
		return 0, fmt.Errorf("root partition too small for LUKS2 header (%d bytes, aligned %d bytes)", partSize, aligned)
	}
	return aligned, nil
}

// compactLuksContainerSize sizes a LUKS2 container to fit the shrunk btrfs
// image at plainPath plus luksReduceBytes, rounded up to luksAlignBytes, and
// verifies it fits within maxLuksSize so the remaining partition tail stays sparse.
func compactLuksContainerSize(plainPath string, maxLuksSize int64) (int64, error) {
	if maxLuksSize <= luksReduceBytes || maxLuksSize%luksAlignBytes != 0 {
		return 0, fmt.Errorf("invalid max LUKS2 container size (%d bytes)", maxLuksSize)
	}
	info, err := os.Stat(plainPath)
	if err != nil {
		return 0, fmt.Errorf("failed to stat shrunk root btrfs image %s: %w", plainPath, err)
	}
	plainSize := info.Size()
	if plainSize <= 0 {
		return 0, fmt.Errorf("shrunk root btrfs image %s is empty (%d bytes)", plainPath, plainSize)
	}
	if plainSize > math.MaxInt64-(luksAlignBytes-1) {
		return 0, fmt.Errorf("shrunk root btrfs image too large (%d bytes)", plainSize)
	}
	alignedPlain := ((plainSize + luksAlignBytes - 1) / luksAlignBytes) * luksAlignBytes
	if alignedPlain > math.MaxInt64-luksReduceBytes {
		return 0, fmt.Errorf("LUKS2 container size overflows int64 for plain image (%d bytes)", plainSize)
	}
	luksSize := alignedPlain + luksReduceBytes
	if luksSize > maxLuksSize {
		return 0, fmt.Errorf("shrunk root btrfs image (%d bytes, LUKS2 container %d bytes) exceeds partition capacity (%d bytes)", plainSize, luksSize, maxLuksSize)
	}
	return luksSize, nil
}

const sparseCopyBufSize = 1 << 20 // 1 MiB

// partitionExtent describes the byte offset and size of a GPT partition inside
// a raw disk image file.
type partitionExtent struct {
	offsetBytes int64
	sizeBytes   int64
}

// imagePartitionLayout holds pre-generated GPT partition geometry and
// filesystem/LUKS UUIDs for userspace (loop-free, mount-free) image assembly.
type imagePartitionLayout struct {
	efi  partitionExtent
	boot partitionExtent
	root partitionExtent

	efiPartUUID  string
	bootPartUUID string
	rootPartUUID string

	efiFsUUID  string
	efiVolID   string
	bootFsUUID string
	bootVolID  string
	rootFsUUID string
	luksUUID   string
}

// newUUIDv4 generates an RFC 4122 version 4 UUID using crypto/rand.
func newUUIDv4() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("failed to generate UUID: %w", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// newFatVolumeID generates a 32-bit FAT32 volume ID for mkfs.vfat -i
// (8 uppercase hex digits) and its blkid/UUID form (XXXX-XXXX).
func newFatVolumeID() (volID, fsUUID string, err error) {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", "", fmt.Errorf("failed to generate FAT volume ID: %w", err)
	}
	volID = strings.ToUpper(hex.EncodeToString(b[:]))
	fsUUID = volID[:4] + "-" + volID[4:]
	return volID, fsUUID, nil
}

type sfdiskJSON struct {
	PartitionTable struct {
		SectorSize int64 `json:"sectorsize"`
		Partitions []struct {
			Start int64 `json:"start"`
			Size  int64 `json:"size"`
		} `json:"partitions"`
	} `json:"partitiontable"`
}

// parseSfdiskLayout parses `sfdisk -J` output for a 3-partition GPT image and
// validates sector size, positive sizes, and non-overlapping ascending offsets.
func parseSfdiskLayout(data []byte) (efi, boot, root partitionExtent, err error) {
	var parsed sfdiskJSON
	if err := json.Unmarshal(data, &parsed); err != nil {
		return efi, boot, root, fmt.Errorf("failed to parse sfdisk JSON: %w", err)
	}
	ss := parsed.PartitionTable.SectorSize
	if ss <= 0 {
		return efi, boot, root, fmt.Errorf("invalid sfdisk sector size: %d", ss)
	}
	parts := parsed.PartitionTable.Partitions
	if len(parts) != 3 {
		return efi, boot, root, fmt.Errorf("expected 3 partitions from sfdisk, got %d", len(parts))
	}

	var extents [3]partitionExtent
	var prevEnd int64
	for i, p := range parts {
		if p.Start <= 0 || p.Size <= 0 {
			return efi, boot, root, fmt.Errorf("partition %d has invalid start=%d size=%d", i+1, p.Start, p.Size)
		}
		if p.Start > math.MaxInt64/ss || p.Size > math.MaxInt64/ss {
			return efi, boot, root, fmt.Errorf("partition %d extent overflows int64", i+1)
		}
		offset := p.Start * ss
		size := p.Size * ss
		if size > math.MaxInt64-offset {
			return efi, boot, root, fmt.Errorf("partition %d end overflows int64", i+1)
		}
		if i > 0 && offset < prevEnd {
			return efi, boot, root, fmt.Errorf("partition %d overlaps previous partition (%d < %d)", i+1, offset, prevEnd)
		}
		extents[i] = partitionExtent{offsetBytes: offset, sizeBytes: size}
		prevEnd = offset + size
	}
	return extents[0], extents[1], extents[2], nil
}

func (im *Imager) generatePartitionLayout(bootFsType string) (*imagePartitionLayout, error) {
	var err error
	l := &imagePartitionLayout{}

	if l.efiPartUUID, err = newUUIDv4(); err != nil {
		return nil, err
	}
	if l.bootPartUUID, err = newUUIDv4(); err != nil {
		return nil, err
	}
	if l.rootPartUUID, err = newUUIDv4(); err != nil {
		return nil, err
	}
	if l.rootFsUUID, err = newUUIDv4(); err != nil {
		return nil, err
	}
	if l.efiVolID, l.efiFsUUID, err = newFatVolumeID(); err != nil {
		return nil, err
	}
	switch bootFsType {
	case "vfat":
		if l.bootVolID, l.bootFsUUID, err = newFatVolumeID(); err != nil {
			return nil, err
		}
	case "btrfs":
		if l.bootFsUUID, err = newUUIDv4(); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unsupported boot filesystem type %q: must be btrfs or vfat", bootFsType)
	}
	if im.encrypted {
		if l.luksUUID, err = newUUIDv4(); err != nil {
			return nil, err
		}
	}
	return l, nil
}

// partitionImageFile partitions im.imagePath directly with sgdisk using
// pre-generated UUIDs/PARTUUIDs and parses exact byte extents via sfdisk -J.
func (im *Imager) partitionImageFile(efiSize, bootSize, imageSize string) (*imagePartitionLayout, error) {
	if im.imagePath == "" {
		return nil, errors.New("missing imagePath parameter")
	}
	for _, kv := range [][2]string{
		{"efiSize", efiSize},
		{"bootSize", bootSize},
		{"imageSize", imageSize},
	} {
		if kv[1] == "" {
			return nil, fmt.Errorf("missing %s parameter", kv[0])
		}
	}

	espPartType, err := im.EspPartitionType()
	if err != nil {
		return nil, err
	}
	bootPartType, err := im.BootPartitionType()
	if err != nil {
		return nil, err
	}
	rootPartType, err := im.RootPartitionType()
	if err != nil {
		return nil, err
	}
	bootFsType, err := im.BootFilesystemType()
	if err != nil {
		return nil, fmt.Errorf("failed to get boot filesystem type: %w", err)
	}

	layout, err := im.generatePartitionLayout(bootFsType)
	if err != nil {
		return nil, err
	}

	im.Print("Partitioning %s (userspace):\n", im.imagePath)
	im.Print(" --> p1 (EFI: %s, PARTUUID=%s)\n", efiSize, layout.efiPartUUID)
	im.Print(" --> p2 (BOOT: %s, PARTUUID=%s)\n", bootSize, layout.bootPartUUID)
	im.Print(" --> p3 (ROOT: Remainder of %s, PARTUUID=%s, autogrow)\n", imageSize, layout.rootPartUUID)

	sgdiskSteps := [][]string{
		{"-n", "1:0:+" + efiSize, "-t", "1:" + espPartType, "-u", "1:" + layout.efiPartUUID, im.imagePath},
		{"-n", "2:0:+" + bootSize, "-t", "2:" + bootPartType, "-u", "2:" + layout.bootPartUUID, im.imagePath},
		{"-n", "3:0:-10M", "-t", "3:" + rootPartType, "-u", "3:" + layout.rootPartUUID, im.imagePath},
		{"-A", "3:set:59", im.imagePath},
	}
	err = im.runTrackedDeviceOp("partition image file", func() error {
		for _, args := range sgdiskSteps {
			if err := im.runCmd("sgdisk", args...); err != nil {
				return fmt.Errorf("sgdisk failed (%v): %w", args, err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	outRunner := im.outputRunner
	if outRunner == nil {
		outRunner = runner.Output
	}
	out, err := outRunner(&runner.Cmd{
		Name: "sfdisk",
		Args: []string{"-J", im.imagePath},
	})
	if err != nil {
		return nil, fmt.Errorf("sfdisk -J failed on %s: %w", im.imagePath, err)
	}
	layout.efi, layout.boot, layout.root, err = parseSfdiskLayout(out)
	if err != nil {
		return nil, err
	}
	return layout, nil
}

// UUID/PARTUUID accessors prefer pre-generated layout values in userspace
// image-file mode and fall back to blkid/sysfs lookups in block-device mode.
func (im *Imager) efiFsUUID() (string, error) {
	if im.imageLayout != nil {
		return im.imageLayout.efiFsUUID, nil
	}
	return filesystems.DeviceUUID(im.efiDevice)
}

func (im *Imager) bootFsUUID() (string, error) {
	if im.imageLayout != nil {
		return im.imageLayout.bootFsUUID, nil
	}
	return filesystems.DeviceUUID(im.bootDevice)
}

func (im *Imager) realRootFsUUID() (string, error) {
	if im.imageLayout != nil {
		if im.encrypted {
			return im.imageLayout.luksUUID, nil
		}
		return im.imageLayout.rootFsUUID, nil
	}
	rootDevice := im.rootDevice
	if im.encrypted {
		if im.realRootDevice == "" {
			return "", errors.New("missing realRootDevice for encrypted image")
		}
		rootDevice = im.realRootDevice
	}
	return filesystems.DeviceUUID(rootDevice)
}

func (im *Imager) efiPartUUID() (string, error) {
	if im.imageLayout != nil {
		return im.imageLayout.efiPartUUID, nil
	}
	return filesystems.DevicePartUUID(im.efiDevice)
}

func (im *Imager) bootPartUUID() (string, error) {
	if im.imageLayout != nil {
		return im.imageLayout.bootPartUUID, nil
	}
	return filesystems.DevicePartUUID(im.bootDevice)
}

// mergeCaseInsensitiveDir recursively merges sibling directories whose names
// collide case-insensitively (e.g. efi/BOOT and EFI/systemd -> EFI/{BOOT,systemd}).
// It returns an error if two non-directory entries collide case-insensitively.
func mergeCaseInsensitiveDir(root string) error {
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	// Process deterministically so uppercase canonical names (e.g. EFI) win.
	slices.SortFunc(entries, func(a, b os.DirEntry) int {
		if a.Name() < b.Name() {
			return -1
		}
		if a.Name() > b.Name() {
			return 1
		}
		return 0
	})

	seen := make(map[string]os.DirEntry, len(entries))
	for _, entry := range entries {
		key := strings.ToLower(entry.Name())
		prev, exists := seen[key]
		if !exists {
			seen[key] = entry
			continue
		}
		if !prev.IsDir() || !entry.IsDir() {
			return fmt.Errorf("case-insensitive filename collision in %s: %q vs %q", root, prev.Name(), entry.Name())
		}
		dst := filepath.Join(root, prev.Name())
		src := filepath.Join(root, entry.Name())
		if err := moveDirContents(src, dst); err != nil {
			return err
		}
		if err := os.Remove(src); err != nil {
			return fmt.Errorf("failed to remove merged directory %s: %w", src, err)
		}
	}

	// Recurse into surviving directories.
	entries, err = os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			if err := mergeCaseInsensitiveDir(filepath.Join(root, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func moveDirContents(srcDir, dstDir string) error {
	children, err := os.ReadDir(srcDir)
	if err != nil {
		return err
	}
	for _, child := range children {
		srcPath := filepath.Join(srcDir, child.Name())
		dstPath := filepath.Join(dstDir, child.Name())
		if dstInfo, dErr := os.Lstat(dstPath); dErr == nil {
			srcInfo, sErr := os.Lstat(srcPath)
			if sErr == nil && srcInfo.IsDir() && dstInfo.IsDir() {
				if err := moveDirContents(srcPath, dstPath); err != nil {
					return err
				}
				if err := os.Remove(srcPath); err != nil {
					return err
				}
				continue
			}
			return fmt.Errorf("case-insensitive filename collision merging %s into %s", srcPath, dstPath)
		} else if !errors.Is(dErr, os.ErrNotExist) {
			return fmt.Errorf("failed to stat %s: %w", dstPath, dErr)
		}
		if err := os.Rename(srcPath, dstPath); err != nil {
			return fmt.Errorf("failed to merge %s into %s: %w", srcPath, dstPath, err)
		}
	}
	return nil
}

// normalizeOstreeBootForVfat converts OSTree's /boot symlinks into plain
// directories so mcopy can populate a FAT32 boot partition without losing them.
func normalizeOstreeBootForVfat(bootDir string) error {
	if err := filesystems.CheckDirIsRoot(bootDir); err != nil {
		return err
	}
	cleanBoot := filepath.Clean(bootDir)

	loaderPath := filepath.Join(cleanBoot, "loader")
	if fi, err := os.Lstat(loaderPath); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(loaderPath)
		if err != nil {
			return fmt.Errorf("failed to read symlink %s: %w", loaderPath, err)
		}
		if filepath.IsAbs(target) {
			return fmt.Errorf("refusing absolute symlink target %q for %s", target, loaderPath)
		}
		resolved := filepath.Clean(filepath.Join(cleanBoot, target))
		rel, err := filepath.Rel(cleanBoot, resolved)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("symlink %s target %q escapes boot directory %s", loaderPath, target, cleanBoot)
		}
		if err := os.Remove(loaderPath); err != nil {
			return fmt.Errorf("failed to remove symlink %s: %w", loaderPath, err)
		}
		if err := os.Rename(resolved, loaderPath); err != nil {
			return fmt.Errorf("failed to promote %s to %s: %w", resolved, loaderPath, err)
		}
	}

	bootLink := filepath.Join(cleanBoot, "boot")
	if fi, err := os.Lstat(bootLink); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(bootLink)
		if err != nil {
			return fmt.Errorf("failed to read symlink %s: %w", bootLink, err)
		}
		if target != "." {
			return fmt.Errorf("unexpected target %q for symlink %s (expected \".\")", target, bootLink)
		}
		if err := os.Remove(bootLink); err != nil {
			return fmt.Errorf("failed to remove symlink %s: %w", bootLink, err)
		}
	}

	return filepath.WalkDir(cleanBoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("unexpected symlink in vfat boot dir: %s", path)
		}
		return nil
	})
}

func (im *Imager) populateVfatImage(partImg, srcDir string) error {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return fmt.Errorf("failed to read vfat source dir %s: %w", srcDir, err)
	}
	if len(entries) == 0 {
		return nil
	}
	args := []string{"-i", partImg, "-s", "-p", "-Q"}
	for _, e := range entries {
		args = append(args, filepath.Join(srcDir, e.Name()))
	}
	args = append(args, "::/")

	env := append(config.FilterEnvKey(os.Environ(), "MTOOLS_SKIP_CHECK"), "MTOOLS_SKIP_CHECK=1")
	return im.runner(&runner.Cmd{
		Name:   "mcopy",
		Args:   args,
		Env:    env,
		Stdout: im.Stdout(),
		Stderr: im.Stderr(),
	})
}

func createSparseFile(path string, sizeBytes int64) error {
	if sizeBytes < 0 {
		return fmt.Errorf("negative file size %d for %s", sizeBytes, path)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err := f.Truncate(sizeBytes); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return err
	}
	return f.Close()
}

// writeSparsePartition copies srcPath into dstPath starting at byte offset,
// skipping sparse holes via SEEK_DATA/SEEK_HOLE when supported.
func writeSparsePartition(dstPath string, offset int64, srcPath string, maxSize int64) error {
	if offset < 0 {
		return fmt.Errorf("negative partition offset: %d", offset)
	}
	src, err := os.Open(srcPath)
	if err != nil {
		return fmt.Errorf("failed to open partition image %s: %w", srcPath, err)
	}
	defer src.Close()

	srcInfo, err := src.Stat()
	if err != nil {
		return fmt.Errorf("failed to stat partition image %s: %w", srcPath, err)
	}
	srcSize := srcInfo.Size()
	if maxSize >= 0 && srcSize > maxSize {
		return fmt.Errorf("partition image %s (%d bytes) exceeds partition size (%d bytes)", srcPath, srcSize, maxSize)
	}

	dst, err := os.OpenFile(dstPath, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("failed to open disk image %s: %w", dstPath, err)
	}
	defer dst.Close()

	dstInfo, err := dst.Stat()
	if err != nil {
		return fmt.Errorf("failed to stat disk image %s: %w", dstPath, err)
	}
	if srcSize > math.MaxInt64-offset || offset+srcSize > dstInfo.Size() {
		return fmt.Errorf("partition image %s (%d bytes at offset %d) exceeds disk image size (%d bytes)", srcPath, srcSize, offset, dstInfo.Size())
	}

	if err := copySparseExtents(dst, offset, src, srcSize); err != nil {
		return fmt.Errorf("failed to splice %s into %s at offset %d: %w", srcPath, dstPath, offset, err)
	}
	return dst.Sync()
}

func copySparseExtents(dst *os.File, dstOffset int64, src *os.File, srcSize int64) error {
	buf := make([]byte, sparseCopyBufSize)
	var pos int64
	for pos < srcSize {
		dataStart, err := unix.Seek(int(src.Fd()), pos, unix.SEEK_DATA)
		if err != nil {
			if errors.Is(err, syscall.ENXIO) {
				return nil // remaining range is a trailing hole
			}
			if pos == 0 && (errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.EOPNOTSUPP)) {
				return copyRangeFull(dst, dstOffset, src, 0, srcSize, buf)
			}
			return err
		}
		if dataStart >= srcSize {
			return nil
		}
		holeStart, err := unix.Seek(int(src.Fd()), dataStart, unix.SEEK_HOLE)
		if err != nil {
			if !errors.Is(err, syscall.ENXIO) && !errors.Is(err, syscall.EINVAL) && !errors.Is(err, syscall.EOPNOTSUPP) {
				return err
			}
			holeStart = srcSize
		}
		if holeStart <= dataStart || holeStart > srcSize {
			holeStart = srcSize
		}
		if err := copyRangeFull(dst, dstOffset+dataStart, src, dataStart, holeStart-dataStart, buf); err != nil {
			return err
		}
		pos = holeStart
	}
	return nil
}

func copyRangeFull(dst *os.File, dstOffset int64, src *os.File, srcOffset, length int64, buf []byte) error {
	var copied int64
	for copied < length {
		toRead := int64(len(buf))
		if rem := length - copied; rem < toRead {
			toRead = rem
		}
		n, err := src.ReadAt(buf[:toRead], srcOffset+copied)
		if n > 0 {
			if _, werr := dst.WriteAt(buf[:n], dstOffset+copied); werr != nil {
				return werr
			}
			copied += int64(n)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				if copied < length {
					return io.ErrUnexpectedEOF
				}
				break
			}
			return err
		}
	}
	return nil
}

func (im *Imager) encryptPartitionRootless(plainPath, luksPath string, totalSize int64, luksUUID string) error {
	if totalSize <= luksReduceBytes {
		return fmt.Errorf("encrypted root partition size (%d) must exceed %d bytes", totalSize, luksReduceBytes)
	}
	if totalSize%luksAlignBytes != 0 {
		return fmt.Errorf("encrypted root partition size (%d) must be a multiple of %d bytes", totalSize, luksAlignBytes)
	}
	if err := createSparseFile(luksPath, totalSize); err != nil {
		return fmt.Errorf("failed to create LUKS container image %s: %w", luksPath, err)
	}
	if err := writeSparsePartition(luksPath, 0, plainPath, totalSize-luksReduceBytes); err != nil {
		_ = os.Remove(luksPath)
		return err
	}
	_ = os.Remove(plainPath)

	encKey, err := im.fsenc.EncryptionKey()
	if err != nil {
		return fmt.Errorf("failed to retrieve encryption key: %w", err)
	}
	if encKey == "" {
		return errors.New("Imager.EncryptionKey is empty")
	}

	var stdin io.Reader
	keyFileArg := "-"
	if info, err := os.Stat(encKey); err == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("encryption key path %s is not a regular file", encKey)
		}
		keyFileArg = encKey
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("failed to stat encryption key path %s: %w", encKey, err)
	} else {
		stdin = strings.NewReader(encKey)
	}

	im.Print("Encrypting root partition offline with LUKS2 (UUID=%s) ...\n", luksUUID)
	return im.runner(&runner.Cmd{
		Name: "cryptsetup",
		Args: []string{
			"reencrypt",
			"--encrypt",
			"--type", "luks2",
			"--cipher", "aes-xts-plain64",
			"--key-size", "512",
			"--uuid", luksUUID,
			"--reduce-device-size", "32M",
			"--disable-locks",
			"--batch-mode",
			"--key-file=" + keyFileArg,
			luksPath,
		},
		Stdin:  stdin,
		Stdout: im.Stdout(),
		Stderr: im.Stderr(),
	})
}

func (im *Imager) packVfatPartition(partImg, srcDir, label, volID string, ext partitionExtent) error {
	if err := mergeCaseInsensitiveDir(srcDir); err != nil {
		return err
	}
	if err := createSparseFile(partImg, ext.sizeBytes); err != nil {
		return fmt.Errorf("failed to create vfat image %s: %w", partImg, err)
	}
	if err := im.runCmd("mkfs.vfat", "-F", "32", "-n", label, "-i", volID, partImg); err != nil {
		return fmt.Errorf("mkfs.vfat failed for %s: %w", partImg, err)
	}
	if err := im.populateVfatImage(partImg, srcDir); err != nil {
		return fmt.Errorf("mcopy failed for %s: %w", partImg, err)
	}
	return writeSparsePartition(im.imagePath, ext.offsetBytes, partImg, ext.sizeBytes)
}

func (im *Imager) packBtrfsPartition(partImg, srcDir, label, fsUUID string, sizeBytes int64, compress string, shrink bool) error {
	// Ensure root btrfs inode inherits 0755 instead of os.MkdirTemp's 0700.
	if err := os.Chmod(srcDir, 0o755); err != nil {
		return fmt.Errorf("failed to chmod %s to 0755: %w", srcDir, err)
	}
	if err := createSparseFile(partImg, sizeBytes); err != nil {
		return fmt.Errorf("failed to create btrfs image %s: %w", partImg, err)
	}
	args := []string{"-q", "-f", "-L", label, "-U", fsUUID}
	if compress != "" {
		args = append(args, "--compress", compress)
	}
	args = append(args, "--rootdir", srcDir)
	if shrink {
		args = append(args, "--shrink")
	}
	args = append(args, partImg)
	if err := im.runCmd("mkfs.btrfs", args...); err != nil {
		return fmt.Errorf("mkfs.btrfs --rootdir failed for %s: %w", partImg, err)
	}
	return nil
}

// detachStageSubdir moves stagePath to dstPath and recreates an empty 0755
// directory at stagePath so the packed rootfs keeps its mountpoint directory.
func detachStageSubdir(stagePath, dstPath string) error {
	if err := os.Rename(stagePath, dstPath); err != nil {
		return fmt.Errorf("failed to move %s to %s: %w", stagePath, dstPath, err)
	}
	if err := os.MkdirAll(stagePath, 0o755); err != nil {
		return fmt.Errorf("failed to recreate mountpoint %s: %w", stagePath, err)
	}
	return nil
}

// packImagePartitions packs staged efi, boot, and root directories into
// filesystem images in userspace and splices them sparsely into im.imagePath.
func (im *Imager) packImagePartitions() error {
	return im.runTrackedDeviceOp("pack image partitions", im.packImagePartitionsLocked)
}

func (im *Imager) packImagePartitionsLocked() error {
	l := im.imageLayout
	if l == nil {
		return errors.New("imageLayout is nil")
	}
	if im.imagePath == "" || im.rootfsMount == "" || im.bootfsMount == "" || im.efifsMount == "" {
		return errors.New("missing required paths for packing image partitions")
	}
	if err := filesystems.CheckDirIsRoot(im.rootfsMount); err != nil {
		return err
	}

	mountDir, err := im.MountDir()
	if err != nil {
		return err
	}
	packDir, err := filesystems.CreateTempDir(mountDir, "pack-"+refToSuffix(im.Ref()))
	if err != nil {
		return fmt.Errorf("failed to create pack temp dir: %w", err)
	}
	im.trackTmpDir(packDir)

	efiSrc := filepath.Join(packDir, "efi")
	bootSrc := filepath.Join(packDir, "boot")
	if err := detachStageSubdir(im.efifsMount, efiSrc); err != nil {
		return err
	}
	if err := detachStageSubdir(im.bootfsMount, bootSrc); err != nil {
		return err
	}

	dateLabel := im.DatedFsLabel()

	// p1: EFI (FAT32)
	efiImg := filepath.Join(packDir, "part1.img")
	im.Print("Packing EFI partition (p1, FAT32, %d bytes) ...\n", l.efi.sizeBytes)
	if err := im.packVfatPartition(efiImg, efiSrc, "ME"+dateLabel, l.efiVolID, l.efi); err != nil {
		return err
	}
	_ = os.Remove(efiImg)
	if im.cleanupActiveOrRan() {
		return errors.New("cleanup interrupted image packing after EFI partition")
	}

	// p2: BOOT (vfat or btrfs)
	bootImg := filepath.Join(packDir, "part2.img")
	bootFsType, err := im.BootFilesystemType()
	if err != nil {
		return fmt.Errorf("failed to get boot filesystem type: %w", err)
	}
	im.Print("Packing BOOT partition (p2, %s, %d bytes) ...\n", bootFsType, l.boot.sizeBytes)
	switch bootFsType {
	case "vfat":
		if err := normalizeOstreeBootForVfat(bootSrc); err != nil {
			return err
		}
		if err := im.packVfatPartition(bootImg, bootSrc, "MB"+dateLabel, l.bootVolID, l.boot); err != nil {
			return err
		}
	case "btrfs":
		if err := im.packBtrfsPartition(bootImg, bootSrc, "MB"+dateLabel, l.bootFsUUID, l.boot.sizeBytes, "", false); err != nil {
			return err
		}
		if err := writeSparsePartition(im.imagePath, l.boot.offsetBytes, bootImg, l.boot.sizeBytes); err != nil {
			return err
		}
	default:
		return fmt.Errorf("unsupported boot filesystem type %q: must be btrfs or vfat", bootFsType)
	}
	_ = os.Remove(bootImg)
	if im.cleanupActiveOrRan() {
		return errors.New("cleanup interrupted image packing after BOOT partition")
	}

	// p3: ROOT (btrfs, optional rootless LUKS2)
	rootImg := filepath.Join(packDir, "part3.img")
	if im.encrypted {
		maxLuksSize, err := alignedLuksContainerSize(l.root.sizeBytes)
		if err != nil {
			return err
		}
		plainImg := filepath.Join(packDir, "part3_plain.img")
		im.Print("Packing compact encrypted ROOT partition (p3, btrfs+LUKS2, capacity %d bytes) ...\n", maxLuksSize)
		if err := im.packBtrfsPartition(plainImg, im.rootfsMount, "MR"+dateLabel, l.rootFsUUID, maxLuksSize-luksReduceBytes, "zstd:6", true); err != nil {
			return err
		}
		luksSize, err := compactLuksContainerSize(plainImg, maxLuksSize)
		if err != nil {
			return err
		}
		im.Print("Sizing LUKS2 container to %d bytes (sparse tail: %d bytes of %d bytes)\n", luksSize, l.root.sizeBytes-luksSize, l.root.sizeBytes)
		if err := im.encryptPartitionRootless(plainImg, rootImg, luksSize, l.luksUUID); err != nil {
			return err
		}
	} else {
		im.Print("Packing ROOT partition (p3, btrfs, %d bytes) ...\n", l.root.sizeBytes)
		if err := im.packBtrfsPartition(rootImg, im.rootfsMount, "MR"+dateLabel, l.rootFsUUID, l.root.sizeBytes, "zstd:6", false); err != nil {
			return err
		}
	}
	if err := writeSparsePartition(im.imagePath, l.root.offsetBytes, rootImg, l.root.sizeBytes); err != nil {
		return err
	}
	_ = os.Remove(rootImg)
	return nil
}
