package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"matrixos/vector/lib/config"
	"matrixos/vector/lib/filesystems"
)

const (
	efiPartitionTypeGUID = "c12a7328-f81f-11d2-ba4b-00a0c93ec93b"
	maxSerialLineBytes   = 64 * 1024
	bootCacheDirName     = "boot-cache"
	bootCacheMetaSuffix  = ".meta.json"
	bootCacheTempPrefix  = ".unpack-"
	bootCacheKeyHexLen   = 16
)

type bootCacheMeta struct {
	SrcPath          string `json:"srcPath"`
	SrcSize          int64  `json:"srcSize"`
	SrcMtimeUnixNano int64  `json:"srcMtimeUnixNano"`
	ImgSize          int64  `json:"imgSize"`
}

// BootableDisk describes a non-OS USB or EFI whole disk eligible for read-only snapshot boot.
type BootableDisk struct {
	Path      string   `json:"path"`
	Name      string   `json:"name"`
	Vendor    string   `json:"vendor"`
	Model     string   `json:"model"`
	SizeBytes int64    `json:"sizeBytes"`
	SizeHuman string   `json:"sizeHuman"`
	IsUSB     bool     `json:"isUSB"`
	HasEFI    bool     `json:"hasEFI"`
	Readable  bool     `json:"readable"`
	Mounted   []string `json:"mounted"`
}

// TestVMOptions configures a QEMU/OVMF test boot of a built image or non-OS USB/EFI drive.
type TestVMOptions struct {
	ImagePath        string `json:"imagePath"`
	MemoryGiB        int    `json:"memoryGiB"`
	CPUs             int    `json:"cpus"`
	DisplayMode      string `json:"displayMode"`            // graphical, gtk, sdl, spice, vnc, serial
	GPUModel         string `json:"gpuModel,omitempty"`     // "" / virtio-vga, virtio-vga-gl, std, qxl
	NetworkMode      string `json:"networkMode,omitempty"`  // "" / user, none, bridge
	BridgeName       string `json:"bridgeName,omitempty"`   // default "virbr0" when networkMode == "bridge"
	AudioBackend     string `json:"audioBackend,omitempty"` // "" / none, pipewire, pa, alsa, spice
	SharedDir        string `json:"sharedDir,omitempty"`    // optional host dir mounted via virtio-9p tag "hostshare"
	USBTablet        bool   `json:"usbTablet,omitempty"`    // adds -device qemu-xhci -device usb-tablet when non-serial
	EnableTPM        bool   `json:"enableTPM,omitempty"`    // spawns swtpm TPM 2.0 emulator
	UseKVM           bool   `json:"useKVM"`
	SSHPort          int    `json:"sshPort"`                 // 0 disables forwarding
	CacheDir         string `json:"cacheDir,omitempty"`      // disk-backed temp dir for compressed unpacking
	PersistWrites    bool   `json:"persistWrites,omitempty"` // false = RAM -snapshot (preserves hash)
	tpmSocketPath    string
	bridgeHelperPath string
}

var bridgeNameRe = regexp.MustCompile(`^[a-zA-Z0-9._-]{1,15}$`)

func normalizeTestVMOptions(opts TestVMOptions) TestVMOptions {
	if opts.GPUModel == "" {
		opts.GPUModel = "virtio-vga"
	}
	if opts.NetworkMode == "" {
		opts.NetworkMode = "user"
	}
	if opts.NetworkMode == "bridge" && strings.TrimSpace(opts.BridgeName) == "" {
		opts.BridgeName = "virbr0"
	} else {
		opts.BridgeName = strings.TrimSpace(opts.BridgeName)
	}
	if opts.AudioBackend == "" {
		opts.AudioBackend = "none"
	}
	opts.SharedDir = strings.TrimSpace(opts.SharedDir)
	return opts
}

// TestVMResult reports the outcome of a test VM session.
type TestVMResult struct {
	Success       bool   `json:"success"`
	ImagePath     string `json:"imagePath"`
	Duration      string `json:"duration"`
	PersistWrites bool   `json:"persistWrites"`
	Error         string `json:"error,omitempty"`
}

func parseUeventKV(path string) map[string]string {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	out := make(map[string]string)
	for _, line := range strings.Split(string(data), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			out[k] = v
		}
	}
	return out
}

func hasEFIPartition(devDir, diskName, udevDataDir string) bool {
	entries, err := os.ReadDir(devDir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() || !isDiskOrPartition("/dev/"+e.Name(), diskName) {
			continue
		}
		kv := parseUeventKV(filepath.Join(devDir, e.Name(), "uevent"))
		if kv == nil {
			continue
		}
		if udevDataDir != "" && kv["MAJOR"] != "" && kv["MINOR"] != "" {
			udevPath := filepath.Join(udevDataDir, "b"+kv["MAJOR"]+":"+kv["MINOR"])
			if data, err := os.ReadFile(udevPath); err == nil {
				lower := strings.ToLower(string(data))
				if strings.Contains(lower, "e:id_part_entry_type="+efiPartitionTypeGUID) {
					return true
				}
			}
		}
		partName := strings.ToLower(kv["PARTNAME"])
		if strings.Contains(partName, "efi") || strings.Contains(partName, "esp") {
			return true
		}
	}
	return false
}

// listBootableDisksFrom returns non-OS whole disks that are USB or contain an EFI partition.
func listBootableDisksFrom(sysBlockDir, mountsPath, udevDataDir string) ([]BootableDisk, error) {
	entries, err := os.ReadDir(sysBlockDir)
	if err != nil {
		return nil, err
	}
	var disks []BootableDisk
	for _, e := range entries {
		name := e.Name()
		if isIgnoredBlockName(name) {
			continue
		}
		devDir := filepath.Join(sysBlockDir, name)
		sectors, err := strconv.ParseInt(readTrimmedFile(filepath.Join(devDir, "size")), 10, 64)
		if err != nil || sectors <= 0 {
			continue
		}
		if hasBlockHolders(devDir, name) {
			continue
		}
		mounted, protected, err := parseMountsForDisk(mountsPath, name)
		if err != nil {
			return nil, err
		}
		if protected {
			continue
		}
		resolved, _ := filepath.EvalSymlinks(devDir)
		isUSB := strings.Contains(resolved, "/usb")
		hasEFI := hasEFIPartition(devDir, name, udevDataDir)
		if !isUSB && !hasEFI {
			continue
		}
		devPath := "/dev/" + name
		readable := false
		if f, err := os.OpenFile(devPath, os.O_RDONLY, 0); err == nil {
			_ = f.Close()
			readable = true
		}
		sizeBytes := sectors * 512
		disks = append(disks, BootableDisk{
			Path:      devPath,
			Name:      name,
			Vendor:    readTrimmedFile(filepath.Join(devDir, "device", "vendor")),
			Model:     readTrimmedFile(filepath.Join(devDir, "device", "model")),
			SizeBytes: sizeBytes,
			SizeHuman: formatBytesHuman(sizeBytes),
			IsUSB:     isUSB,
			HasEFI:    hasEFI,
			Readable:  readable,
			Mounted:   mounted,
		})
	}
	sort.Slice(disks, func(i, j int) bool { return disks[i].Path < disks[j].Path })
	return disks, nil
}

// ListBootableDisks lists non-OS USB and EFI whole disks eligible for snapshot booting.
func ListBootableDisks() ([]BootableDisk, error) {
	return listBootableDisksFrom("/sys/block", "/proc/self/mountinfo", "/run/udev/data")
}

// ListBootableImages lists .qcow2, .img, and supported compressed raw images in dir, newest first.
func ListBootableImages(dir string) []ArtifactInfo {
	return listImagesByExt(dir, bootableImageExts)
}

func validateBootableDisk(opts TestVMOptions, sysBlockDir, mountsPath, udevDataDir string) (string, error) {
	if opts.PersistWrites {
		return "", errors.New("physical drives can only be booted in read-only RAM snapshot mode")
	}
	disks, err := listBootableDisksFrom(sysBlockDir, mountsPath, udevDataDir)
	if err != nil {
		return "", fmt.Errorf("failed to enumerate bootable disks: %w", err)
	}
	found := false
	for _, d := range disks {
		if d.Path == opts.ImagePath {
			found = true
			break
		}
	}
	if !found {
		return "", fmt.Errorf("target %s is not a non-OS USB or EFI whole disk", opts.ImagePath)
	}
	st, err := os.Stat(opts.ImagePath)
	if err != nil || st.Mode()&os.ModeDevice == 0 || st.Mode()&os.ModeCharDevice != 0 {
		return "", fmt.Errorf("block device not found: %s", opts.ImagePath)
	}
	f, err := os.OpenFile(opts.ImagePath, os.O_RDONLY, 0)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			user := os.Getenv("USER")
			if user == "" {
				user = "$USER"
			}
			return "", fmt.Errorf("cannot read %s (permission denied). Grant read access with: sudo setfacl -m u:%s:r %s", opts.ImagePath, user, opts.ImagePath)
		}
		return "", fmt.Errorf("failed to open %s: %w", opts.ImagePath, err)
	}
	_ = f.Close()
	return "raw", nil
}

func validateDisplayMode(mode string) error {
	switch mode {
	case "serial", "graphical", "gtk", "sdl", "spice", "vnc":
		return nil
	default:
		return fmt.Errorf("invalid display mode %q (want serial|graphical|gtk|sdl|spice|vnc)", mode)
	}
}

func validateGPUModel(model string) error {
	switch model {
	case "virtio-vga", "virtio-vga-gl", "std", "qxl":
		return nil
	default:
		return fmt.Errorf("invalid gpuModel %q (want virtio-vga|virtio-vga-gl|std|qxl)", model)
	}
}

func validateNetworkMode(mode, bridgeName string) error {
	switch mode {
	case "user", "none":
		return nil
	case "bridge":
		if !bridgeNameRe.MatchString(bridgeName) {
			return fmt.Errorf("invalid bridgeName %q", bridgeName)
		}
		return nil
	default:
		return fmt.Errorf("invalid networkMode %q (want user|none|bridge)", mode)
	}
}

func validateAudioBackend(backend, displayMode string) error {
	switch backend {
	case "none", "pipewire", "pa", "alsa":
		return nil
	case "spice":
		if displayMode != "spice" {
			return errors.New("SPICE audio backend requires SPICE display mode")
		}
		return nil
	default:
		return fmt.Errorf("invalid audioBackend %q (want none|pipewire|pa|alsa|spice)", backend)
	}
}

func validateSSHPort(port int) error {
	if port != 0 && (port < 1024 || port > 65535) {
		return fmt.Errorf("sshPort must be 0 or between 1024 and 65535 (got %d)", port)
	}
	return nil
}

// ValidateTestVMOptions checks image/drive target and VM options before booting.
func ValidateTestVMOptions(opts TestVMOptions) (string, error) {
	if opts.ImagePath == "" {
		return "", errors.New("missing image path")
	}
	var format string
	if wholeDiskRe.MatchString(opts.ImagePath) {
		var err error
		format, err = validateBootableDisk(opts, "/sys/block", "/proc/self/mountinfo", "/run/udev/data")
		if err != nil {
			return "", err
		}
	} else {
		switch {
		case strings.HasSuffix(opts.ImagePath, ".qcow2"):
			format = "qcow2"
		case isRawOrCompressedImage(opts.ImagePath):
			format = "raw"
		default:
			return "", fmt.Errorf("unsupported image format %q (expected %s, or a non-OS USB/EFI /dev/<disk>)", filepath.Base(opts.ImagePath), strings.Join(bootableImageExts, ", "))
		}
		st, err := os.Stat(opts.ImagePath)
		if err != nil || !st.Mode().IsRegular() {
			return "", fmt.Errorf("image file not found or not a regular file: %s", opts.ImagePath)
		}
		if opts.PersistWrites && isCompressedRawImage(opts.ImagePath) {
			return "", errors.New("compressed images cannot persist writes; enable snapshot mode or decompress first")
		}
	}
	opts = normalizeTestVMOptions(opts)
	if err := validateDisplayMode(opts.DisplayMode); err != nil {
		return "", err
	}
	if err := validateGPUModel(opts.GPUModel); err != nil {
		return "", err
	}
	if err := validateNetworkMode(opts.NetworkMode, opts.BridgeName); err != nil {
		return "", err
	}
	if err := validateAudioBackend(opts.AudioBackend, opts.DisplayMode); err != nil {
		return "", err
	}
	if opts.SharedDir != "" {
		if hasControlChars(opts.SharedDir) {
			return "", errors.New("sharedDir contains forbidden control character")
		}
		_, exists, err := validateSafeHostDir(opts.SharedDir)
		if err != nil {
			return "", fmt.Errorf("invalid sharedDir: %w", err)
		}
		if !exists {
			return "", fmt.Errorf("sharedDir does not exist: %s", opts.SharedDir)
		}
	}
	if opts.EnableTPM {
		if _, err := hostLookPath("swtpm"); err != nil {
			return "", errors.New("software TPM 2.0 requires swtpm installed on the host")
		}
	}
	if err := validateVMResources(opts.MemoryGiB, opts.CPUs); err != nil {
		return "", err
	}
	if err := validateSSHPort(opts.SSHPort); err != nil {
		return "", err
	}
	return format, nil
}

func startSwtpm(ctx context.Context, swtpmBin, tpmDir, sockPath string) (*exec.Cmd, <-chan error, error) {
	if strings.Contains(tpmDir, ",") || strings.Contains(sockPath, ",") {
		return nil, nil, errors.New("swtpm state/socket path must not contain commas")
	}
	if err := os.MkdirAll(tpmDir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("failed to create swtpm state dir: %w", err)
	}
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, swtpmBin,
		"socket",
		"--tpm2",
		"--tpmstate", "dir="+tpmDir,
		"--ctrl", "type=unixio,path="+sockPath,
	)
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return nil, nil, fmt.Errorf("failed to start swtpm: %w", err)
	}
	waitCh := make(chan error, 1)
	go func() {
		waitCh <- cmd.Wait()
	}()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, err := os.Stat(sockPath); err == nil {
			return cmd, waitCh, nil
		}
		select {
		case err := <-waitCh:
			msg := strings.TrimSpace(stderr.String())
			if len(msg) > 512 {
				msg = msg[:512] + "..."
			}
			if err == nil {
				return cmd, waitCh, errors.New("swtpm exited before creating control socket")
			}
			if msg != "" {
				return cmd, waitCh, fmt.Errorf("swtpm exited early: %w: %s", err, msg)
			}
			return cmd, waitCh, fmt.Errorf("swtpm exited early: %w", err)
		case <-deadline.C:
			return cmd, waitCh, errors.New("timed out waiting for swtpm control socket")
		case <-tick.C:
		}
	}
}

// BuildTestVMQemuArgs constructs non-destructive (-snapshot) UEFI QEMU arguments.
func BuildTestVMQemuArgs(opts TestVMOptions, format, ovmfCode, ovmfVarsCopy string) ([]string, error) {
	for _, req := range [][2]string{
		{"imagePath", opts.ImagePath},
		{"format", format},
		{"ovmfCode", ovmfCode},
		{"ovmfVarsCopy", ovmfVarsCopy},
	} {
		if req[1] == "" {
			return nil, fmt.Errorf("missing required test VM option %s", req[0])
		}
	}

	opts = normalizeTestVMOptions(opts)
	absImage := opts.ImagePath
	if abs, err := filepath.Abs(opts.ImagePath); err == nil {
		absImage = abs
	}
	args := []string{
		"-machine", "q35",
		"-m", fmt.Sprintf("%dG", opts.MemoryGiB),
		"-smp", strconv.Itoa(opts.CPUs),
		"-drive", "if=pflash,format=raw,readonly=on,file=" + escapeQemuOpt(ovmfCode),
		"-drive", "if=pflash,format=raw,file=" + escapeQemuOpt(ovmfVarsCopy),
		"-drive", fmt.Sprintf("file=%s,format=%s,if=virtio", escapeQemuOpt(absImage), format),
	}
	switch opts.NetworkMode {
	case "user":
		netdev := "user,id=net0"
		if opts.SSHPort > 0 {
			netdev += fmt.Sprintf(",hostfwd=tcp:127.0.0.1:%d-:22", opts.SSHPort)
		}
		args = append(args, "-netdev", netdev, "-device", "virtio-net-pci,netdev=net0")
	case "none":
		args = append(args, "-nic", "none")
	case "bridge":
		netdev := fmt.Sprintf("bridge,id=net0,br=%s", escapeQemuOpt(opts.BridgeName))
		if opts.bridgeHelperPath != "" {
			netdev += ",helper=" + escapeQemuOpt(opts.bridgeHelperPath)
		}
		args = append(args, "-netdev", netdev, "-device", "virtio-net-pci,netdev=net0")
	default:
		return nil, fmt.Errorf("unsupported network mode %q", opts.NetworkMode)
	}
	if !opts.PersistWrites {
		args = append(args, "-snapshot")
	}
	if opts.UseKVM {
		args = append([]string{"-accel", "kvm", "-cpu", "host"}, args...)
	} else {
		args = append([]string{"-accel", "tcg", "-cpu", "max"}, args...)
	}
	gpuDev := "virtio-vga"
	switch opts.GPUModel {
	case "virtio-vga":
		gpuDev = "virtio-vga"
	case "virtio-vga-gl":
		gpuDev = "virtio-vga-gl"
	case "std":
		gpuDev = "VGA"
	case "qxl":
		gpuDev = "qxl-vga"
	default:
		return nil, fmt.Errorf("unsupported gpu model %q", opts.GPUModel)
	}
	virgl := gpuDev == "virtio-vga-gl"
	glSuffix := ""
	if virgl {
		glSuffix = ",gl=on"
	}
	switch opts.DisplayMode {
	case "serial":
		args = append(args, "-nographic")
	case "graphical":
		args = append(args, "-device", gpuDev, "-display", "default"+glSuffix, "-serial", "stdio")
	case "gtk":
		args = append(args, "-device", gpuDev, "-display", "gtk"+glSuffix, "-serial", "stdio")
	case "sdl":
		args = append(args, "-device", gpuDev, "-display", "sdl"+glSuffix, "-serial", "stdio")
	case "spice":
		disp := "none"
		if virgl {
			disp = "egl-headless"
		}
		args = append(args, "-device", gpuDev, "-spice", "port=5930,addr=127.0.0.1,disable-ticketing=on", "-display", disp, "-serial", "stdio")
	case "vnc":
		if virgl {
			args = append(args, "-device", gpuDev, "-display", "egl-headless", "-vnc", "127.0.0.1:0", "-serial", "stdio")
		} else {
			args = append(args, "-device", gpuDev, "-display", "vnc=127.0.0.1:0", "-serial", "stdio")
		}
	default:
		return nil, fmt.Errorf("unsupported display mode %q", opts.DisplayMode)
	}
	if opts.USBTablet && opts.DisplayMode != "serial" {
		args = append(args, "-device", "qemu-xhci", "-device", "usb-tablet")
	}
	if opts.AudioBackend != "none" {
		args = append(args,
			"-audiodev", opts.AudioBackend+",id=snd0",
			"-device", "ich9-intel-hda",
			"-device", "hda-duplex,audiodev=snd0",
		)
	}
	if opts.SharedDir != "" {
		absShare := opts.SharedDir
		if abs, err := filepath.Abs(opts.SharedDir); err == nil {
			absShare = abs
		}
		args = append9pShare(args, "fs_share", "hostshare", absShare, false, supportsUserXattr(absShare))
	}
	if opts.tpmSocketPath != "" {
		args = append(args,
			"-chardev", "socket,id=chrtpm,path="+escapeQemuOpt(opts.tpmSocketPath),
			"-tpmdev", "emulator,id=tpm0,chardev=chrtpm",
			"-device", "tpm-crb,tpmdev=tpm0",
		)
	}
	return args, nil
}

var sparseZeroBuf [64 * 1024]byte

// writeSparseToFile writes r to an already-open file f, punching holes for
// all-zero 64 KiB chunks and preserving trailing zeros via Truncate.
func writeSparseToFile(ctx context.Context, r io.Reader, f *os.File, onProgress func(total, onDisk int64)) (totalBytes, onDiskBytes int64, err error) {
	buf := make([]byte, len(sparseZeroBuf))
	var pendingHole int64
	lastReport := time.Now()
	for {
		if err := ctx.Err(); err != nil {
			return totalBytes, onDiskBytes, err
		}
		n, rerr := r.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if bytes.Equal(chunk, sparseZeroBuf[:n]) {
				pendingHole += int64(n)
			} else {
				if pendingHole > 0 {
					if _, err := f.Seek(pendingHole, io.SeekCurrent); err != nil {
						return totalBytes, onDiskBytes, err
					}
					pendingHole = 0
				}
				if _, err := f.Write(chunk); err != nil {
					return totalBytes, onDiskBytes, err
				}
				onDiskBytes += int64(n)
			}
			totalBytes += int64(n)
			if onProgress != nil && time.Since(lastReport) >= time.Second {
				onProgress(totalBytes, onDiskBytes)
				lastReport = time.Now()
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return totalBytes, onDiskBytes, rerr
		}
	}
	if pendingHole > 0 {
		if err := f.Truncate(totalBytes); err != nil {
			return totalBytes, onDiskBytes, err
		}
	}
	return totalBytes, onDiskBytes, nil
}

func decompressImageToFile(ctx context.Context, srcPath string, dstFile *os.File, emit func(string)) (int64, error) {
	start := time.Now()
	base := filepath.Base(srcPath)
	decCtx, decCancel := context.WithCancel(ctx)
	defer decCancel()

	stream, waitSrc, err := openImageStream(decCtx, srcPath)
	if err != nil {
		return 0, err
	}
	emit(fmt.Sprintf("[testvm] Decompressing %s -> %s (sparse) ...", base, dstFile.Name()))
	total, onDisk, copyErr := writeSparseToFile(decCtx, stream, dstFile, func(total, onDisk int64) {
		emit(fmt.Sprintf("[testvm] Decompressing %s: %s unpacked (%s on disk) ...", base, formatBytesHuman(total), formatBytesHuman(onDisk)))
	})
	if copyErr != nil {
		decCancel()
		_ = stream.Close()
		_ = waitSrc()
		return 0, copyErr
	}
	srcErr := waitSrc()
	_ = stream.Close()
	if srcErr != nil {
		return 0, fmt.Errorf("image decompression failed: %w", srcErr)
	}
	if total == 0 {
		return 0, errors.New("decompressed image is empty")
	}
	emit(fmt.Sprintf("[testvm] Decompressed %s: %s logical (%s on disk) in %s", base, formatBytesHuman(total), formatBytesHuman(onDisk), time.Since(start).Round(time.Second)))
	return total, nil
}

func decompressImageToSparseFile(ctx context.Context, srcPath, dstPath string, emit func(string)) error {
	f, err := os.OpenFile(dstPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := decompressImageToFile(ctx, srcPath, f, emit); err != nil {
		_ = f.Close()
		_ = os.Remove(dstPath)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(dstPath)
		return err
	}
	return nil
}

func bootCacheKey(absSrc string) string {
	sum := sha256.Sum256([]byte(absSrc))
	return hex.EncodeToString(sum[:bootCacheKeyHexLen/2])
}

func tryLoadBootCache(bootCacheDir, key, absSrc string, srcStat os.FileInfo) (imgPath string, imgSize, onDisk int64, ok bool) {
	data, found := readCacheFile(bootCacheDir, key+bootCacheMetaSuffix)
	if !found {
		return "", 0, 0, false
	}
	var meta bootCacheMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return "", 0, 0, false
	}
	if meta.SrcPath != absSrc || meta.SrcSize != srcStat.Size() || meta.SrcMtimeUnixNano != srcStat.ModTime().UnixNano() || meta.ImgSize <= 0 {
		return "", 0, 0, false
	}
	imgPath = filepath.Join(bootCacheDir, key+".img")
	st, err := os.Lstat(imgPath)
	if err != nil || !st.Mode().IsRegular() || st.Size() != meta.ImgSize {
		return "", 0, 0, false
	}
	return imgPath, st.Size(), fileAllocatedBytes(st), true
}

func prepareBootImage(ctx context.Context, imagePath, tmpDir, cacheDir string, emit func(string)) (string, error) {
	if !isCompressedRawImage(imagePath) {
		return imagePath, nil
	}
	if strings.TrimSpace(cacheDir) == "" {
		dst := filepath.Join(tmpDir, "image.img")
		if err := decompressImageToSparseFile(ctx, imagePath, dst, emit); err != nil {
			return "", err
		}
		return dst, nil
	}
	cleanCache, exists, err := validateSafeHostDir(cacheDir)
	if err != nil {
		return "", err
	}
	if !exists {
		if err := os.MkdirAll(cleanCache, 0o755); err != nil {
			return "", err
		}
	}
	bootCacheDir, bcExists, err := validateSafeHostDir(filepath.Join(cleanCache, bootCacheDirName))
	if err != nil {
		return "", err
	}
	if !bcExists {
		if err := os.MkdirAll(bootCacheDir, 0o755); err != nil {
			return "", err
		}
	}

	absSrc, err := filepath.Abs(imagePath)
	if err != nil {
		return "", err
	}
	srcStat, err := os.Stat(absSrc)
	if err != nil {
		return "", err
	}
	key := bootCacheKey(absSrc)
	if imgPath, imgSize, onDisk, ok := tryLoadBootCache(bootCacheDir, key, absSrc, srcStat); ok {
		emit(fmt.Sprintf("[testvm] Reusing cached decompressed image for %s (%s logical, %s on disk) — source unchanged.", filepath.Base(absSrc), formatBytesHuman(imgSize), formatBytesHuman(onDisk)))
		return imgPath, nil
	}

	imgPath := filepath.Join(bootCacheDir, key+".img")
	if info, err := os.Lstat(imgPath); err == nil && !info.Mode().IsRegular() {
		return "", fmt.Errorf("refusing non-regular boot cache image path: %s", imgPath)
	}
	metaPath := filepath.Join(bootCacheDir, key+bootCacheMetaSuffix)
	if info, err := os.Lstat(metaPath); err == nil && !info.Mode().IsRegular() {
		return "", fmt.Errorf("refusing non-regular boot cache metadata path: %s", metaPath)
	}
	tmpF, err := os.CreateTemp(bootCacheDir, bootCacheTempPrefix+"*.img")
	if err != nil {
		return "", err
	}
	tmpName := tmpF.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpName)
		}
	}()
	total, err := decompressImageToFile(ctx, absSrc, tmpF, emit)
	if err != nil {
		_ = tmpF.Close()
		return "", err
	}
	if err := tmpF.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmpName, imgPath); err != nil {
		return "", err
	}
	cleanupTmp = false

	meta := bootCacheMeta{
		SrcPath:          absSrc,
		SrcSize:          srcStat.Size(),
		SrcMtimeUnixNano: srcStat.ModTime().UnixNano(),
		ImgSize:          total,
	}
	if err := writeJSONCacheFile(bootCacheDir, key+bootCacheMetaSuffix, meta); err != nil {
		removeCacheFile(bootCacheDir, key+bootCacheMetaSuffix)
		emit(fmt.Sprintf("[testvm] WARNING: failed to save boot cache metadata: %v", err))
	}
	return imgPath, nil
}

func createTestVMTempDir(cacheDir string) (string, error) {
	if trimmed := strings.TrimSpace(cacheDir); trimmed != "" {
		tmpBase := filepath.Join(trimmed, "testvm-tmp")
		if err := os.MkdirAll(tmpBase, 0o755); err != nil {
			return "", fmt.Errorf("failed to create test VM temp dir: %w", err)
		}
		return os.MkdirTemp(tmpBase, "matrixos-testvm-*")
	}
	return os.MkdirTemp("", "matrixos-testvm-*")
}

// streamSerialOutput drains r continuously, emitting complete lines on \n
// and flushing partial prompt lines (such as "matrixos login: ") after idleFlush.
func streamSerialOutput(r io.Reader, idleFlush time.Duration, emit func(string)) {
	type readChunk struct {
		data []byte
		err  error
	}
	chunks := make(chan readChunk)
	go func() {
		defer close(chunks)
		buf := make([]byte, 4096)
		for {
			n, err := r.Read(buf)
			if n > 0 {
				cp := make([]byte, n)
				copy(cp, buf[:n])
				chunks <- readChunk{data: cp}
			}
			if err != nil {
				chunks <- readChunk{err: err}
				return
			}
		}
	}()

	var lineBuf strings.Builder
	var timer *time.Timer
	var timerCh <-chan time.Time
	stopTimer := func() {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timerCh = nil
		}
	}
	flushPartial := func() {
		if lineBuf.Len() > 0 {
			emit(strings.TrimSuffix(lineBuf.String(), "\r"))
			lineBuf.Reset()
		}
	}

	defer stopTimer()
	for {
		select {
		case ch, ok := <-chunks:
			if !ok {
				flushPartial()
				return
			}
			if len(ch.data) > 0 {
				for _, b := range ch.data {
					if b == '\n' {
						flushPartial()
						continue
					}
					lineBuf.WriteByte(b)
					if lineBuf.Len() >= maxSerialLineBytes {
						flushPartial()
					}
				}
				if lineBuf.Len() > 0 {
					stopTimer()
					if timer == nil {
						timer = time.NewTimer(idleFlush)
					} else {
						timer.Reset(idleFlush)
					}
					timerCh = timer.C
				} else {
					stopTimer()
				}
			}
			if ch.err != nil {
				flushPartial()
				return
			}
		case <-timerCh:
			timerCh = nil
			flushPartial()
		}
	}
}

// TestVMRunner manages a single non-destructive QEMU/OVMF test boot.
type TestVMRunner struct {
	mu      sync.Mutex
	stdinMu sync.Mutex
	running bool
	cancel  context.CancelFunc
	stdin   io.WriteCloser
	assets  AssetPaths
}

// NewTestVMRunner constructs a TestVMRunner using resolved AppImage assets.
func NewTestVMRunner(assets AssetPaths) *TestVMRunner {
	return &TestVMRunner{assets: assets}
}

func (t *TestVMRunner) tryStart(ctx context.Context) (context.Context, context.CancelFunc, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.running {
		return nil, nil, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithCancel(ctx)
	t.running, t.cancel = true, cancel
	return runCtx, cancel, true
}

func (t *TestVMRunner) finish(cancel context.CancelFunc) {
	cancel()
	t.mu.Lock()
	stdin := t.stdin
	t.stdin = nil
	t.running, t.cancel = false, nil
	t.mu.Unlock()
	if stdin != nil {
		_ = stdin.Close()
	}
}

// SendInput writes raw bytes to the running serial-mode VM's stdin.
func (t *TestVMRunner) SendInput(data string) error {
	t.stdinMu.Lock()
	defer t.stdinMu.Unlock()
	t.mu.Lock()
	stdin := t.stdin
	t.mu.Unlock()
	if stdin == nil {
		return errors.New("serial console input is only available when a serial VM is running")
	}
	if data == "" {
		return nil
	}
	_, err := io.WriteString(stdin, data)
	return err
}

// IsRunning reports whether a test VM session is active.
func (t *TestVMRunner) IsRunning() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.running
}

// Stop terminates the running test VM, if any.
func (t *TestVMRunner) Stop() {
	t.mu.Lock()
	cancel := t.cancel
	t.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (t *TestVMRunner) runWithCtx(runCtx context.Context, opts TestVMOptions, emit func(string)) TestVMResult {
	start := time.Now()
	res := TestVMResult{ImagePath: opts.ImagePath, PersistWrites: opts.PersistWrites}
	log := func(line string) {
		if emit != nil {
			emit(line)
		}
	}

	format, err := ValidateTestVMOptions(opts)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	if !filesystems.FileExists(t.assets.OVMFCode) || !filesystems.FileExists(t.assets.OVMFVars) {
		res.Error = "bundled OVMF firmware missing in " + filepath.Dir(t.assets.OVMFCode)
		return res
	}
	opts = normalizeTestVMOptions(opts)
	qemuBin := strings.TrimSpace(t.assets.QemuBin)
	if qemuBin == "" {
		res.Error = formatMissingToolMessage("qemu-system-x86_64", detectHostDistro())
		return res
	}
	pf := PreflightCheck(t.assets)
	useKVM := opts.UseKVM && pf.KVMAvailable

	tmpDir, err := createTestVMTempDir(opts.CacheDir)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	defer os.RemoveAll(tmpDir)
	varsCopy := filepath.Join(tmpDir, "OVMF_VARS.fd")
	if err := filesystems.CopyFile(t.assets.OVMFVars, varsCopy); err != nil {
		res.Error = fmt.Sprintf("failed to copy OVMF_VARS.fd: %v", err)
		return res
	}
	// CopyFile preserves source mode (0444 inside AppImage SquashFS); ensure
	// the temp copy is writable for QEMU pflash EFI NVRAM updates.
	if err := os.Chmod(varsCopy, 0o600); err != nil {
		res.Error = fmt.Sprintf("failed to make OVMF_VARS.fd writable: %v", err)
		return res
	}

	bootPath, err := prepareBootImage(runCtx, opts.ImagePath, tmpDir, opts.CacheDir, log)
	if err != nil {
		res.Duration = time.Since(start).Round(time.Second).String()
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			res.Error = "test VM timed out during decompression"
		} else if runCtx.Err() != nil {
			res.Success = true
			log("[testvm] Boot cancelled during decompression.")
		} else {
			res.Error = fmt.Sprintf("failed to prepare image: %v", err)
		}
		return res
	}

	bootOpts := opts
	bootOpts.ImagePath = bootPath
	bootOpts.UseKVM = useKVM
	if bootOpts.NetworkMode == "bridge" {
		bootOpts.bridgeHelperPath = pf.BridgeHelperPath
		if bootOpts.bridgeHelperPath == "" {
			log("[testvm] WARNING: qemu-bridge-helper not found; configure /etc/qemu/bridge.conf and ensure qemu-bridge-helper is installed.")
		}
	}
	if bootOpts.EnableTPM {
		tpmCtx, tpmCancel := context.WithCancel(runCtx)
		defer tpmCancel()
		// Keep socket path short (AF_UNIX sun_path <= 107 bytes) regardless of CacheDir length.
		tpmRoot, err := os.MkdirTemp("", "mtx-tpm-*")
		if err != nil {
			res.Error = fmt.Sprintf("failed to create swtpm temp dir: %v", err)
			return res
		}
		defer os.RemoveAll(tpmRoot)
		tpmDir := filepath.Join(tpmRoot, "state")
		tpmSock := filepath.Join(tpmRoot, "swtpm.sock")
		swtpmCmd, swtpmWait, err := startSwtpm(tpmCtx, pf.SwtpmPath, tpmDir, tpmSock)
		if swtpmCmd != nil {
			defer func() {
				tpmCancel()
				<-swtpmWait
			}()
		}
		if err != nil {
			res.Error = err.Error()
			return res
		}
		bootOpts.tpmSocketPath = tpmSock
	}
	args, err := BuildTestVMQemuArgs(bootOpts, format, t.assets.OVMFCode, varsCopy)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	cmd := exec.CommandContext(runCtx, qemuBin, args...)
	snapshotDesc := "off(persistent)"
	if !opts.PersistWrites {
		ramDir, snapCleanup := filesystems.QemuSnapshotTmpDir(1<<30, "")
		defer snapCleanup()
		if ramDir != "" {
			cmd.Env = append(config.FilterEnvKey(os.Environ(), "TMPDIR"), "TMPDIR="+ramDir)
			snapshotDesc = fmt.Sprintf("ram(%s)", ramDir)
		} else {
			snapshotDesc = "default"
		}
	}
	log(fmt.Sprintf("[testvm] Booting %s (format=%s, display=%s, gpu=%s, net=%s, audio=%s, kvm=%t, snapshot=%s)", filepath.Base(opts.ImagePath), format, opts.DisplayMode, opts.GPUModel, opts.NetworkMode, opts.AudioBackend, useKVM, snapshotDesc))
	if opts.DisplayMode == "vnc" {
		log("[testvm] VNC listening on 127.0.0.1:5900 (display :0)")
	}
	if opts.DisplayMode == "spice" {
		log("[testvm] SPICE listening on spice://127.0.0.1:5930")
	}
	if opts.NetworkMode == "user" && opts.SSHPort > 0 {
		log(fmt.Sprintf("[testvm] SSH forwarded: ssh -p %d root@127.0.0.1", opts.SSHPort))
	}
	if opts.SharedDir != "" {
		log("[testvm] Shared folder attached (mount inside guest: mount -t 9p -o trans=virtio,version=9p2000.L hostshare /mnt)")
	}
	if opts.EnableTPM {
		log("[testvm] Software TPM 2.0 (swtpm) enabled.")
	}

	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second

	var stdinPipe io.WriteCloser
	if opts.DisplayMode == "serial" {
		sp, pipeErr := cmd.StdinPipe()
		if pipeErr != nil {
			log(fmt.Sprintf("[testvm] WARNING: serial console stdin unavailable: %v", pipeErr))
		} else {
			stdinPipe = sp
		}
	}

	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		if stdinPipe != nil {
			_ = stdinPipe.Close()
		}
		_ = pw.Close()
		_ = pr.Close()
		res.Error = fmt.Sprintf("failed to launch QEMU: %v", err)
		return res
	}
	if stdinPipe != nil {
		t.mu.Lock()
		t.stdin = stdinPipe
		t.mu.Unlock()
		defer func() {
			t.mu.Lock()
			if t.stdin == stdinPipe {
				t.stdin = nil
			}
			t.mu.Unlock()
			_ = stdinPipe.Close()
		}()
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer pr.Close()
		streamSerialOutput(pr, 200*time.Millisecond, log)
	}()
	waitErr := cmd.Wait()
	_ = pw.Close()
	<-done
	res.Duration = time.Since(start).Round(time.Second).String()

	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		res.Error = "test VM timed out"
		return res
	}
	if runCtx.Err() != nil {
		log("[testvm] VM stopped.")
		res.Success = true
		return res
	}
	if waitErr != nil {
		res.Error = fmt.Sprintf("QEMU exited with error: %v", waitErr)
		return res
	}
	res.Success = true
	return res
}

// Run launches QEMU in RAM -snapshot (default) or persistent mode and streams output via emit.
func (t *TestVMRunner) Run(ctx context.Context, opts TestVMOptions, emit func(string)) TestVMResult {
	runCtx, cancel, ok := t.tryStart(ctx)
	if !ok {
		return TestVMResult{ImagePath: opts.ImagePath, PersistWrites: opts.PersistWrites, Error: "a test VM is already running"}
	}
	defer t.finish(cancel)
	return t.runWithCtx(runCtx, opts, emit)
}
