package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"matrixos/vector/lib/filesystems"
)

const stage0ExitPrefix = "__MATRIXOS_STAGE0_EXIT="

// AssetPaths locates Stage 0 kernel, initrd, squashfs, OVMF firmware, and QEMU binary.
type AssetPaths struct {
	AssetsDir string `json:"assetsDir"`
	RepoDir   string `json:"repoDir"`
	Kernel    string `json:"kernel"`
	Initrd    string `json:"initrd"`
	Rootfs    string `json:"rootfs"`
	OVMFCode  string `json:"ovmfCode"`
	OVMFVars  string `json:"ovmfVars"`
	QemuBin   string `json:"qemuBin"`
}

// PreflightResult summarizes host readiness without requiring any host edits.
type PreflightResult struct {
	KVMAvailable bool     `json:"kvmAvailable"`
	KVMDetail    string   `json:"kvmDetail"`
	QemuFound    bool     `json:"qemuFound"`
	QemuPath     string   `json:"qemuPath"`
	AssetsReady  bool     `json:"assetsReady"`
	AssetsDir    string   `json:"assetsDir"`
	HostCPUs     int      `json:"hostCPUs"`
	HostRAMGiB   int      `json:"hostRAMGiB"`
	Warnings     []string `json:"warnings"`
}

// ArtifactInfo describes an exported output file.
type ArtifactInfo struct {
	Name string `json:"name"`
	Path string `json:"path"`
	Size int64  `json:"size"`
}

// RunResult is emitted when a Stage 0 run completes.
type RunResult struct {
	Action    string         `json:"action"`
	Success   bool           `json:"success"`
	ExitCode  int            `json:"exitCode"`
	Error     string         `json:"error,omitempty"`
	LogFile   string         `json:"logFile"`
	OutputDir string         `json:"outputDir"`
	Duration  string         `json:"duration"`
	Artifacts []ArtifactInfo `json:"artifacts"`
}

// QemuOptions configures a single Stage 0 MicroVM invocation.
type QemuOptions struct {
	Assets        AssetPaths
	WorkspaceDisk string
	ConfigShare   string
	OutputShare   string
	LocalRepoDir  string
	PrivateDir    string
	MemoryGiB     int
	CPUs          int
	UseKVM        bool
}

// ResolveAssets locates Stage 0 images and QEMU from env, APPDIR, or exe path.
func ResolveAssets() AssetPaths {
	assetsDir := os.Getenv("MATRIXOS_APPIMAGE_ASSETS")
	if assetsDir == "" {
		if appDir := os.Getenv("APPDIR"); appDir != "" {
			assetsDir = filepath.Join(appDir, "usr", "share", "matrixos-builder")
		} else if exe, err := os.Executable(); err == nil {
			assetsDir = filepath.Clean(filepath.Join(filepath.Dir(exe), "..", "share", "matrixos-builder"))
		}
	}

	qemuBin := ""
	candidates := []string{}
	if appDir := os.Getenv("APPDIR"); appDir != "" {
		candidates = append(candidates, filepath.Join(appDir, "usr", "bin", "matrixos-qemu"))
	}
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), "matrixos-qemu"))
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			qemuBin = c
			break
		}
	}
	if qemuBin == "" {
		if found, err := exec.LookPath("qemu-system-x86_64"); err == nil {
			qemuBin = found
		}
	}

	repoDir := ""
	if assetsDir != "" {
		repoDir = filepath.Join(assetsDir, "repo")
	}

	return AssetPaths{
		AssetsDir: assetsDir,
		RepoDir:   repoDir,
		Kernel:    filepath.Join(assetsDir, "vmlinuz"),
		Initrd:    filepath.Join(assetsDir, "initrd.img"),
		Rootfs:    filepath.Join(assetsDir, "rootfs.squashfs"),
		OVMFCode:  filepath.Join(assetsDir, "ovmf", "OVMF_CODE.fd"),
		OVMFVars:  filepath.Join(assetsDir, "ovmf", "OVMF_VARS.fd"),
		QemuBin:   qemuBin,
	}
}

func hostRAMGiB() int {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "MemTotal:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				kb, err := strconv.ParseInt(fields[1], 10, 64)
				if err == nil {
					return int(kb / (1024 * 1024))
				}
			}
		}
	}
	return 0
}

// PreflightCheck inspects KVM access, QEMU availability, and Stage 0 assets.
func PreflightCheck(assets AssetPaths) PreflightResult {
	res := PreflightResult{
		QemuPath:   assets.QemuBin,
		QemuFound:  assets.QemuBin != "",
		AssetsDir:  assets.AssetsDir,
		HostCPUs:   runtime.NumCPU(),
		HostRAMGiB: hostRAMGiB(),
	}

	f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err == nil {
		_ = f.Close()
		res.KVMAvailable = true
		res.KVMDetail = "/dev/kvm accessible"
	} else {
		res.KVMDetail = err.Error()
		res.Warnings = append(res.Warnings, "KVM unavailable ("+err.Error()+"); Stage 0 will fall back to slow TCG emulation. On Linux, grant access via: sudo usermod -aG kvm $USER")
	}

	if !res.QemuFound {
		res.Warnings = append(res.Warnings, "QEMU binary not found (bundled matrixos-qemu or host qemu-system-x86_64).")
	}

	res.AssetsReady = filesystems.FileExists(assets.Kernel) && filesystems.FileExists(assets.Initrd) && filesystems.FileExists(assets.Rootfs)
	if !res.AssetsReady {
		res.Warnings = append(res.Warnings, "Stage 0 assets missing in "+assets.AssetsDir+" (expected vmlinuz, initrd.img, rootfs.squashfs).")
	}
	return res
}

// EnsureWorkspaceDisk creates a sparse raw disk image if it does not yet exist.
func EnsureWorkspaceDisk(path string, sizeGiB int) error {
	if sizeGiB < 1 {
		return fmt.Errorf("workspace disk size must be >= 1 GiB (got %d)", sizeGiB)
	}
	if st, err := os.Stat(path); err == nil {
		if st.IsDir() {
			return fmt.Errorf("workspace disk path is a directory: %s", path)
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	sizeBytes := int64(sizeGiB) * 1024 * 1024 * 1024
	if err := f.Truncate(sizeBytes); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return err
	}
	return f.Close()
}

// escapeQemuOpt escapes commas for QEMU comma-separated option values.
func escapeQemuOpt(s string) string {
	return strings.ReplaceAll(s, ",", ",,")
}

// append9pShare appends a QEMU virtio-9p-pci share with comma-escaped path.
func append9pShare(args []string, id, tag, path string, readOnly bool) []string {
	fsdev := fmt.Sprintf("local,id=%s,path=%s,security_model=none", id, escapeQemuOpt(path))
	if readOnly {
		fsdev += ",readonly=on"
	}
	return append(args,
		"-fsdev", fsdev,
		"-device", fmt.Sprintf("virtio-9p-pci,fsdev=%s,mount_tag=%s", id, tag),
	)
}

// BuildQemuArgs builds deterministic headless QEMU arguments for Stage 0.
func BuildQemuArgs(opts QemuOptions) ([]string, error) {
	if opts.MemoryGiB < 2 {
		return nil, fmt.Errorf("memory must be >= 2 GiB")
	}
	if opts.CPUs < 1 {
		return nil, fmt.Errorf("CPUs must be >= 1")
	}
	for _, req := range [][2]string{
		{"kernel", opts.Assets.Kernel},
		{"initrd", opts.Assets.Initrd},
		{"rootfs", opts.Assets.Rootfs},
		{"workspaceDisk", opts.WorkspaceDisk},
		{"configShare", opts.ConfigShare},
		{"outputShare", opts.OutputShare},
	} {
		if req[1] == "" {
			return nil, fmt.Errorf("missing required QEMU option %s", req[0])
		}
	}

	absWS := opts.WorkspaceDisk
	if abs, err := filepath.Abs(opts.WorkspaceDisk); err == nil {
		absWS = abs
	}
	absRootfs := opts.Assets.Rootfs
	if abs, err := filepath.Abs(opts.Assets.Rootfs); err == nil {
		absRootfs = abs
	}

	args := []string{
		"-machine", "q35",
		"-m", fmt.Sprintf("%dG", opts.MemoryGiB),
		"-smp", strconv.Itoa(opts.CPUs),
		"-display", "none",
		"-serial", "stdio",
		"-monitor", "none",
		"-no-reboot",
		"-kernel", opts.Assets.Kernel,
		"-initrd", opts.Assets.Initrd,
		"-append", "console=ttyS0 panic=-1 quiet loglevel=4",
		"-drive", fmt.Sprintf("file=%s,if=virtio,format=raw,cache=writeback,discard=unmap", escapeQemuOpt(absWS)),
		"-drive", fmt.Sprintf("file=%s,if=virtio,format=raw,readonly=on", escapeQemuOpt(absRootfs)),
		"-netdev", "user,id=net0",
		"-device", "virtio-net-pci,netdev=net0",
		"-device", "virtio-rng-pci",
	}
	args = append9pShare(args, "fs_cfg", "hostcfg", opts.ConfigShare, true)
	args = append9pShare(args, "fs_out", "hostout", opts.OutputShare, false)

	if opts.UseKVM {
		args = append([]string{"-accel", "kvm", "-cpu", "host"}, args...)
	} else {
		args = append([]string{"-accel", "tcg", "-cpu", "max"}, args...)
	}

	if opts.LocalRepoDir != "" {
		args = append9pShare(args, "fs_repo", "hostrepo", opts.LocalRepoDir, true)
	}
	if opts.PrivateDir != "" {
		args = append9pShare(args, "fs_priv", "hostpriv", opts.PrivateDir, true)
	}
	return args, nil
}

// ParseStage0Exit extracts the exit code from __MATRIXOS_STAGE0_EXIT=<code>__.
func ParseStage0Exit(line string) (int, bool) {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, stage0ExitPrefix) || !strings.HasSuffix(trimmed, "__") {
		return 0, false
	}
	inner := strings.TrimSuffix(strings.TrimPrefix(trimmed, stage0ExitPrefix), "__")
	code, err := strconv.Atoi(inner)
	if err != nil {
		return 0, false
	}
	return code, true
}

func listArtifacts(outDir string) []ArtifactInfo {
	entries, err := os.ReadDir(outDir)
	if err != nil {
		return nil
	}
	var artifacts []ArtifactInfo
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		artifacts = append(artifacts, ArtifactInfo{
			Name: e.Name(),
			Path: filepath.Join(outDir, e.Name()),
			Size: info.Size(),
		})
	}
	return artifacts
}

// Stage0Runner executes one Stage 0 MicroVM run at a time and streams output.
type Stage0Runner struct {
	mu      sync.Mutex
	running bool
	action  string
	cancel  context.CancelFunc
	assets  AssetPaths
}

// NewStage0Runner creates a new Stage0Runner using resolved runtime assets.
func NewStage0Runner(assets AssetPaths) *Stage0Runner {
	return &Stage0Runner{assets: assets}
}

// IsRunning reports whether a run is currently active.
func (r *Stage0Runner) IsRunning() (bool, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.running, r.action
}

// Stop cancels the currently running Stage 0 VM, if any.
func (r *Stage0Runner) Stop() {
	r.mu.Lock()
	cancel := r.cancel
	r.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (r *Stage0Runner) tryStart(ctx context.Context, action string) (context.Context, context.CancelFunc, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running {
		return nil, nil, false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithCancel(ctx)
	r.running, r.action, r.cancel = true, action, cancel
	return runCtx, cancel, true
}

func (r *Stage0Runner) finish(cancel context.CancelFunc) {
	cancel()
	r.mu.Lock()
	r.running, r.action, r.cancel = false, "", nil
	r.mu.Unlock()
}

// WipeWorkspaceCache deletes the persistent workspace disk image when idle.
func (r *Stage0Runner) WipeWorkspaceCache(cacheDir string) error {
	trimmed := strings.TrimSpace(cacheDir)
	if trimmed == "" {
		return errors.New("cacheDir cannot be empty")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running {
		return errors.New("cannot wipe workspace cache while a build is running")
	}
	ws := filepath.Join(trimmed, "workspace.img")
	if err := os.Remove(ws); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

type preparedRun struct {
	logPath  string
	logF     *os.File
	cfgShare string
	qemuArgs []string
	useKVM   bool
}

func (p *preparedRun) close() {
	if p.logF != nil {
		_ = p.logF.Close()
	}
	if p.cfgShare != "" {
		_ = os.RemoveAll(p.cfgShare)
	}
}

func (r *Stage0Runner) prepareStage0Run(action string, cfg BuilderConfig, start time.Time) (*preparedRun, error) {
	if err := cfg.Validate(action); err != nil {
		return nil, err
	}
	pf := PreflightCheck(r.assets)
	if !pf.QemuFound || !pf.AssetsReady {
		return nil, errors.New(strings.Join(pf.Warnings, "; "))
	}
	if err := os.MkdirAll(cfg.OutputDir, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create output dir: %w", err)
	}
	logsDir := filepath.Join(cfg.CacheDir, "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create logs dir: %w", err)
	}
	wsDisk := filepath.Join(cfg.CacheDir, "workspace.img")
	if err := EnsureWorkspaceDisk(wsDisk, cfg.DiskSizeGiB); err != nil {
		return nil, fmt.Errorf("failed to prepare workspace disk: %w", err)
	}

	p := &preparedRun{
		useKVM:  cfg.UseKVM && pf.KVMAvailable,
		logPath: filepath.Join(logsDir, fmt.Sprintf("%s-%s.log", action, start.Format("20060102-150405"))),
	}
	logF, err := os.OpenFile(p.logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return nil, fmt.Errorf("failed to create log file: %w", err)
	}
	p.logF = logF

	cfgShare, err := os.MkdirTemp("", "matrixos-stage0-cfg-*")
	if err != nil {
		p.close()
		return nil, fmt.Errorf("failed to create temp config share: %w", err)
	}
	p.cfgShare = cfgShare

	runEnv, err := RenderRunEnv(action, cfg)
	if err != nil {
		p.close()
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(cfgShare, "run.env"), []byte(runEnv), 0o600); err != nil {
		p.close()
		return nil, fmt.Errorf("failed to write run.env: %w", err)
	}
	if action == "build" || action == "check" {
		dropIn, err := RenderDropInConf(cfg)
		if err != nil {
			p.close()
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(cfgShare, "99-appimage.conf"), []byte(dropIn), 0o600); err != nil {
			p.close()
			return nil, fmt.Errorf("failed to write 99-appimage.conf: %w", err)
		}
	}

	qemuArgs, err := BuildQemuArgs(QemuOptions{
		Assets:        r.assets,
		WorkspaceDisk: wsDisk,
		ConfigShare:   cfgShare,
		OutputShare:   cfg.OutputDir,
		LocalRepoDir:  cfg.LocalRepoPath,
		PrivateDir:    cfg.PrivateKeysDir,
		MemoryGiB:     cfg.VMMemoryGiB,
		CPUs:          cfg.VMCPUs,
		UseKVM:        p.useKVM,
	})
	if err != nil {
		p.close()
		return nil, err
	}
	p.qemuArgs = qemuArgs
	return p, nil
}

func execStage0Qemu(ctx context.Context, qemuBin string, args []string, writeLine func(string)) (gotSentinel bool, code int, waitErr error) {
	cmd := exec.CommandContext(ctx, qemuBin, args...)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second

	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		_ = pw.Close()
		_ = pr.Close()
		return false, 1, fmt.Errorf("failed to launch QEMU: %w", err)
	}

	var sentinelMu sync.Mutex
	code = 1
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		defer pr.Close()
		reader := bufio.NewReaderSize(pr, 64*1024)
		for {
			line, rerr := reader.ReadString('\n')
			if len(line) > 0 {
				trimmed := strings.TrimRight(line, "\r\n")
				if parsed, ok := ParseStage0Exit(trimmed); ok {
					sentinelMu.Lock()
					gotSentinel, code = true, parsed
					sentinelMu.Unlock()
				} else {
					writeLine(trimmed)
				}
			}
			if rerr != nil {
				return
			}
		}
	}()

	waitErr = cmd.Wait()
	_ = pw.Close()
	<-readerDone
	sentinelMu.Lock()
	defer sentinelMu.Unlock()
	return gotSentinel, code, waitErr
}

func finalizeRunResult(result *RunResult, start time.Time, outDir string, cancelled, gotSentinel bool, code int, waitErr error) {
	result.Duration = time.Since(start).Round(time.Second).String()
	result.Artifacts = listArtifacts(outDir)
	switch {
	case cancelled:
		result.Error = "operation cancelled"
		result.ExitCode = 130
	case gotSentinel:
		result.ExitCode = code
		result.Success = code == 0
		if code != 0 {
			result.Error = fmt.Sprintf("Stage 0 exited with status %d", code)
		}
	case waitErr != nil:
		result.Error = fmt.Sprintf("QEMU exited unexpectedly without Stage 0 completion marker: %v", waitErr)
	default:
		result.Error = "Stage 0 exited without completion marker"
	}
}

func (r *Stage0Runner) runWithCtx(runCtx context.Context, action string, cfg BuilderConfig, onLine func(string)) RunResult {
	start := time.Now()
	result := RunResult{Action: action, OutputDir: cfg.OutputDir, ExitCode: 1}

	prep, err := r.prepareStage0Run(action, cfg, start)
	if err != nil {
		result.Error = err.Error()
		return result
	}
	defer prep.close()
	result.LogFile = prep.logPath

	var logMu sync.Mutex
	writeLine := func(line string) {
		logMu.Lock()
		_, _ = io.WriteString(prep.logF, line+"\n")
		logMu.Unlock()
		if onLine != nil {
			onLine(line)
		}
	}

	writeLine(fmt.Sprintf("[host] Starting Stage 0 MicroVM (action=%s, kvm=%t, mem=%dG, cpus=%d)", action, prep.useKVM, cfg.VMMemoryGiB, cfg.VMCPUs))
	writeLine(fmt.Sprintf("[host] Log file: %s", prep.logPath))

	gotSentinel, code, waitErr := execStage0Qemu(runCtx, r.assets.QemuBin, prep.qemuArgs, writeLine)
	finalizeRunResult(&result, start, cfg.OutputDir, runCtx.Err() != nil, gotSentinel, code, waitErr)
	return result
}

// Run launches Stage 0 synchronously, calling onLine for each output line.
func (r *Stage0Runner) Run(ctx context.Context, action string, cfg BuilderConfig, onLine func(string)) RunResult {
	runCtx, cancel, ok := r.tryStart(ctx, action)
	if !ok {
		return RunResult{Action: action, OutputDir: cfg.OutputDir, ExitCode: 1, Error: "a Stage 0 operation is already running"}
	}
	defer r.finish(cancel)
	return r.runWithCtx(runCtx, action, cfg, onLine)
}
