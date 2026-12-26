package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"matrixos/vector/lib/filesystems"
	"matrixos/vector/lib/imager"
	"matrixos/vector/lib/ostree"
	"matrixos/vector/lib/releaser"
)

var (
	stage0CleanOrder = []string{"chroots", "releases", "ostree", "images", "logs"}
	hostCleanOrder   = []string{"host-images", "host-logs", "boot-cache"}

	exportedRawImageExts       = append(append([]string(nil), bootableImageExts...), ".img.zstd")
	exportedImageExtraSuffixes = []string{
		".img" + imager.PackagesFileExt, ".img" + imager.GpgPubKeyAscExt,
	}
)

// CleanupUsage summarizes reclaimable space in Stage 0 and host directories.
type CleanupUsage struct {
	WorkspaceExists    bool  `json:"workspaceExists"`
	WorkspaceAllocated int64 `json:"workspaceAllocated"`
	WorkspaceVirtual   int64 `json:"workspaceVirtual"`
	WorkspaceTotal     int64 `json:"workspaceTotal"`
	WorkspaceFree      int64 `json:"workspaceFree"`
	WorkspaceFreeExact bool  `json:"workspaceFreeExact"`
	HostImagesCount    int   `json:"hostImagesCount"`
	HostImagesBytes    int64 `json:"hostImagesBytes"`
	HostLogsCount      int   `json:"hostLogsCount"`
	HostLogsBytes      int64 `json:"hostLogsBytes"`
	BootCacheCount     int   `json:"bootCacheCount"`
	BootCacheBytes     int64 `json:"bootCacheBytes"`
}

// CleanRequest describes a selective cleanup action from the UI.
type CleanRequest struct {
	Config       BuilderConfig `json:"config"`
	Targets      []string      `json:"targets"`
	CleanChroots []string      `json:"cleanChroots,omitempty"`
	CleanImages  []string      `json:"cleanImages,omitempty"`
}

// CleanResult reports the outcome of a selective cleanup run.
type CleanResult struct {
	Success      bool     `json:"success"`
	Targets      []string `json:"targets"`
	Duration     string   `json:"duration"`
	LogFile      string   `json:"logFile,omitempty"`
	RemovedFiles int      `json:"removedFiles"`
	FreedBytes   int64    `json:"freedBytes"`
	Error        string   `json:"error,omitempty"`
}

func orderedSubset(selected map[string]bool, order []string) []string {
	var out []string
	for _, k := range order {
		if selected[k] {
			out = append(out, k)
		}
	}
	return out
}

// SplitCleanTargets validates, deduplicates, and splits cleanup targets into
// canonical Stage 0 workspace and host target slices.
func SplitCleanTargets(targets []string) (stage0Targets, hostTargets []string, err error) {
	if len(targets) == 0 {
		return nil, nil, errors.New("select at least one cleanup target")
	}
	s0Set := make(map[string]bool)
	hostSet := make(map[string]bool)
	for _, raw := range targets {
		t := strings.TrimSpace(raw)
		switch {
		case slices.Contains(stage0CleanOrder, t):
			s0Set[t] = true
		case slices.Contains(hostCleanOrder, t):
			hostSet[t] = true
		default:
			return nil, nil, fmt.Errorf("unknown cleanup target %q", raw)
		}
	}
	return orderedSubset(s0Set, stage0CleanOrder), orderedSubset(hostSet, hostCleanOrder), nil
}

func validateStage0CleanTargets(targets []string) ([]string, error) {
	s0, host, err := SplitCleanTargets(targets)
	if err != nil {
		return nil, err
	}
	if len(host) > 0 {
		return nil, fmt.Errorf("host cleanup target %q is not valid inside Stage 0", host[0])
	}
	if len(s0) == 0 {
		return nil, errors.New("select at least one Stage 0 cleanup target")
	}
	return s0, nil
}

func validateCleanItems(raw []string, itemLabel string, reject func(string) bool) ([]string, error) {
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		if hasControlChars(entry) {
			return nil, fmt.Errorf("invalid %s name %q for cleanup", itemLabel, entry)
		}
		name := strings.TrimSpace(entry)
		if !isValidChrootTarget(name) || (reject != nil && reject(name)) {
			return nil, fmt.Errorf("invalid %s name %q for cleanup", itemLabel, entry)
		}
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out, nil
}

func normalizeAndValidateCleanItems(s0Targets, raw []string, requiredTarget, fieldName, itemLabel string, reject func(string) bool) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if !slices.Contains(s0Targets, requiredTarget) {
		return nil, fmt.Errorf("%s is only valid when %s cleanup target is selected", fieldName, requiredTarget)
	}
	return validateCleanItems(raw, itemLabel, reject)
}

func isOstreeRootfsName(name string) bool {
	return strings.HasSuffix(name, releaser.OstreeRootfsSuffix)
}

// normalizeAndValidateCleanChroots is the single canonical validator for
// selective chroot cleanup across CLI, GUI, config validation, and runner.
func normalizeAndValidateCleanChroots(s0Targets, raw []string) ([]string, error) {
	return normalizeAndValidateCleanItems(s0Targets, raw, "chroots", "cleanChroots", "chroot", isOstreeRootfsName)
}

// normalizeAndValidateCleanImages is the single canonical validator for
// selective Stage 0 staged-image cleanup across CLI, GUI, config, and runner.
func normalizeAndValidateCleanImages(s0Targets, raw []string) ([]string, error) {
	return normalizeAndValidateCleanItems(s0Targets, raw, "images", "cleanImages", "staged image", nil)
}

func isExportedImageArtifact(name string) bool {
	if name == "" || name == "." || name == ".." || strings.ContainsRune(name, '/') {
		return false
	}
	for _, ext := range exportedImageExtraSuffixes {
		if strings.HasSuffix(name, ext) && len(name) > len(ext) {
			return true
		}
	}
	base := name
	if strings.HasSuffix(base, imager.Sha256Ext) {
		base = strings.TrimSuffix(base, imager.Sha256Ext)
	} else if strings.HasSuffix(base, ostree.GpgSignatureExt) {
		base = strings.TrimSuffix(base, ostree.GpgSignatureExt)
	}
	for _, ext := range exportedRawImageExts {
		if strings.HasSuffix(base, ext) && len(base) > len(ext) {
			return true
		}
	}
	return false
}

func isHostLogFile(name string) bool {
	return name != "" && !strings.ContainsRune(name, '/') && strings.HasSuffix(name, ".log") && len(name) > len(".log")
}

// validateSafeHostDir ensures dir is non-empty, non-root, and not a symlink.
// Returns exists=false without error when dir does not exist.
func validateSafeHostDir(dir string) (clean string, exists bool, err error) {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return "", false, nil
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", false, fmt.Errorf("invalid directory %q: %w", dir, err)
	}
	clean = filepath.Clean(abs)
	info, err := os.Lstat(clean)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return clean, false, nil
		}
		return "", false, fmt.Errorf("cannot stat directory %q: %w", clean, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", false, fmt.Errorf("refusing symlink directory %q", clean)
	}
	if !info.IsDir() {
		return "", false, fmt.Errorf("path is not a directory: %q", clean)
	}
	if err := filesystems.CheckDirIsRoot(clean); err != nil {
		return "", false, fmt.Errorf("refusing unsafe directory %q: %w", clean, err)
	}
	return clean, true, nil
}

func resolveExcludeInfo(excludePath string) (os.FileInfo, error) {
	trimmed := strings.TrimSpace(excludePath)
	if trimmed == "" {
		return nil, nil
	}
	info, err := os.Stat(trimmed)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("cannot stat excluded path %q: %w", trimmed, err)
	}
	return info, nil
}

func scanMatchingFiles(dir, excludePath string, match func(string) bool) (count int, total int64) {
	clean, exists, err := validateSafeHostDir(dir)
	if err != nil || !exists {
		return 0, 0
	}
	excludeInfo, err := resolveExcludeInfo(excludePath)
	if err != nil {
		return 0, 0
	}
	entries, err := os.ReadDir(clean)
	if err != nil {
		return 0, 0
	}
	for _, e := range entries {
		if !match(e.Name()) {
			continue
		}
		info, err := os.Lstat(filepath.Join(clean, e.Name()))
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if excludeInfo != nil && os.SameFile(info, excludeInfo) {
			continue
		}
		count++
		total += info.Size()
	}
	return count, total
}

func workspaceExcludePath(cacheDir string) string {
	trimmed := strings.TrimSpace(cacheDir)
	if trimmed == "" {
		return ""
	}
	return filepath.Join(trimmed, "workspace.img")
}

func fileAllocatedBytes(info os.FileInfo) int64 {
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Blocks > 0 {
		return st.Blocks * 512
	}
	return 0
}

func isBootCacheKeyHex(s string) bool {
	if len(s) != bootCacheKeyHexLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func isBootCacheFile(name string) bool {
	if strings.HasSuffix(name, ".img") {
		return isBootCacheKeyHex(strings.TrimSuffix(name, ".img")) || strings.HasPrefix(name, bootCacheTempPrefix)
	}
	if strings.HasSuffix(name, bootCacheMetaSuffix) {
		return isBootCacheKeyHex(strings.TrimSuffix(name, bootCacheMetaSuffix))
	}
	return strings.HasPrefix(name, jsonCacheTempPrefix) && strings.HasSuffix(name, jsonCacheTempSuffix)
}

func scanBootCacheUsage(dir string) (count int, allocBytes int64) {
	clean, exists, err := validateSafeHostDir(dir)
	if err != nil || !exists {
		return 0, 0
	}
	entries, err := os.ReadDir(clean)
	if err != nil {
		return 0, 0
	}
	for _, e := range entries {
		name := e.Name()
		if !isBootCacheFile(name) {
			continue
		}
		info, err := os.Lstat(filepath.Join(clean, name))
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if strings.HasSuffix(name, ".img") && isBootCacheKeyHex(strings.TrimSuffix(name, ".img")) {
			count++
		}
		allocBytes += fileAllocatedBytes(info)
	}
	return count, allocBytes
}

// InspectCleanupUsage computes current reclaimable usage for the Cleanup UI.
func InspectCleanupUsage(cacheDir, outputDir string) CleanupUsage {
	var u CleanupUsage
	if cleanCache, exists, err := validateSafeHostDir(cacheDir); err == nil && exists {
		wsPath := filepath.Join(cleanCache, "workspace.img")
		if info, err := os.Lstat(wsPath); err == nil && info.Mode().IsRegular() {
			u.WorkspaceExists = true
			u.WorkspaceVirtual = info.Size()
			u.WorkspaceAllocated = fileAllocatedBytes(info)
			if space, ok := LoadWorkspaceSpaceCache(cleanCache); ok && space.TotalBytes <= u.WorkspaceVirtual {
				u.WorkspaceTotal = space.TotalBytes
				u.WorkspaceFree = space.FreeBytes
				u.WorkspaceFreeExact = true
			} else {
				u.WorkspaceTotal = u.WorkspaceVirtual
				u.WorkspaceFree = max(u.WorkspaceVirtual-u.WorkspaceAllocated, 0)
			}
		}
		u.HostLogsCount, u.HostLogsBytes = scanMatchingFiles(filepath.Join(cleanCache, "logs"), "", isHostLogFile)
		u.BootCacheCount, u.BootCacheBytes = scanBootCacheUsage(filepath.Join(cleanCache, bootCacheDirName))
	}
	u.HostImagesCount, u.HostImagesBytes = scanMatchingFiles(outputDir, workspaceExcludePath(cacheDir), isExportedImageArtifact)
	return u
}

func emitCleanLine(onLine func(string), msg string) {
	if onLine != nil {
		onLine(msg)
	}
}

func removeMatchingFiles(dir, label, excludePath string, match func(string) bool, useAllocated bool, onLine func(string)) (int, int64, error) {
	clean, exists, err := validateSafeHostDir(dir)
	if err != nil {
		return 0, 0, err
	}
	if !exists {
		emitCleanLine(onLine, fmt.Sprintf("[host] No %s directory at %s; nothing to clean.", label, dir))
		return 0, 0, nil
	}
	entries, err := os.ReadDir(clean)
	if err != nil {
		return 0, 0, fmt.Errorf("failed to read %s directory %s: %w", label, clean, err)
	}
	excludeInfo, err := resolveExcludeInfo(excludePath)
	if err != nil {
		return 0, 0, err
	}
	removed := 0
	var freed int64
	for _, e := range entries {
		if !match(e.Name()) {
			continue
		}
		full := filepath.Join(clean, e.Name())
		info, err := os.Lstat(full)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return removed, freed, fmt.Errorf("failed to stat %s: %w", full, err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if excludeInfo != nil && os.SameFile(info, excludeInfo) {
			continue
		}
		if err := os.Remove(full); err != nil {
			return removed, freed, fmt.Errorf("failed to remove %s: %w", full, err)
		}
		sz := info.Size()
		if useAllocated {
			sz = fileAllocatedBytes(info)
		}
		removed++
		freed += sz
		emitCleanLine(onLine, fmt.Sprintf("[host] Removed %s (%d bytes)", full, sz))
	}
	if removed == 0 {
		emitCleanLine(onLine, fmt.Sprintf("[host] No matching %s files in %s.", label, clean))
	} else {
		emitCleanLine(onLine, fmt.Sprintf("[host] Cleaned %d %s file(s) from %s.", removed, label, clean))
	}
	return removed, freed, nil
}

func cleanCacheSubdir(cacheDir, sub, label, excludePath string, match func(string) bool, useAllocated bool, onLine func(string)) (int, int64, error) {
	if strings.TrimSpace(cacheDir) == "" {
		return 0, 0, errors.New("cacheDir cannot be empty")
	}
	cleanCache, exists, verr := validateSafeHostDir(cacheDir)
	if verr != nil {
		return 0, 0, verr
	}
	targetDir := filepath.Join(cleanCache, sub)
	if !exists {
		emitCleanLine(onLine, fmt.Sprintf("[host] No %s directory at %s; nothing to clean.", label, targetDir))
		return 0, 0, nil
	}
	return removeMatchingFiles(targetDir, label, excludePath, match, useAllocated, onLine)
}

// CleanHostTargets safely removes selected host-side artifacts without touching
// unrelated files, symlinks, subdirectories, or seeder caches.
func CleanHostTargets(cacheDir, outputDir string, hostTargets []string, excludeLogPath string, onLine func(string)) (int, int64, error) {
	if len(hostTargets) == 0 {
		return 0, 0, nil
	}
	s0, ordered, err := SplitCleanTargets(hostTargets)
	if err != nil {
		return 0, 0, err
	}
	if len(s0) > 0 {
		return 0, 0, fmt.Errorf("Stage 0 cleanup target %q is not a host target", s0[0])
	}
	var totalRemoved int
	var totalFreed int64
	for _, target := range ordered {
		var (
			n int
			b int64
		)
		switch target {
		case "host-images":
			if strings.TrimSpace(outputDir) == "" {
				return totalRemoved, totalFreed, errors.New("outputDir cannot be empty")
			}
			n, b, err = removeMatchingFiles(outputDir, "exported image", workspaceExcludePath(cacheDir), isExportedImageArtifact, false, onLine)
		case "boot-cache":
			n, b, err = cleanCacheSubdir(cacheDir, bootCacheDirName, "boot cache", "", isBootCacheFile, true, onLine)
		case "host-logs":
			n, b, err = cleanCacheSubdir(cacheDir, "logs", "host log", excludeLogPath, isHostLogFile, false, onLine)
		}
		totalRemoved += n
		totalFreed += b
		if err != nil {
			return totalRemoved, totalFreed, err
		}
	}
	return totalRemoved, totalFreed, nil
}
