package main

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"matrixos/vector/lib/filesystems"
)

const (
	minHostBytesSeedsAll     = uint64(20) * uint64(bytesPerGiB)
	minHostBytesImagesRel    = uint64(8) * uint64(bytesPerGiB)
	minWorkspaceBytesSeeds   = int64(20) * bytesPerGiB
	minWorkspaceBytesRelease = int64(8) * bytesPerGiB
	gpgVerifyTimeout         = 30 * time.Second
)

// VerifyImageResult reports SHA-256 and optional GPG signature verification results.
type VerifyImageResult struct {
	ImagePath  string `json:"imagePath"`
	Sha256OK   bool   `json:"sha256OK"`
	Sha256File string `json:"sha256File,omitempty"`
	Sha256Msg  string `json:"sha256Msg"`
	GpgChecked bool   `json:"gpgChecked"`
	GpgOK      bool   `json:"gpgOK"`
	GpgFile    string `json:"gpgFile,omitempty"`
	GpgMsg     string `json:"gpgMsg,omitempty"`
	OK         bool   `json:"ok"`
}

func existingAncestor(path string) string {
	cur := filepath.Clean(strings.TrimSpace(path))
	if cur == "" || cur == "." {
		return ""
	}
	for {
		if _, err := os.Stat(cur); err == nil {
			return cur
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		cur = parent
	}
}

// CheckBuildDiskSpace returns non-blocking low-disk-space warnings for the
// selected pipeline stage across host Cache/Output dirs and cached workspace.img space.
func CheckBuildDiskSpace(cfg BuilderConfig) []string {
	sub := strings.TrimSpace(cfg.Subcommand)
	if sub == "" {
		sub = "all"
	}
	hostMin := minHostBytesSeedsAll
	wsMin := minWorkspaceBytesSeeds
	if sub == "images" || sub == "releases" {
		hostMin = minHostBytesImagesRel
		wsMin = minWorkspaceBytesRelease
	}

	var warnings []string
	seenDev := make(map[uint64]bool)
	for _, entry := range []struct {
		label string
		dir   string
	}{
		{"Cache Dir", cfg.CacheDir},
		{"Output Dir", cfg.OutputDir},
	} {
		probe := existingAncestor(entry.dir)
		if probe == "" {
			continue
		}
		var st unix.Stat_t
		if err := unix.Stat(probe, &st); err != nil {
			continue
		}
		if seenDev[uint64(st.Dev)] {
			continue
		}
		seenDev[uint64(st.Dev)] = true
		avail, err := filesystems.AvailableBytes(probe)
		if err != nil {
			continue
		}
		if avail < hostMin {
			availInt64 := int64(min(avail, uint64(math.MaxInt64)))
			warnings = append(warnings, fmt.Sprintf(
				"Low host free space for %s (%s): %s free (recommend at least %s for %q).",
				entry.label, probe, formatBytesHuman(availInt64), formatBytesHuman(int64(hostMin)), sub,
			))
		}
	}

	if sub != "images" && strings.TrimSpace(cfg.CacheDir) != "" {
		if space, ok := LoadWorkspaceSpaceCache(cfg.CacheDir); ok && space.FreeBytes < wsMin {
			warnings = append(warnings, fmt.Sprintf(
				"Low workspace.img free space: %s free of %s (recommend at least %s for %q; consider Grow Disk).",
				formatBytesHuman(space.FreeBytes), formatBytesHuman(space.TotalBytes), formatBytesHuman(wsMin), sub,
			))
		}
	}
	return warnings
}

func findDetachedSig(imagePath string) string {
	for _, ext := range []string{".asc", ".sig"} {
		cand := imagePath + ext
		if info, err := os.Lstat(cand); err == nil && info.Mode().IsRegular() {
			return cand
		}
	}
	return ""
}

func findPublicGPGKeys(localRepoPath string) []string {
	if strings.TrimSpace(localRepoPath) == "" {
		return nil
	}
	pubDir := filepath.Join(filepath.Clean(localRepoPath), "pubkeys")
	var keys []string
	_ = filepath.WalkDir(pubDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		if ext == ".asc" || ext == ".gpg" || ext == ".pgp" || ext == ".key" || ext == ".pub" {
			keys = append(keys, path)
		}
		return nil
	})
	return keys
}

func verifyDetachedGPG(ctx context.Context, imagePath, sigPath string, pubKeys []string) (ok bool, msg string) {
	gpgBin := findHostBinary("gpg")
	if gpgBin == "" {
		return false, "gpg not found in PATH"
	}
	homeDir, err := os.MkdirTemp("", "matrixos-gpg-verify-*")
	if err != nil {
		return false, fmt.Sprintf("failed to create temp gpg homedir: %v", err)
	}
	defer os.RemoveAll(homeDir)

	for _, key := range pubKeys {
		_ = exec.CommandContext(ctx, gpgBin, "--homedir", homeDir, "--batch", "--no-tty", "--import", "--", key).Run()
	}

	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, gpgBin, "--homedir", homeDir, "--batch", "--no-tty", "--no-auto-key-locate", "--keyserver-options", "no-auto-key-retrieve", "--verify", "--", sigPath, imagePath)
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = err.Error()
		}
		return false, fmt.Sprintf("GPG verification failed: %s", detail)
	}
	return true, fmt.Sprintf("GPG signature valid (%s)", filepath.Base(sigPath))
}

// VerifyImage checks imagePath against its .sha256 sidecar using the canonical
// filesystems.VerifySha256 helper and, when a .asc/.sig sidecar exists, verifies
// it with host gpg using an isolated temporary homedir populated from pubkeys/.
func VerifyImage(imagePath, localRepoPath string) VerifyImageResult {
	res := VerifyImageResult{ImagePath: imagePath}
	trimmed := strings.TrimSpace(imagePath)
	if trimmed == "" || strings.ContainsAny(trimmed, "\x00\r\n") || strings.HasPrefix(trimmed, "-") {
		res.Sha256Msg = "invalid image path"
		return res
	}
	sumPath := trimmed + ".sha256"
	if info, err := os.Lstat(sumPath); err != nil || !info.Mode().IsRegular() {
		res.Sha256Msg = fmt.Sprintf("missing sidecar: %s", filepath.Base(sumPath))
	} else {
		res.Sha256File = sumPath
		if err := filesystems.VerifySha256(trimmed, sumPath); err != nil {
			res.Sha256Msg = err.Error()
		} else {
			res.Sha256OK = true
			res.Sha256Msg = fmt.Sprintf("SHA-256 OK (%s)", filepath.Base(sumPath))
		}
	}

	if sigPath := findDetachedSig(trimmed); sigPath != "" {
		res.GpgChecked = true
		res.GpgFile = sigPath
		ctx, cancel := context.WithTimeout(context.Background(), gpgVerifyTimeout)
		defer cancel()
		keys := findPublicGPGKeys(localRepoPath)
		res.GpgOK, res.GpgMsg = verifyDetachedGPG(ctx, trimmed, sigPath, keys)
	}

	res.OK = res.Sha256OK && (!res.GpgChecked || res.GpgOK)
	return res
}

// CheckBuildDiskSpace exposes non-blocking disk pre-flight warnings to the frontend.
func (a *App) CheckBuildDiskSpace(cfg BuilderConfig) []string {
	return CheckBuildDiskSpace(cfg)
}

// VerifyImage verifies an image's .sha256 sidecar and optional detached GPG signature.
func (a *App) VerifyImage(imagePath, localRepoPath string) VerifyImageResult {
	return VerifyImage(imagePath, localRepoPath)
}
