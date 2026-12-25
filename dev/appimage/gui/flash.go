package main

import (
	"bufio"
	"bytes"
	"compress/bzip2"
	"compress/gzip"
	"context"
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
)

var (
	wholeDiskRe    = regexp.MustCompile(`^/dev/[a-zA-Z0-9]+$`)
	protectedRoots = map[string]bool{
		"/": true, "/boot": true, "/efi": true, "/etc": true,
		"/home": true, "/nix": true, "/opt": true, "/ostree": true,
		"/root": true, "/srv": true, "/sysroot": true, "/usr": true,
		"/var": true,
	}
	compressedRawExts  = []string{".img.xz", ".img.gz", ".img.bz2"}
	flashableImageExts = []string{".img.xz", ".img.gz", ".img.bz2", ".img"}
	bootableImageExts  = []string{".qcow2", ".img", ".img.xz", ".img.gz", ".img.bz2"}
)

func isCompressedRawImage(path string) bool {
	for _, ext := range compressedRawExts {
		if strings.HasSuffix(path, ext) {
			return true
		}
	}
	return false
}

func isRawOrCompressedImage(path string) bool {
	return strings.HasSuffix(path, ".img") || isCompressedRawImage(path)
}

// USBDevice describes a removable whole-disk USB drive safe to target.
type USBDevice struct {
	Path      string   `json:"path"`
	Name      string   `json:"name"`
	Vendor    string   `json:"vendor"`
	Model     string   `json:"model"`
	SizeBytes int64    `json:"sizeBytes"`
	SizeHuman string   `json:"sizeHuman"`
	Mounted   []string `json:"mounted"`
}

// FlashRequest specifies an image and target USB device to write.
type FlashRequest struct {
	ImagePath  string `json:"imagePath"`
	DevicePath string `json:"devicePath"`
	Confirmed  bool   `json:"confirmed"`
}

// FlashResult reports the outcome of a USB flash operation.
type FlashResult struct {
	Success    bool   `json:"success"`
	DevicePath string `json:"devicePath"`
	ImagePath  string `json:"imagePath"`
	Duration   string `json:"duration"`
	Error      string `json:"error,omitempty"`
}

func formatBytesHuman(bytes int64) string {
	if bytes < 1024 {
		return fmt.Sprintf("%d B", bytes)
	}
	units := []string{"KiB", "MiB", "GiB", "TiB"}
	val := float64(bytes) / 1024
	u := 0
	for val >= 1024 && u < len(units)-1 {
		val /= 1024
		u++
	}
	return fmt.Sprintf("%.1f %s", val, units[u])
}

func readTrimmedFile(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func isIgnoredBlockName(name string) bool {
	for _, p := range []string{"loop", "dm-", "zram", "sr", "md", "ram"} {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isProtectedTarget(cleanTarget string) bool {
	if protectedRoots[cleanTarget] {
		return true
	}
	for root := range protectedRoots {
		if root != "/" && strings.HasPrefix(cleanTarget, root+"/") {
			return true
		}
	}
	return false
}

func isDiskOrPartition(src, diskName string) bool {
	if diskName == "" {
		return false
	}
	prefix := "/dev/" + diskName
	if src == prefix {
		return true
	}
	if !strings.HasPrefix(src, prefix) {
		return false
	}
	rest := src[len(prefix):]
	// Disks whose names end in a digit (e.g. nvme0n1, mmcblk0) use 'p' before partition number.
	last := diskName[len(diskName)-1]
	if last >= '0' && last <= '9' {
		return len(rest) > 1 && rest[0] == 'p' && isAllDigits(rest[1:])
	}
	return isAllDigits(rest)
}

func unescapeMountField(s string) string {
	if !strings.ContainsRune(s, '\\') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			switch s[i+1 : i+4] {
			case "040":
				b.WriteByte(' ')
				i += 3
				continue
			case "011":
				b.WriteByte('\t')
				i += 3
				continue
			case "012":
				b.WriteByte('\n')
				i += 3
				continue
			case "134":
				b.WriteByte('\\')
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// hasBlockHolders reports whether a whole disk or any of its partition subdirs
// backs a device-mapper/LUKS/LVM/RAID holder.
func hasBlockHolders(devDir, diskName string) bool {
	nonEmpty := func(p string) bool {
		entries, err := os.ReadDir(p)
		return err == nil && len(entries) > 0
	}
	if nonEmpty(filepath.Join(devDir, "holders")) {
		return true
	}
	entries, err := os.ReadDir(devDir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), diskName) {
			continue
		}
		if nonEmpty(filepath.Join(devDir, e.Name(), "holders")) {
			return true
		}
	}
	return false
}

type diskMount struct {
	Device string
	Target string
}

type indexedDiskMount struct {
	diskMount
	order int
}

// parseDiskMountEntries inspects /proc/mounts and returns matching whole-disk
// and partition mounts sorted deepest-mountpoint-first (ties broken LIFO for
// overmounts). Returns an error so callers fail closed if mountsPath cannot be read.
func parseDiskMountEntries(mountsPath, diskName string) (entries []diskMount, isProtected bool, err error) {
	f, err := os.Open(mountsPath)
	if err != nil {
		return nil, false, fmt.Errorf("failed to read %s: %w", mountsPath, err)
	}
	defer f.Close()

	var found []indexedDiskMount
	scanner := bufio.NewScanner(f)
	for idx := 0; scanner.Scan(); idx++ {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 2 {
			continue
		}
		src, target := unescapeMountField(fields[0]), unescapeMountField(fields[1])
		if strings.HasPrefix(src, "/dev/") {
			if resolved, rerr := filepath.EvalSymlinks(src); rerr == nil {
				src = resolved
			}
		}
		if !isDiskOrPartition(src, diskName) {
			continue
		}
		cleanTarget := filepath.Clean(target)
		if isProtectedTarget(cleanTarget) {
			isProtected = true
		}
		found = append(found, indexedDiskMount{
			diskMount: diskMount{Device: src, Target: cleanTarget},
			order:     idx,
		})
	}
	if err := scanner.Err(); err != nil {
		return nil, false, fmt.Errorf("error scanning %s: %w", mountsPath, err)
	}
	sort.Slice(found, func(i, j int) bool {
		li, lj := len(found[i].Target), len(found[j].Target)
		if li != lj {
			return li > lj
		}
		return found[i].order > found[j].order
	})
	entries = make([]diskMount, len(found))
	for i, m := range found {
		entries[i] = m.diskMount
	}
	return entries, isProtected, nil
}

// parseMountsForDisk returns deduplicated, sorted mounted device paths for diskName.
// Returns an error so callers fail closed if mountsPath cannot be read.
func parseMountsForDisk(mountsPath, diskName string) (mounted []string, isProtected bool, err error) {
	entries, isProtected, err := parseDiskMountEntries(mountsPath, diskName)
	if err != nil {
		return nil, false, err
	}
	seen := make(map[string]bool, len(entries))
	for _, e := range entries {
		if !seen[e.Device] {
			seen[e.Device] = true
			mounted = append(mounted, e.Device)
		}
	}
	sort.Strings(mounted)
	return mounted, isProtected, nil
}

func formatDiskMounts(entries []diskMount) string {
	parts := make([]string, len(entries))
	for i, e := range entries {
		parts[i] = fmt.Sprintf("%s (%s)", e.Device, e.Target)
	}
	return strings.Join(parts, ", ")
}

// listUSBDevicesFrom filters sysBlockDir to removable whole-disk USB drives
// that do not back protected OS mount points or device-mapper/RAID holders.
func listUSBDevicesFrom(sysBlockDir, mountsPath string) ([]USBDevice, error) {
	entries, err := os.ReadDir(sysBlockDir)
	if err != nil {
		return nil, err
	}
	var devices []USBDevice
	for _, e := range entries {
		name := e.Name()
		if isIgnoredBlockName(name) {
			continue
		}
		devDir := filepath.Join(sysBlockDir, name)
		if readTrimmedFile(filepath.Join(devDir, "removable")) != "1" {
			continue
		}
		sectors, err := strconv.ParseInt(readTrimmedFile(filepath.Join(devDir, "size")), 10, 64)
		if err != nil || sectors <= 0 {
			continue
		}
		resolved, err := filepath.EvalSymlinks(devDir)
		if err != nil || !strings.Contains(resolved, "/usb") {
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
		sizeBytes := sectors * 512
		devices = append(devices, USBDevice{
			Path:      "/dev/" + name,
			Name:      name,
			Vendor:    readTrimmedFile(filepath.Join(devDir, "device", "vendor")),
			Model:     readTrimmedFile(filepath.Join(devDir, "device", "model")),
			SizeBytes: sizeBytes,
			SizeHuman: formatBytesHuman(sizeBytes),
			Mounted:   mounted,
		})
	}
	sort.Slice(devices, func(i, j int) bool { return devices[i].Path < devices[j].Path })
	return devices, nil
}

// ListUSBDevices returns removable USB whole disks safe to flash on this host.
func ListUSBDevices() ([]USBDevice, error) {
	return listUSBDevicesFrom("/sys/block", "/proc/mounts")
}

func listImagesByExt(dir string, exts []string) []ArtifactInfo {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	type item struct {
		info ArtifactInfo
		mod  time.Time
	}
	var items []item
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		matched := false
		for _, ext := range exts {
			if strings.HasSuffix(name, ext) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		fullPath := filepath.Join(dir, name)
		st, err := os.Stat(fullPath)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		items = append(items, item{
			info: ArtifactInfo{Name: name, Path: fullPath, Size: st.Size()},
			mod:  st.ModTime(),
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].mod.After(items[j].mod) })
	out := make([]ArtifactInfo, len(items))
	for i, it := range items {
		out[i] = it.info
	}
	return out
}

// ListFlashableImages lists .img, .img.xz, .img.gz, and .img.bz2 images in dir, newest first.
func ListFlashableImages(dir string) []ArtifactInfo {
	return listImagesByExt(dir, flashableImageExts)
}

// ValidateFlashRequest verifies confirmation, image type, and USB whole-disk target.
func ValidateFlashRequest(req FlashRequest, sysBlockDir, mountsPath string) error {
	if !req.Confirmed {
		return errors.New("please confirm that all data on the target USB drive will be erased")
	}
	if req.ImagePath == "" {
		return errors.New("missing image path")
	}
	if strings.HasSuffix(req.ImagePath, ".qcow2") {
		return errors.New(".qcow2 images cannot be flashed directly to USB; select an .img, .img.xz, .img.gz, or .img.bz2 image")
	}
	if !isRawOrCompressedImage(req.ImagePath) {
		return fmt.Errorf("unsupported image format %q (expected .img, .img.xz, .img.gz, or .img.bz2)", filepath.Base(req.ImagePath))
	}
	st, err := os.Stat(req.ImagePath)
	if err != nil || !st.Mode().IsRegular() {
		return fmt.Errorf("image file not found or not a regular file: %s", req.ImagePath)
	}
	if !wholeDiskRe.MatchString(req.DevicePath) {
		return fmt.Errorf("invalid target device path %q", req.DevicePath)
	}
	devices, err := listUSBDevicesFrom(sysBlockDir, mountsPath)
	if err != nil {
		return fmt.Errorf("failed to enumerate USB devices: %w", err)
	}
	for _, d := range devices {
		if d.Path == req.DevicePath {
			return nil
		}
	}
	return fmt.Errorf("target %s is not a removable non-OS USB whole disk", req.DevicePath)
}

// BuildPkexecDDArgs returns the direct pkexec argv (no shell) to write stdin to devPath.
func BuildPkexecDDArgs(ddBin, devPath string) []string {
	return []string{ddBin, "of=" + devPath, "bs=4M", "conv=fsync", "status=progress"}
}

type compositeReadCloser struct {
	io.Reader
	closers []io.Closer
	once    sync.Once
	err     error
}

func (c *compositeReadCloser) Close() error {
	c.once.Do(func() {
		for _, cl := range c.closers {
			if err := cl.Close(); err != nil && c.err == nil {
				c.err = err
			}
		}
	})
	return c.err
}

func openImageStream(ctx context.Context, imgPath string) (rc io.ReadCloser, waitFn func() error, err error) {
	noopWait := func() error { return nil }
	switch {
	case strings.HasSuffix(imgPath, ".img.xz"):
		xzBin, err := exec.LookPath("xz")
		if err != nil {
			return nil, nil, errors.New("xz binary not found in PATH")
		}
		cmd := exec.CommandContext(ctx, xzBin, "-T0", "-dc", "--", imgPath)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return nil, nil, err
		}
		if err := cmd.Start(); err != nil {
			return nil, nil, fmt.Errorf("failed to start xz: %w", err)
		}
		return stdout, func() error {
			if err := cmd.Wait(); err != nil {
				if msg := strings.TrimSpace(stderr.String()); msg != "" {
					return fmt.Errorf("%w: %s", err, msg)
				}
				return err
			}
			return nil
		}, nil
	case strings.HasSuffix(imgPath, ".img.gz"):
		f, err := os.Open(imgPath)
		if err != nil {
			return nil, nil, err
		}
		gz, err := gzip.NewReader(f)
		if err != nil {
			_ = f.Close()
			return nil, nil, fmt.Errorf("failed to open gzip image: %w", err)
		}
		return &compositeReadCloser{Reader: gz, closers: []io.Closer{gz, f}}, noopWait, nil
	case strings.HasSuffix(imgPath, ".img.bz2"):
		f, err := os.Open(imgPath)
		if err != nil {
			return nil, nil, err
		}
		return &compositeReadCloser{Reader: bzip2.NewReader(f), closers: []io.Closer{f}}, noopWait, nil
	default:
		f, err := os.Open(imgPath)
		if err != nil {
			return nil, nil, err
		}
		return f, noopWait, nil
	}
}

func copyStreamDirect(ctx context.Context, r io.Reader, targetPath string, emit func(string)) error {
	f, err := os.OpenFile(targetPath, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	closed := false
	defer func() {
		if !closed {
			_ = f.Close()
		}
	}()

	buf := make([]byte, 4*1024*1024)
	var written int64
	lastReport := time.Now()
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		n, rerr := r.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				return werr
			}
			written += int64(n)
			if time.Since(lastReport) >= time.Second {
				emit(fmt.Sprintf("[flash] Written %s ...", formatBytesHuman(written)))
				lastReport = time.Now()
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return rerr
		}
	}
	if err := f.Sync(); err != nil {
		return err
	}
	closed = true
	if err := f.Close(); err != nil {
		return err
	}
	emit(fmt.Sprintf("[flash] Wrote %s total and synced.", formatBytesHuman(written)))
	return nil
}

// ctxReader hides *os.File from os/exec so stdin is piped and closes with EOF
// immediately when ctx is cancelled (stopping setuid-root pkexec dd cleanly).
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func copyStreamWithPkexec(ctx context.Context, r io.Reader, cancelSrc context.CancelFunc, devPath string, emit func(string)) error {
	pkexecBin, err := exec.LookPath("pkexec")
	if err != nil {
		return errors.New("target device is not writable and pkexec is not installed")
	}
	ddBin, err := exec.LookPath("dd")
	if err != nil {
		return errors.New("dd binary not found in PATH")
	}
	cmd := exec.CommandContext(ctx, pkexecBin, BuildPkexecDDArgs(ddBin, devPath)...)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	return streamToCommand(ctx, cmd, r, cancelSrc, emit)
}

func streamToCommand(ctx context.Context, cmd *exec.Cmd, r io.Reader, cancelSrc context.CancelFunc, emit func(string)) error {
	stdinPipe, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("failed to create stdin pipe: %w", err)
	}
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		_ = stdinPipe.Close()
		_ = pw.Close()
		_ = pr.Close()
		return fmt.Errorf("failed to start command: %w", err)
	}
	var copyErr error
	copyDone := make(chan struct{})
	go func() {
		defer close(copyDone)
		defer stdinPipe.Close()
		_, copyErr = io.Copy(stdinPipe, ctxReader{ctx: ctx, r: r})
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer pr.Close()
		scanner := bufio.NewScanner(pr)
		scanner.Split(splitCRorLF)
		for scanner.Scan() {
			if emit != nil {
				if line := strings.TrimSpace(scanner.Text()); line != "" {
					emit(line)
				}
			}
		}
		if scanner.Err() != nil {
			_, _ = io.Copy(io.Discard, pr)
		}
	}()
	waitErr := cmd.Wait()
	if waitErr != nil && cancelSrc != nil {
		cancelSrc()
	}
	_ = stdinPipe.Close()
	<-copyDone
	_ = pw.Close()
	<-done
	if waitErr != nil {
		return waitErr
	}
	if copyErr != nil {
		return fmt.Errorf("image read/decompress failed: %w", copyErr)
	}
	return nil
}

func splitCRorLF(data []byte, atEOF bool) (advance int, token []byte, err error) {
	for i, b := range data {
		if b == '\n' || b == '\r' {
			return i + 1, data[:i], nil
		}
	}
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	return 0, nil, nil
}

type unmountOps struct {
	lookPath func(string) (string, error)
	run      func(context.Context, string, ...string) ([]byte, error)
	geteuid  func() int
}

func defaultUnmountOps() unmountOps {
	return unmountOps{
		lookPath: exec.LookPath,
		run: func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return exec.CommandContext(ctx, name, args...).CombinedOutput()
		},
		geteuid: os.Geteuid,
	}
}

func tryUdisksUnmount(ctx context.Context, entries []diskMount, ops unmountOps, log func(string)) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	udisksBin, err := ops.lookPath("udisksctl")
	if err != nil {
		return nil
	}
	seen := make(map[string]bool, len(entries))
	for _, e := range entries {
		if seen[e.Device] {
			continue
		}
		seen[e.Device] = true
		log(fmt.Sprintf("[flash] Unmounting %s (%s) via udisksctl ...", e.Device, e.Target))
		out, err := ops.run(ctx, udisksBin, "unmount", "-b", e.Device)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			log(fmt.Sprintf("[flash] udisksctl unmount %s failed (%s); will retry via umount ...", e.Device, strings.TrimSpace(string(out))))
		}
	}
	return nil
}

func fallbackUmount(ctx context.Context, entries []diskMount, ops unmountOps, log func(string)) error {
	summary := formatDiskMounts(entries)
	umountBin, err := ops.lookPath("umount")
	if err != nil {
		return fmt.Errorf("mounted drive/partitions remain (%s) and umount is unavailable; unmount them first", summary)
	}
	targets := make([]string, 0, len(entries))
	for _, e := range entries {
		targets = append(targets, e.Target)
	}
	args := append([]string{"-c", "--"}, targets...)
	var out []byte
	if ops.geteuid() == 0 {
		log(fmt.Sprintf("[flash] Unmounting %s via umount ...", summary))
		out, err = ops.run(ctx, umountBin, args...)
	} else {
		pkexecBin, lerr := ops.lookPath("pkexec")
		if lerr != nil {
			return fmt.Errorf("mounted drive/partitions remain (%s) and pkexec is unavailable; unmount them first", summary)
		}
		log(fmt.Sprintf("[flash] Requesting authorization via pkexec to unmount %s ...", summary))
		pkArgs := append([]string{umountBin}, args...)
		out, err = ops.run(ctx, pkexecBin, pkArgs...)
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("failed to unmount %s: %v (%s)", summary, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func unmountDevicePartitions(ctx context.Context, devName, mountsPath string, emit func(string)) error {
	return unmountDevicePartitionsWith(ctx, devName, mountsPath, emit, defaultUnmountOps())
}

func unmountDevicePartitionsWith(ctx context.Context, devName, mountsPath string, emit func(string), ops unmountOps) error {
	log := func(msg string) {
		if emit != nil {
			emit(msg)
		}
	}
	entries, isProtected, err := parseDiskMountEntries(mountsPath, devName)
	if err != nil {
		return err
	}
	if isProtected {
		return fmt.Errorf("refusing to unmount protected OS mount on /dev/%s", devName)
	}
	if len(entries) == 0 {
		return nil
	}
	if err := tryUdisksUnmount(ctx, entries, ops, log); err != nil {
		return err
	}
	entries, isProtected, err = parseDiskMountEntries(mountsPath, devName)
	if err != nil {
		return err
	}
	if isProtected {
		return fmt.Errorf("refusing to unmount protected OS mount on /dev/%s", devName)
	}
	if len(entries) == 0 {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := fallbackUmount(ctx, entries, ops, log); err != nil {
		return err
	}
	still, _, err := parseDiskMountEntries(mountsPath, devName)
	if err != nil {
		return err
	}
	if len(still) > 0 {
		return fmt.Errorf("drive or partitions still mounted after unmount: %s", formatDiskMounts(still))
	}
	return nil
}

// FlashRunner performs one USB image flash operation at a time.
type FlashRunner struct {
	mu      sync.Mutex
	running bool
	cancel  context.CancelFunc
}

func (f *FlashRunner) tryStart(ctx context.Context) (context.Context, context.CancelFunc, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.running {
		return nil, nil, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithCancel(ctx)
	f.running, f.cancel = true, cancel
	return runCtx, cancel, true
}

func (f *FlashRunner) finish(cancel context.CancelFunc) {
	cancel()
	f.mu.Lock()
	f.running, f.cancel = false, nil
	f.mu.Unlock()
}

// Stop cancels any active flash operation.
func (f *FlashRunner) Stop() {
	f.mu.Lock()
	cancel := f.cancel
	f.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (f *FlashRunner) runWithCtx(runCtx context.Context, req FlashRequest, emit func(string)) FlashResult {
	start := time.Now()
	res := FlashResult{DevicePath: req.DevicePath, ImagePath: req.ImagePath}
	log := func(line string) {
		if emit != nil {
			emit(line)
		}
	}

	if err := ValidateFlashRequest(req, "/sys/block", "/proc/mounts"); err != nil {
		res.Error = err.Error()
		return res
	}
	devName := filepath.Base(req.DevicePath)
	if err := unmountDevicePartitions(runCtx, devName, "/proc/mounts", log); err != nil {
		if runCtx.Err() != nil {
			res.Error = "flash cancelled"
		} else {
			res.Error = err.Error()
		}
		return res
	}

	log(fmt.Sprintf("[flash] Streaming %s → %s ...", filepath.Base(req.ImagePath), req.DevicePath))
	srcCtx, cancelSrc := context.WithCancel(runCtx)
	defer cancelSrc()

	stream, waitSrc, err := openImageStream(srcCtx, req.ImagePath)
	if err != nil {
		if runCtx.Err() != nil {
			res.Error = "flash cancelled"
		} else {
			res.Error = err.Error()
		}
		return res
	}

	var writeErr error
	if probe, perr := os.OpenFile(req.DevicePath, os.O_WRONLY, 0); perr == nil {
		_ = probe.Close()
		writeErr = copyStreamDirect(runCtx, stream, req.DevicePath, log)
	} else {
		log("[flash] Requesting authorization via pkexec for dd ...")
		writeErr = copyStreamWithPkexec(runCtx, stream, cancelSrc, req.DevicePath, log)
	}
	if writeErr != nil {
		// Cancel and close stdout pipe before waitSrc() so xz never deadlocks.
		cancelSrc()
		_ = stream.Close()
		_ = waitSrc()
		res.Duration = time.Since(start).Round(time.Second).String()
		if runCtx.Err() != nil {
			res.Error = "flash cancelled"
		} else {
			res.Error = fmt.Sprintf("write failed: %v", writeErr)
		}
		return res
	}
	srcErr := waitSrc()
	_ = stream.Close()
	res.Duration = time.Since(start).Round(time.Second).String()

	if runCtx.Err() != nil {
		res.Error = "flash cancelled"
		return res
	}
	if srcErr != nil {
		res.Error = fmt.Sprintf("image read/decompress failed: %v", srcErr)
		return res
	}
	res.Success = true
	log(fmt.Sprintf("[flash] Completed in %s. You may safely remove %s.", res.Duration, req.DevicePath))
	return res
}

// Run validates, unmounts, and streams req.ImagePath onto req.DevicePath.
func (f *FlashRunner) Run(ctx context.Context, req FlashRequest, emit func(string)) FlashResult {
	runCtx, cancel, ok := f.tryStart(ctx)
	if !ok {
		return FlashResult{DevicePath: req.DevicePath, ImagePath: req.ImagePath, Error: "a flash operation is already running"}
	}
	defer f.finish(cancel)
	return f.runWithCtx(runCtx, req, emit)
}
