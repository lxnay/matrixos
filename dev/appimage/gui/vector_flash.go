package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// VectorFlashRequest configures a `vector flash` command launched from the GUI.
type VectorFlashRequest struct {
	LocalRepoPath  string `json:"localRepoPath"`
	InstallDevice  string `json:"installDevice,omitempty"`
	EfiDevicePath  string `json:"efiDevicePath,omitempty"`
	BootDevicePath string `json:"bootDevicePath,omitempty"`
	RootDevicePath string `json:"rootDevicePath,omitempty"`
	Ref            string `json:"ref,omitempty"`
	OstreeRepo     string `json:"ostreeRepo,omitempty"`
	CustomDir      string `json:"customDir,omitempty"`
	DryRun         bool   `json:"dryRun,omitempty"`
}

func validateVectorDevicePath(flagName, dev string) (string, error) {
	dev = strings.TrimSpace(dev)
	if dev == "" {
		return "", nil
	}
	if strings.ContainsAny(dev, "\x00\r\n") || !strings.HasPrefix(dev, "/dev/") {
		return "", fmt.Errorf("%s must be a /dev/... block device path (got %q)", flagName, dev)
	}
	return dev, nil
}

// BuildVectorFlashArgs constructs validated argv for `vector flash` using the
// canonical flags defined in vector/commands/flash.go.
func BuildVectorFlashArgs(req VectorFlashRequest) ([]string, error) {
	whole, err := validateVectorDevicePath("--install-device", req.InstallDevice)
	if err != nil {
		return nil, err
	}
	efi, err := validateVectorDevicePath("--efi-device-path", req.EfiDevicePath)
	if err != nil {
		return nil, err
	}
	boot, err := validateVectorDevicePath("--boot-device-path", req.BootDevicePath)
	if err != nil {
		return nil, err
	}
	root, err := validateVectorDevicePath("--root-device-path", req.RootDevicePath)
	if err != nil {
		return nil, err
	}
	hasParts := efi != "" || boot != "" || root != ""
	if whole != "" && hasParts {
		return nil, errors.New("specify either --install-device or partition paths (--efi/--boot/--root), not both")
	}
	if whole == "" && !hasParts {
		return nil, errors.New("specify --install-device or partition paths (--efi/--boot/--root)")
	}
	if whole == "" && (efi == "" || boot == "" || root == "") {
		return nil, errors.New("partition mode requires all three: --efi-device-path, --boot-device-path, and --root-device-path")
	}

	args := []string{"flash"}
	if req.DryRun {
		args = append(args, "--dry-run")
	}
	if whole != "" {
		args = append(args, "--install-device="+whole)
	} else {
		args = append(args, "--efi-device-path="+efi, "--boot-device-path="+boot, "--root-device-path="+root)
	}
	if ref := strings.TrimSpace(req.Ref); ref != "" {
		if strings.ContainsAny(ref, "\x00\r\n") || strings.HasPrefix(ref, "-") {
			return nil, fmt.Errorf("invalid --ref %q", ref)
		}
		args = append(args, "--ref="+ref)
	}
	if repo := strings.TrimSpace(req.OstreeRepo); repo != "" {
		if strings.ContainsAny(repo, "\x00\r\n") || strings.HasPrefix(repo, "-") {
			return nil, fmt.Errorf("invalid --ostree-repo %q", repo)
		}
		args = append(args, "--ostree-repo="+repo)
	}
	if custom := strings.TrimSpace(req.CustomDir); custom != "" {
		if strings.ContainsAny(custom, "\x00\r\n") || strings.HasPrefix(custom, "-") {
			return nil, fmt.Errorf("invalid --custom-dir %q", custom)
		}
		args = append(args, "--custom-dir="+custom)
	}
	return args, nil
}

func resolveVectorBinary(localRepoPath string) (string, error) {
	if trimmed := strings.TrimSpace(localRepoPath); trimmed != "" {
		cand := filepath.Join(filepath.Clean(trimmed), "vector", "vector")
		if info, err := os.Stat(cand); err == nil && !info.IsDir() {
			return cand, nil
		}
	}
	if bin := findHostBinary("vector"); bin != "" {
		return bin, nil
	}
	return "", errors.New("vector binary not found (build ./vector/vector in Local Repo Path or install vector on PATH)")
}

// PreviewVectorFlash runs `vector flash --dry-run` (without root) and returns combined output.
func (a *App) PreviewVectorFlash(req VectorFlashRequest) (string, error) {
	req.DryRun = true
	args, err := BuildVectorFlashArgs(req)
	if err != nil {
		return "", err
	}
	bin, err := resolveVectorBinary(req.LocalRepoPath)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	runErr := cmd.Run()
	text := strings.TrimSpace(out.String())
	if runErr != nil && text == "" {
		return "", fmt.Errorf("vector flash --dry-run failed: %w", runErr)
	}
	if runErr != nil {
		return text, fmt.Errorf("vector flash --dry-run exited with error: %w", runErr)
	}
	return text, nil
}

// LaunchVectorFlash opens `vector flash` in a host terminal so vector's own
// interactive confirmations and privilege handling remain authoritative.
func (a *App) LaunchVectorFlash(req VectorFlashRequest) error {
	args, err := BuildVectorFlashArgs(req)
	if err != nil {
		return err
	}
	bin, err := resolveVectorBinary(req.LocalRepoPath)
	if err != nil {
		return err
	}
	cmdArgs := append([]string{bin}, args...)
	if os.Geteuid() != 0 && !req.DryRun {
		sudoBin := findHostBinary("sudo")
		if sudoBin == "" {
			return errors.New("vector flash requires root and sudo was not found in PATH")
		}
		cmdArgs = append([]string{sudoBin}, cmdArgs...)
	}
	return LaunchTerminal(cmdArgs)
}

// InspectHostOstreeRefs lists refs from a local OSTree repository read-only.
func (a *App) InspectHostOstreeRefs(localRepoPath string) ([]string, error) {
	trimmed := strings.TrimSpace(localRepoPath)
	if trimmed == "" {
		return nil, errors.New("set Local Repo Path first to inspect its local OSTree repository")
	}
	ostreeBin := findHostBinary("ostree")
	if ostreeBin == "" {
		return nil, errors.New("ostree binary not found in PATH")
	}
	repoDir := filepath.Join(filepath.Clean(trimmed), "ostree", "repo")
	if info, err := os.Stat(repoDir); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("no local OSTree repo found at %s", repoDir)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, ostreeBin, "refs", "--repo="+repoDir).Output()
	if err != nil {
		return nil, fmt.Errorf("ostree refs failed: %w", err)
	}
	var refs []string
	for _, line := range strings.Split(string(out), "\n") {
		if r := strings.TrimSpace(line); r != "" {
			refs = append(refs, r)
		}
	}
	return refs, nil
}
