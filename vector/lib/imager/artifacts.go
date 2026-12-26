package imager

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"matrixos/vector/lib/filesystems"
	"matrixos/vector/lib/ostree"
	"matrixos/vector/lib/runner"
)

// --- Helpers ---

// buildImagePath builds the full image file path from a suffix.
func (im *Imager) buildImagePath(suffix string) (string, error) {
	outDir, err := im.ImagesDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(outDir, suffix), nil
}

// cleanAndStripRef cleans a remote prefix and removes the -full suffix from the stored ref.
func (im *Imager) cleanAndStripRef() (string, error) {
	if im.ref == "" {
		return "", errors.New("missing ref, call SetRef first")
	}
	return ostree.CleanAndStripRef(im.ostree)
}

// refToSuffix converts slashes in a ref to underscores for use in file names.
func refToSuffix(ref string) string {
	return strings.ReplaceAll(ref, "/", "_")
}

// validateImageModeForCreation checks that the image mode is set to
// ModeCreateImageFile and that the imagePath is not empty.
func (im *Imager) validateImageModeForCreation() error {
	if im.mode != ModeCreateImageFile {
		return errors.New("invalid image creation mode")
	}
	if im.imagePath == "" {
		return errors.New("missing imagePath parameter")
	}
	return nil
}

// --- Operations ---

func (im *Imager) extractSeedName(data []byte) (string, error) {
	// Extract version from SEED_NAME= line.
	var releaseVersion string
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := scanner.Text()
		if !strings.HasPrefix(line, "SEED_NAME=") {
			continue
		}

		seedName := strings.TrimPrefix(line, "SEED_NAME=")
		// Version is the part after the last '-'.
		if idx := strings.LastIndex(seedName, "-"); idx >= 0 {
			releaseVersion = strings.TrimSpace(seedName[idx+1:])
			if releaseVersion != "" {
				im.Print("Extracted release version: %s\n", releaseVersion)
			} else {
				im.PrintWarning("WARNING: SEED_NAME= has empty version after '-'\n")
			}
		} else {
			im.PrintWarning("WARNING: SEED_NAME= value has no '-' separator\n")
		}
		break

	}
	if scanner.Err() != nil {
		return releaseVersion, fmt.Errorf("failed to scan build metadata file: %w", scanner.Err())
	}
	return releaseVersion, nil
}

func (im *Imager) ExtractReleaseVersion() (string, error) {
	if im.rootfs == "" {
		return "", errors.New("rootfs not set, call SetRootfs first")
	}

	releaseVersion := time.Now().Format("20060102")
	metadataRelPath, err := im.BuildMetadataFile()
	if err != nil {
		return "", fmt.Errorf(
			"failed to determine build metadata file path: %w", err)
	}
	metadataFile := filepath.Join(im.rootfs, metadataRelPath)

	if filesystems.FileExists(metadataFile) {
		im.Print("Build metadata:\n")
		data, err := os.ReadFile(metadataFile)
		if err != nil {
			return "", fmt.Errorf(
				"failed to read build metadata file %s: %w", metadataFile, err)
		}
		im.Print("%s", string(data))

		extracted, err := im.extractSeedName(data)
		if err != nil {
			return "", fmt.Errorf(
				"failed to extract release version from build metadata: %w", err)
		}
		if extracted != "" {
			releaseVersion = extracted
		}
	} else {
		im.PrintWarning(
			"WARNING! Build metadata file not found: %s\n", metadataFile,
		)
	}

	return releaseVersion, nil
}

func (im *Imager) BuildImagePath() (string, error) {
	if im.ref == "" {
		return "", errors.New("missing ref, call SetRef first")
	}
	ref := ostree.CleanRemoteFromRef(im.ref)
	suffix := refToSuffix(ref) + ".img"
	return im.buildImagePath(suffix)
}

func (im *Imager) BuildImagePathWithReleaseVersion(releaseVersion string) (string, error) {
	if im.ref == "" {
		return "", errors.New("missing ref, call SetRef first")
	}
	if releaseVersion == "" {
		return "", errors.New("missing releaseVersion parameter")
	}
	ref := ostree.CleanRemoteFromRef(im.ref)
	suffix := refToSuffix(ref) + "-" + releaseVersion + ".img"
	return im.buildImagePath(suffix)
}

func compressorExtension(bin string) string {
	switch filepath.Base(bin) {
	case "zstd":
		return ".zst"
	case "xz":
		return ".xz"
	case "gzip":
		return ".gz"
	case "bzip2":
		return ".bz2"
	default:
		return "." + filepath.Base(bin)
	}
}

func (im *Imager) compressorParts() ([]string, error) {
	compressor, err := im.Compressor()
	if err != nil {
		return nil, fmt.Errorf("failed to get compressor: %w", err)
	}
	if compressor == "" {
		return nil, errors.New("missing compressor parameter")
	}
	parts := strings.Fields(compressor)
	if len(parts) == 0 {
		return nil, errors.New("invalid compressor parameters: empty command")
	}
	return parts, nil
}

func (im *Imager) CompressedImagePath() (string, error) {
	if err := im.validateImageModeForCreation(); err != nil {
		return "", err
	}
	parts, err := im.compressorParts()
	if err != nil {
		return "", err
	}
	return im.imagePath + compressorExtension(parts[0]), nil
}

func applyCompressorThreads(parts []string, threads int) []string {
	if threads <= 0 || len(parts) == 0 {
		return parts
	}
	base := filepath.Base(parts[0])
	if base != "zstd" && base != "xz" {
		return parts
	}
	tStr := strconv.Itoa(threads)
	out := slices.Clone(parts)
	for i := 1; i < len(out); i++ {
		if out[i] == "--" {
			break
		}
		switch out[i] {
		case "-T0":
			out[i] = "-T" + tStr
		case "--threads=0":
			out[i] = "--threads=" + tStr
		case "-T", "--threads":
			if i+1 < len(out) && out[i+1] == "0" {
				out[i+1] = tStr
				i++
			}
		}
	}
	return out
}

func (im *Imager) compressorCmdParts() ([]string, error) {
	parts, err := im.compressorParts()
	if err != nil {
		return nil, err
	}
	return applyCompressorThreads(parts, im.compressorThreads), nil
}

func (im *Imager) CompressImage() error {
	imagePathWithExt, err := im.CompressedImagePath()
	if err != nil {
		return err
	}
	parts, err := im.compressorCmdParts()
	if err != nil {
		return err
	}

	args := append(parts[1:], im.imagePath)
	cmd := &runner.Cmd{
		Name:   parts[0],
		Args:   args,
		Stdout: im.Stdout(),
		Stderr: im.Stderr(),
	}
	if err := im.runner(cmd); err != nil {
		return fmt.Errorf("compression failed: %w", err)
	}

	if !filesystems.FileExists(imagePathWithExt) {
		return fmt.Errorf("compressed image was not created at the expected path: %s", imagePathWithExt)
	}
	return nil
}

// CompressedRawImageExts returns the supported compressed raw image extensions.
func CompressedRawImageExts() []string {
	return []string{".img.zst", ".img.zstd", ".img.xz", ".img.gz", ".img.bz2"}
}

func formatSupportedRawExts(includeQcow2 bool) string {
	exts := CompressedRawImageExts()
	parts := make([]string, 0, len(exts)+2)
	if includeQcow2 {
		parts = append(parts, ".qcow2")
	}
	parts = append(parts, ".img")
	parts = append(parts, exts...)
	return strings.Join(parts, ", ")
}

// Qcow2OutputName returns the canonical .img.qcow2 basename for a raw or
// compressed raw image filename (.img, .img.zst, .img.zstd, .img.xz, .img.gz, .img.bz2).
func Qcow2OutputName(srcName string) (string, error) {
	if srcName == "" || strings.ContainsAny(srcName, `/\`) {
		return "", fmt.Errorf("invalid image filename %q", srcName)
	}
	base := srcName
	for _, ext := range CompressedRawImageExts() {
		if strings.HasSuffix(base, ext) {
			base = strings.TrimSuffix(base, strings.TrimPrefix(ext, ".img"))
			break
		}
	}
	if !strings.HasSuffix(base, ".img") || len(base) <= len(".img") {
		return "", fmt.Errorf("unsupported image format %q: expected %s", srcName, formatSupportedRawExts(false))
	}
	return base + ".qcow2", nil
}

// Qcow2ConvertArgs returns canonical qemu-img arguments to convert a raw image
// into QCOW2 format.
func Qcow2ConvertArgs(srcRaw, dstPath string, compress bool) []string {
	args := []string{"convert", "-f", "raw"}
	if compress {
		args = append(args, "-c")
	}
	return append(args, "-O", "qcow2", "-p", srcRaw, dstPath)
}

func (im *Imager) Qcow2ImagePath() (string, error) {
	if err := im.validateImageModeForCreation(); err != nil {
		return "", err
	}
	return im.imagePath + ".qcow2", nil
}

func (im *Imager) CreateQcow2Image() error {
	if err := im.validateImageModeForCreation(); err != nil {
		return err
	}
	qcow2Path, _ := im.Qcow2ImagePath()
	return im.runner(&runner.Cmd{
		Name:   "qemu-img",
		Args:   Qcow2ConvertArgs(im.imagePath, qcow2Path, true),
		Stdout: im.Stdout(),
		Stderr: im.Stderr(),
	})
}

func (im *Imager) RemoveImageFile() error {
	if err := im.validateImageModeForCreation(); err != nil {
		return err
	}

	im.Print("Removing %s ...\n", im.imagePath)
	for _, path := range []string{im.imagePath, im.imagePath + ".sha256", im.imagePath + ".asc"} {
		os.Remove(path) // Ignore errors (file may not exist).
	}
	return nil
}

func (im *Imager) ShowFinalFilesystemInfo() error {
	if im.devicePath == "" {
		return errors.New("missing devicePath, not set in NewImagerOptions")
	}
	if im.bootfsMount == "" {
		return errors.New("missing bootfsMount, call MountBootfs first")
	}
	if im.efifsMount == "" {
		return errors.New("missing efifsMount, call MountEfifs first")
	}

	im.Print("Final boot partition directory tree:\n")
	if err := filesystems.PrintDirectoryTree(im.Stdout(), im.bootfsMount); err != nil {
		im.PrintWarning("WARNING: failed to list boot directory tree: %v\n", err)
	}

	im.Print("Final EFI partition directory tree:\n")
	if err := filesystems.PrintDirectoryTree(im.Stdout(), im.efifsMount); err != nil {
		im.PrintWarning("WARNING: failed to list EFI directory tree: %v\n", err)
	}

	if im.imageLayout != nil {
		l := im.imageLayout
		im.Print("Planned partition layout on %s:\n", im.imagePath)
		im.Print("  p1 (EFI):  offset=%d size=%d UUID=%s PARTUUID=%s\n", l.efi.offsetBytes, l.efi.sizeBytes, l.efiFsUUID, l.efiPartUUID)
		im.Print("  p2 (BOOT): offset=%d size=%d UUID=%s PARTUUID=%s\n", l.boot.offsetBytes, l.boot.sizeBytes, l.bootFsUUID, l.bootPartUUID)
		if im.encrypted {
			im.Print("  p3 (ROOT): offset=%d size=%d UUID=%s LUKS_UUID=%s PARTUUID=%s\n", l.root.offsetBytes, l.root.sizeBytes, l.rootFsUUID, l.luksUUID, l.rootPartUUID)
		} else {
			im.Print("  p3 (ROOT): offset=%d size=%d UUID=%s PARTUUID=%s\n", l.root.offsetBytes, l.root.sizeBytes, l.rootFsUUID, l.rootPartUUID)
		}
	} else {
		im.Print("Block devices on %s:\n", im.devicePath)
		if err := filesystems.PrintBlockDeviceInfo(im.Stdout(), im.devicePath); err != nil {
			im.PrintWarning("WARNING: failed to get block device info: %v\n", err)
		}
	}

	im.Print("Filesystem setup complete!\n")
	return nil
}

func (im *Imager) ShowImageTestInfo(artifacts []string) error {
	if err := im.validateImageModeForCreation(); err != nil {
		return err
	}

	if len(artifacts) != 0 {
		im.Print("Generated artifacts:\n")
		for _, a := range artifacts {
			im.Print(">> %s\n", a)
		}
	}

	vmImage := im.imagePath
	flashImage := im.imagePath
	decompressCmd := ""
	for _, a := range artifacts {
		switch {
		case strings.HasSuffix(a, ".img.qcow2"):
			vmImage = a
		case strings.HasSuffix(a, ".img.zst"), strings.HasSuffix(a, ".img.zstd"):
			flashImage = a
			decompressCmd = "zstd -dc"
		case strings.HasSuffix(a, ".img.xz"):
			flashImage = a
			decompressCmd = "xz -dc"
		case strings.HasSuffix(a, ".img.gz"):
			flashImage = a
			decompressCmd = "gzip -dc"
		case strings.HasSuffix(a, ".img.bz2"):
			flashImage = a
			decompressCmd = "bzip2 -dc"
		}
	}

	im.Print("How to test:\n")
	im.Print("    # vector dev vm -image %s -memory 8G -interactive\n", vmImage)
	im.Print("To move to a USB stick:\n")
	if decompressCmd != "" {
		im.Print("    %s %s | dd of=/dev/sdX bs=4M conv=fsync status=progress\n", decompressCmd, flashImage)
	} else {
		im.Print("    dd if=%s of=/dev/sdX bs=4M conv=fsync status=progress\n", flashImage)
	}
	return nil
}
