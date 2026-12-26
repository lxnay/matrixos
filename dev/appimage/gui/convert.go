package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"matrixos/vector/lib/filesystems"
	"matrixos/vector/lib/imager"
)

// ConvertOptions configures conversion of a raw or compressed raw image to QCOW2.
type ConvertOptions struct {
	ImagePath string `json:"imagePath"`
	OutputDir string `json:"outputDir"`
	CacheDir  string `json:"cacheDir,omitempty"`
	Compress  bool   `json:"compress"`
	Overwrite bool   `json:"overwrite"`
}

// ConvertPreview reports the destination path and whether it already exists.
type ConvertPreview struct {
	OutputPath string `json:"outputPath"`
	Exists     bool   `json:"exists"`
	Error      string `json:"error,omitempty"`
}

// ConvertResult reports the outcome of a QCOW2 conversion run.
type ConvertResult struct {
	Success    bool   `json:"success"`
	Cancelled  bool   `json:"cancelled,omitempty"`
	SourcePath string `json:"sourcePath"`
	OutputPath string `json:"outputPath,omitempty"`
	Sha256Path string `json:"sha256Path,omitempty"`
	SizeBytes  int64  `json:"sizeBytes,omitempty"`
	SizeHuman  string `json:"sizeHuman,omitempty"`
	Duration   string `json:"duration"`
	Error      string `json:"error,omitempty"`
}

// ConvertRunner manages a single cancellable qemu-img conversion job.
type ConvertRunner struct {
	assets  AssetPaths
	mu      sync.Mutex
	running bool
	cancel  context.CancelFunc
}

// NewConvertRunner constructs a ConvertRunner using the resolved QEMU/qemu-img assets.
func NewConvertRunner(assets AssetPaths) *ConvertRunner {
	return &ConvertRunner{assets: assets}
}

func (c *ConvertRunner) tryStart(ctx context.Context) (context.Context, context.CancelFunc, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running {
		return nil, nil, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithCancel(ctx)
	c.running = true
	c.cancel = cancel
	return runCtx, cancel, true
}

func (c *ConvertRunner) finish(cancel context.CancelFunc) {
	if cancel != nil {
		cancel()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.running = false
	c.cancel = nil
}

// IsRunning reports whether a QCOW2 conversion is currently active.
func (c *ConvertRunner) IsRunning() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.running
}

// Stop cancels any active QCOW2 conversion.
func (c *ConvertRunner) Stop() {
	c.mu.Lock()
	cancel := c.cancel
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func checkRegularOrMissing(path string) (bool, error) {
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() {
			return false, fmt.Errorf("refusing non-regular existing output path: %s", path)
		}
		return true, nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return false, fmt.Errorf("cannot inspect output path %s: %w", path, err)
}

// PreviewConvertOutput validates source and output paths and returns the target .img.qcow2 path.
func PreviewConvertOutput(imagePath, outputDir string) ConvertPreview {
	src := strings.TrimSpace(imagePath)
	if src == "" {
		return ConvertPreview{Error: "missing image path"}
	}
	if hasControlChars(src) {
		return ConvertPreview{Error: "image path contains control characters"}
	}
	if wholeDiskRe.MatchString(src) {
		return ConvertPreview{Error: "physical drives cannot be converted directly; select an image file"}
	}
	outName, err := imager.Qcow2OutputName(filepath.Base(src))
	if err != nil {
		return ConvertPreview{Error: err.Error()}
	}
	st, err := os.Stat(src)
	if err != nil || !st.Mode().IsRegular() {
		return ConvertPreview{Error: fmt.Sprintf("image file not found or not a regular file: %s", src)}
	}
	outDir := strings.TrimSpace(outputDir)
	if outDir == "" {
		outDir = filepath.Dir(src)
	}
	if hasControlChars(outDir) {
		return ConvertPreview{Error: "output directory contains control characters"}
	}
	cleanOut, _, err := validateSafeHostDir(outDir)
	if err != nil {
		return ConvertPreview{Error: err.Error()}
	}
	dstPath := filepath.Join(cleanOut, outName)
	exists, err := checkRegularOrMissing(dstPath)
	if err != nil {
		return ConvertPreview{Error: err.Error()}
	}
	if _, err := checkRegularOrMissing(dstPath + ".sha256"); err != nil {
		return ConvertPreview{Error: err.Error()}
	}
	return ConvertPreview{OutputPath: dstPath, Exists: exists}
}

// ValidateConvertOptions validates conversion inputs and qemu-img availability.
func ValidateConvertOptions(opts ConvertOptions, qemuImgBin string) (string, error) {
	if strings.TrimSpace(qemuImgBin) == "" {
		return "", errors.New("qemu-img binary not found (bundled matrixos-qemu-img or host qemu-img)")
	}
	if strings.TrimSpace(opts.CacheDir) != "" && hasControlChars(opts.CacheDir) {
		return "", errors.New("cache directory contains control characters")
	}
	preview := PreviewConvertOutput(opts.ImagePath, opts.OutputDir)
	if preview.Error != "" {
		return "", errors.New(preview.Error)
	}
	if preview.Exists && !opts.Overwrite {
		return "", fmt.Errorf("output file already exists: %s (confirm overwrite or pass --overwrite)", preview.OutputPath)
	}
	return preview.OutputPath, nil
}

func writeTempSha256File(outDir, srcToHash, displayName string) (string, error) {
	sum, err := filesystems.Sha256Hex(srcToHash)
	if err != nil {
		return "", err
	}
	tmpF, err := os.CreateTemp(outDir, ".convert-*.sha256.tmp")
	if err != nil {
		return "", fmt.Errorf("failed to create temp checksum file: %w", err)
	}
	tmpPath := tmpF.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	line := fmt.Sprintf("%s  %s\n", sum, displayName)
	if _, err := tmpF.WriteString(line); err != nil {
		_ = tmpF.Close()
		return "", fmt.Errorf("failed to write temp checksum file: %w", err)
	}
	_ = tmpF.Chmod(0o644)
	if err := tmpF.Close(); err != nil {
		return "", fmt.Errorf("failed to close temp checksum file: %w", err)
	}
	cleanup = false
	return tmpPath, nil
}

func (c *ConvertRunner) runWithCtx(runCtx context.Context, opts ConvertOptions, emit func(string)) ConvertResult {
	start := time.Now()
	res := ConvertResult{SourcePath: strings.TrimSpace(opts.ImagePath)}
	log := func(line string) {
		if emit != nil {
			emit(line)
		}
	}

	dstPath, err := ValidateConvertOptions(opts, c.assets.QemuImgBin)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	shaPath := dstPath + ".sha256"

	outDir := filepath.Dir(dstPath)
	if _, _, err := validateSafeHostDir(outDir); err != nil {
		res.Error = err.Error()
		return res
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		res.Error = fmt.Sprintf("failed to create output directory %s: %v", outDir, err)
		return res
	}

	rawPath := res.SourcePath
	if isCompressedRawImage(rawPath) {
		tmpDir := ""
		if strings.TrimSpace(opts.CacheDir) == "" {
			tmpDir, err = createTestVMTempDir("")
			if err != nil {
				res.Error = err.Error()
				return res
			}
			defer os.RemoveAll(tmpDir)
		}
		rawPath, err = prepareBootImage(runCtx, rawPath, tmpDir, opts.CacheDir, log)
		if err != nil {
			res.Duration = time.Since(start).Round(time.Second).String()
			if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
				res.Error = "QCOW2 conversion timed out during decompression"
			} else if runCtx.Err() != nil {
				res.Cancelled = true
				log("[qcow2] Conversion cancelled during decompression.")
			} else {
				res.Error = fmt.Sprintf("failed to decompress image: %v", err)
			}
			return res
		}
	}
	absRaw, err := filepath.Abs(rawPath)
	if err != nil {
		res.Duration = time.Since(start).Round(time.Second).String()
		res.Error = fmt.Sprintf("failed to resolve input path %s: %v", rawPath, err)
		return res
	}

	tmpF, err := os.CreateTemp(outDir, ".convert-*.qcow2.tmp")
	if err != nil {
		res.Error = fmt.Sprintf("failed to create temp file in %s: %v", outDir, err)
		return res
	}
	tmpPath := tmpF.Name()
	if err := tmpF.Close(); err != nil {
		_ = os.Remove(tmpPath)
		res.Error = fmt.Sprintf("failed to prepare temp file: %v", err)
		return res
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	args := imager.Qcow2ConvertArgs(absRaw, tmpPath, opts.Compress)
	log(fmt.Sprintf("[qcow2] Converting %s -> %s (compress=%t)", filepath.Base(res.SourcePath), filepath.Base(dstPath), opts.Compress))
	cmd := exec.CommandContext(runCtx, c.assets.QemuImgBin, args...)
	cmd.WaitDelay = 5 * time.Second

	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		_ = pr.Close()
		res.Duration = time.Since(start).Round(time.Second).String()
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			res.Error = "QCOW2 conversion timed out"
		} else if runCtx.Err() != nil {
			res.Cancelled = true
			log("[qcow2] Conversion cancelled.")
		} else {
			res.Error = fmt.Sprintf("failed to launch qemu-img: %v", err)
		}
		return res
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

	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		res.Duration = time.Since(start).Round(time.Second).String()
		res.Error = "QCOW2 conversion timed out"
		return res
	}
	if runCtx.Err() != nil {
		res.Duration = time.Since(start).Round(time.Second).String()
		res.Cancelled = true
		log("[qcow2] Conversion cancelled.")
		return res
	}
	if waitErr != nil {
		res.Duration = time.Since(start).Round(time.Second).String()
		res.Error = fmt.Sprintf("qemu-img failed: %v", waitErr)
		return res
	}

	tmpInfo, err := os.Lstat(tmpPath)
	if err != nil || !tmpInfo.Mode().IsRegular() {
		res.Duration = time.Since(start).Round(time.Second).String()
		res.Error = "qemu-img did not produce a regular output file"
		return res
	}
	_ = os.Chmod(tmpPath, 0o644)

	exists, err := checkRegularOrMissing(dstPath)
	if err != nil {
		res.Duration = time.Since(start).Round(time.Second).String()
		res.Error = err.Error()
		return res
	}
	if exists && !opts.Overwrite {
		res.Duration = time.Since(start).Round(time.Second).String()
		res.Error = fmt.Sprintf("output file already exists: %s", dstPath)
		return res
	}
	if _, err := checkRegularOrMissing(shaPath); err != nil {
		res.Duration = time.Since(start).Round(time.Second).String()
		res.Error = err.Error()
		return res
	}

	// Hash and stage the .sha256 sidecar before replacing dstPath so failures
	// never leave a stale or mismatched checksum alongside a new image.
	tmpShaPath, err := writeTempSha256File(outDir, tmpPath, filepath.Base(dstPath))
	if err != nil {
		res.Duration = time.Since(start).Round(time.Second).String()
		res.Error = fmt.Sprintf("failed to prepare checksum %s: %v", shaPath, err)
		return res
	}
	cleanupSha := true
	defer func() {
		if cleanupSha {
			_ = os.Remove(tmpShaPath)
		}
	}()

	// Go's os.Rename atomically replaces existing regular files on Unix and
	// uses MoveFileEx(..., MOVEFILE_REPLACE_EXISTING) on Windows.
	if err := os.Rename(tmpPath, dstPath); err != nil {
		res.Duration = time.Since(start).Round(time.Second).String()
		res.Error = fmt.Sprintf("failed to finalize QCOW2 file %s: %v", dstPath, err)
		return res
	}
	cleanupTmp = false

	if err := os.Rename(tmpShaPath, shaPath); err != nil {
		res.Duration = time.Since(start).Round(time.Second).String()
		res.Error = fmt.Sprintf("failed to finalize checksum %s: %v", shaPath, err)
		return res
	}
	cleanupSha = false

	res.OutputPath = dstPath
	res.Sha256Path = shaPath
	if st, err := os.Stat(dstPath); err == nil {
		res.SizeBytes = st.Size()
		res.SizeHuman = formatBytesHuman(st.Size())
	}
	res.Duration = time.Since(start).Round(time.Second).String()
	res.Success = true
	log(fmt.Sprintf("[qcow2] Created %s (%s) and %s in %s.", dstPath, res.SizeHuman, filepath.Base(shaPath), res.Duration))
	return res
}

// Run converts opts.ImagePath to QCOW2 inside opts.OutputDir and streams progress via emit.
func (c *ConvertRunner) Run(ctx context.Context, opts ConvertOptions, emit func(string)) ConvertResult {
	runCtx, cancel, ok := c.tryStart(ctx)
	if !ok {
		return ConvertResult{SourcePath: opts.ImagePath, Error: "a QCOW2 conversion is already running"}
	}
	defer c.finish(cancel)
	return c.runWithCtx(runCtx, opts, emit)
}
