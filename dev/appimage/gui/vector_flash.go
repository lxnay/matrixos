package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"matrixos/vector/lib/ostree"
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
	if strings.ContainsAny(dev, "\x00\r\n") {
		return "", fmt.Errorf("%s contains invalid control characters", flagName)
	}
	clean := filepath.Clean(dev)
	if !strings.HasPrefix(clean, "/dev/") || clean == "/dev/" || filepath.Base(clean) == "dev" {
		return "", fmt.Errorf("%s must be a /dev/... block device path (got %q)", flagName, dev)
	}
	return clean, nil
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

	ref := strings.TrimSpace(req.Ref)
	repo := strings.TrimSpace(req.OstreeRepo)
	if (ref != "") != (repo != "") {
		return nil, errors.New("--ref and --ostree-repo must be specified together")
	}

	args := []string{"flash"}
	if req.DryRun {
		args = append(args, "--dry-run", "--batch")
	}
	if whole != "" {
		args = append(args, "--install-device="+whole)
	} else {
		args = append(args, "--efi-device-path="+efi, "--boot-device-path="+boot, "--root-device-path="+root)
	}
	if ref != "" {
		if strings.ContainsAny(ref, "\x00\r\n") || strings.HasPrefix(ref, "-") {
			return nil, fmt.Errorf("invalid --ref %q", ref)
		}
		args = append(args, "--ref="+ref)
	}
	if repo != "" {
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
		if info, err := os.Stat(cand); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return cand, nil
		}
	}
	if bin := findHostBinary("vector"); bin != "" {
		return bin, nil
	}
	return "", errors.New("vector binary not found (build ./vector/vector in Local Repo Path or install vector on PATH)")
}

// LaunchVectorFlash opens `vector flash` (including --dry-run --batch preview)
// in a host terminal so vector's root requirement, interactive confirmations,
// and output remain visible and authoritative.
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
	if os.Geteuid() != 0 {
		sudoBin := findHostBinary("sudo")
		if sudoBin == "" {
			return errors.New("vector flash requires root and sudo was not found in PATH")
		}
		cmdArgs = append([]string{sudoBin}, cmdArgs...)
	}
	wrapped := append([]string{"bash", "-c", `"$@"; ec=$?; echo; read -r -p "Done (exit $ec). Press Enter to close..." _; exit $ec`, "_"}, cmdArgs...)
	return LaunchTerminal(wrapped)
}

// InspectHostOstreeRefs lists refs from the configured local OSTree repository
// via the canonical vector/lib/ostree LocalRefs() owner (which uses Ostree.RepoDir,
// LockRepo, and strips ostree-metadata).
func (a *App) InspectHostOstreeRefs(localRepoPath string) ([]string, error) {
	trimmed := strings.TrimSpace(localRepoPath)
	if trimmed == "" {
		return nil, errors.New("set Local Repo Path first to inspect its local OSTree repository")
	}
	repoCfg, _ := loadMatrixConfigFromDir(trimmed)
	if repoCfg == nil {
		return nil, fmt.Errorf("could not load matrixos.conf under %s", trimmed)
	}
	o, err := ostree.NewOstree(ostree.NewOstreeOptions{Config: repoCfg})
	if err != nil {
		return nil, fmt.Errorf("initialize ostree client: %w", err)
	}
	return o.LocalRefs()
}
