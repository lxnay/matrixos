package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	guestProxyIP   = "10.0.2.100"
	guestProxyPort = 3128
)

// Executor runs a single EvalCase in an isolated environment and returns its outputs.
type Executor interface {
	RunCase(ctx context.Context, tc EvalCase) (*ExecutionOutput, error)
}

// MicroVMConfig controls QEMU/KVM execution of the ephemeral performer microVM.
type MicroVMConfig struct {
	RepoDir         string
	AssetsDir       string
	QemuBin         string
	PerformerCmd    string
	ForwardEnv      []string
	AllowHosts      []string
	UnrestrictedNet bool
	MemoryMiB       int
	CPUs            int
	KVMMode         string // auto | true | false
	DefaultTimeout  time.Duration
}

// MicroVMExecutor executes each EvalCase inside a fresh, diskless QEMU microVM.
type MicroVMExecutor struct {
	cfg           MicroVMConfig
	runQemuFn     func(ctx context.Context, bin string, args []string) ([]byte, error)
	archiveRepoFn func(ctx context.Context, repoDir, destTar string) error
}

// NewMicroVMExecutor validates cfg and returns a MicroVMExecutor.
func NewMicroVMExecutor(cfg MicroVMConfig) (*MicroVMExecutor, error) {
	if strings.TrimSpace(cfg.RepoDir) == "" {
		return nil, fmt.Errorf("repo directory is required")
	}
	if strings.TrimSpace(cfg.AssetsDir) == "" {
		return nil, fmt.Errorf("VM assets directory is required")
	}
	if strings.TrimSpace(cfg.PerformerCmd) == "" {
		return nil, fmt.Errorf("performer command is required")
	}
	if cfg.UnrestrictedNet && len(cfg.AllowHosts) > 0 {
		return nil, fmt.Errorf("--unrestricted-net and --allow-host cannot be combined")
	}
	for _, k := range cfg.ForwardEnv {
		if !envNameRe.MatchString(k) {
			return nil, fmt.Errorf("invalid --forward-env variable name %q", k)
		}
	}
	if cfg.QemuBin == "" {
		cfg.QemuBin = "qemu-system-x86_64"
	}
	if cfg.MemoryMiB <= 0 {
		cfg.MemoryMiB = 2048
	}
	if cfg.CPUs <= 0 {
		cfg.CPUs = 2
	}
	if cfg.KVMMode == "" {
		cfg.KVMMode = "auto"
	}
	if cfg.DefaultTimeout <= 0 {
		cfg.DefaultTimeout = 10 * time.Minute
	}
	return &MicroVMExecutor{cfg: cfg}, nil
}

// vmJobSpec is serialized into job.json inside the read-only input share.
type vmJobSpec struct {
	CaseID       string      `json:"case_id"`
	Skill        string      `json:"skill"`
	Prompt       string      `json:"prompt"`
	PerformerCmd string      `json:"performer_cmd"`
	SetupCmds    []string    `json:"setup_cmds,omitempty"`
	Checks       []CheckSpec `json:"checks,omitempty"`
}

func (e *MicroVMExecutor) useKVM() (bool, error) {
	switch e.cfg.KVMMode {
	case "true":
		return true, nil
	case "false":
		return false, nil
	case "auto":
		f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
		if err != nil {
			return false, nil
		}
		_ = f.Close()
		return true, nil
	default:
		return false, fmt.Errorf("invalid kvm mode %q (want auto, true, or false)", e.cfg.KVMMode)
	}
}

func (e *MicroVMExecutor) verifyAssets() (kernel, initrd, rootfs string, err error) {
	kernel = filepath.Join(e.cfg.AssetsDir, "vmlinuz")
	initrd = filepath.Join(e.cfg.AssetsDir, "initrd.img")
	rootfs = filepath.Join(e.cfg.AssetsDir, "rootfs.squashfs")
	for _, p := range []string{kernel, initrd, rootfs} {
		if _, statErr := os.Stat(p); statErr != nil {
			return "", "", "", fmt.Errorf("missing VM asset %s (build via vm/build-rootfs.sh): %w", p, statErr)
		}
	}
	return kernel, initrd, rootfs, nil
}

// archiveTrackedRepo exports strictly git-tracked files from HEAD into destTar,
// guaranteeing that gitignored secrets (e.g. private/, .env, *.conf.d/) and
// multi-GB build artifacts (out/, ostree/) never enter the performer microVM.
func archiveTrackedRepo(ctx context.Context, repoDir, destTar string) error {
	cmd := exec.CommandContext(ctx, "git", "-C", repoDir, "archive", "--format=tar", "-o", destTar, "HEAD")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git archive HEAD in %s failed (repo must have at least one commit): %w: %s",
			repoDir, err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

func (e *MicroVMExecutor) prepareJobDir(ctx context.Context, tc EvalCase, proxyURL string) (jobDir, inDir, outDir string, err error) {
	jobDir, err = os.MkdirTemp("", "skill-eval-job-*")
	if err != nil {
		return "", "", "", fmt.Errorf("create job dir: %w", err)
	}
	cleanup := func() { removeJobDirSafe(jobDir) }
	if err := os.Chmod(jobDir, 0o700); err != nil {
		cleanup()
		return "", "", "", err
	}
	inDir = filepath.Join(jobDir, "in")
	outDir = filepath.Join(jobDir, "out")
	for _, d := range []string{inDir, outDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			cleanup()
			return "", "", "", err
		}
	}

	repoTar := filepath.Join(inDir, "repo.tar")
	if e.archiveRepoFn != nil {
		err = e.archiveRepoFn(ctx, e.cfg.RepoDir, repoTar)
	} else {
		err = archiveTrackedRepo(ctx, e.cfg.RepoDir, repoTar)
	}
	if err != nil {
		cleanup()
		return "", "", "", err
	}

	spec := vmJobSpec{
		CaseID:       tc.ID,
		Skill:        tc.Skill,
		Prompt:       tc.Prompt,
		PerformerCmd: e.cfg.PerformerCmd,
		SetupCmds:    tc.SetupCmds,
		Checks:       tc.Checks,
	}
	specBytes, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		cleanup()
		return "", "", "", err
	}
	if err := os.WriteFile(filepath.Join(inDir, "job.json"), specBytes, 0o600); err != nil {
		cleanup()
		return "", "", "", err
	}
	if err := os.WriteFile(filepath.Join(inDir, "prompt.txt"), []byte(tc.Prompt), 0o600); err != nil {
		cleanup()
		return "", "", "", err
	}
	if err := writeShellEnvFile(filepath.Join(inDir, "env.sh"), e.cfg.ForwardEnv, proxyURL); err != nil {
		cleanup()
		return "", "", "", err
	}
	return jobDir, inDir, outDir, nil
}

func removeJobDirSafe(jobDir string) {
	// Always remove env.sh first so secrets cannot linger even if a nested dir
	// was made read-only by the guest.
	_ = os.Remove(filepath.Join(jobDir, "in", "env.sh"))
	_ = filepath.WalkDir(jobDir, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(path, 0o700)
		}
		return nil
	})
	_ = os.RemoveAll(jobDir)
}

func writeShellEnvFile(path string, forwardKeys []string, proxyURL string) error {
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	if proxyURL != "" {
		for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
			fmt.Fprintf(&b, "export %s=%s\n", k, shellQuote(proxyURL))
		}
		b.WriteString("export NO_PROXY='localhost,127.0.0.1'\n")
	}
	for _, k := range forwardKeys {
		val, ok := os.LookupEnv(k)
		if !ok {
			return fmt.Errorf("requested --forward-env variable %q is not set in host environment", k)
		}
		fmt.Fprintf(&b, "export %s=%s\n", k, shellQuote(val))
	}
	return os.WriteFile(path, []byte(b.String()), 0o600)
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// escapeQemuOpt escapes commas for QEMU QemuOpts key=value parameters.
func escapeQemuOpt(s string) string {
	return strings.ReplaceAll(s, ",", ",,")
}

func (e *MicroVMExecutor) buildQemuArgs(kernel, initrd, rootfs, inDir, outDir string, kvm bool, proxyPort int) []string {
	args := []string{
		"-nographic",
		"-no-reboot",
		"-m", strconv.Itoa(e.cfg.MemoryMiB),
		"-smp", strconv.Itoa(e.cfg.CPUs),
		"-kernel", kernel,
		"-initrd", initrd,
		"-append", "console=ttyS0 panic=1 quiet init=/usr/local/sbin/vm-init.sh",
		"-drive", fmt.Sprintf("file=%s,format=raw,if=virtio,readonly=on", escapeQemuOpt(rootfs)),
		"-virtfs", fmt.Sprintf("local,path=%s,mount_tag=jobin,security_model=none,readonly=on", escapeQemuOpt(inDir)),
		"-virtfs", fmt.Sprintf("local,path=%s,mount_tag=jobout,security_model=none", escapeQemuOpt(outDir)),
	}
	if kvm {
		args = append(args, "-enable-kvm", "-cpu", "host")
	} else {
		args = append(args, "-cpu", "qemu64")
	}
	netdev := "user,id=net0"
	if !e.cfg.UnrestrictedNet {
		netdev += ",restrict=on"
		if proxyPort > 0 {
			netdev += fmt.Sprintf(",guestfwd=tcp:%s:%d-tcp:127.0.0.1:%d", guestProxyIP, guestProxyPort, proxyPort)
		}
	}
	args = append(args, "-netdev", netdev, "-device", "virtio-net-pci,netdev=net0")
	return args
}

// RunCase boots an ephemeral microVM, executes the performer and checks,
// collects artifacts, and wipes the ephemeral job directory on exit.
func (e *MicroVMExecutor) RunCase(ctx context.Context, tc EvalCase) (*ExecutionOutput, error) {
	kernel, initrd, rootfs, err := e.verifyAssets()
	if err != nil {
		return nil, err
	}
	kvm, err := e.useKVM()
	if err != nil {
		return nil, err
	}

	var proxy *AllowlistProxy
	proxyPort := 0
	proxyURL := ""
	if !e.cfg.UnrestrictedNet && len(e.cfg.AllowHosts) > 0 {
		proxy, err = StartAllowlistProxy(e.cfg.AllowHosts)
		if err != nil {
			return nil, err
		}
		defer func() { _ = proxy.Close() }()
		proxyPort = proxy.Port()
		proxyURL = fmt.Sprintf("http://%s:%d", guestProxyIP, guestProxyPort)
	}

	jobDir, inDir, outDir, err := e.prepareJobDir(ctx, tc, proxyURL)
	if err != nil {
		return nil, err
	}
	defer removeJobDirSafe(jobDir)

	timeout := e.cfg.DefaultTimeout
	if tc.TimeoutSeconds > 0 {
		timeout = time.Duration(tc.TimeoutSeconds) * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	args := e.buildQemuArgs(kernel, initrd, rootfs, inDir, outDir, kvm, proxyPort)
	start := time.Now()
	var serialOut []byte
	if e.runQemuFn != nil {
		serialOut, err = e.runQemuFn(runCtx, e.cfg.QemuBin, args)
	} else {
		serialOut, err = runQemuProcess(runCtx, e.cfg.QemuBin, args)
	}
	elapsed := time.Since(start)
	if err != nil {
		return nil, fmt.Errorf("microVM execution failed (%s): %w\nserial tail:\n%s",
			elapsed.Round(time.Second), err, tailString(string(serialOut), 40))
	}

	return readJobOutput(outDir, tc.Checks, elapsed)
}

func runQemuProcess(ctx context.Context, bin string, args []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		}
		return nil
	}
	cmd.WaitDelay = 5 * time.Second
	err := cmd.Run()
	return out.Bytes(), err
}

func readJobOutput(outDir string, expectedChecks []CheckSpec, elapsed time.Duration) (*ExecutionOutput, error) {
	exitBytes, err := os.ReadFile(filepath.Join(outDir, "exit_code"))
	if err != nil {
		return nil, fmt.Errorf("microVM produced no exit_code: %w", err)
	}
	exitCode, err := strconv.Atoi(strings.TrimSpace(string(exitBytes)))
	if err != nil {
		return nil, fmt.Errorf("invalid exit_code %q: %w", string(exitBytes), err)
	}
	transcript, _ := os.ReadFile(filepath.Join(outDir, "transcript.log"))
	gitStatus, _ := os.ReadFile(filepath.Join(outDir, "git_status.txt"))
	gitDiff, _ := os.ReadFile(filepath.Join(outDir, "diff.patch"))

	var checks []CheckResult
	rawChecks, readErr := os.ReadFile(filepath.Join(outDir, "checks.json"))
	if readErr != nil {
		if len(expectedChecks) > 0 {
			return nil, fmt.Errorf("expected %d deterministic check result(s), but checks.json missing: %w", len(expectedChecks), readErr)
		}
	} else if len(bytes.TrimSpace(rawChecks)) > 0 {
		if err := json.Unmarshal(rawChecks, &checks); err != nil {
			return nil, fmt.Errorf("parse checks.json: %w", err)
		}
	}
	if err := verifyCheckResults(expectedChecks, checks); err != nil {
		return nil, err
	}
	return &ExecutionOutput{
		ExitCode:   exitCode,
		Duration:   elapsed,
		Transcript: string(transcript),
		GitStatus:  string(gitStatus),
		GitDiff:    string(gitDiff),
		Checks:     checks,
	}, nil
}

func verifyCheckResults(expected []CheckSpec, got []CheckResult) error {
	if len(got) != len(expected) {
		return fmt.Errorf("deterministic check count mismatch: got %d, expected %d", len(got), len(expected))
	}
	for i, exp := range expected {
		if got[i].Name != exp.Name {
			return fmt.Errorf("deterministic check[%d] name mismatch: got %q, expected %q", i, got[i].Name, exp.Name)
		}
	}
	return nil
}

func tailString(s string, maxLines int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) <= maxLines {
		return strings.Join(lines, "\n")
	}
	return strings.Join(lines[len(lines)-maxLines:], "\n")
}
