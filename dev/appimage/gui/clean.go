package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"matrixos/vector/lib/filesystems"
	"matrixos/vector/lib/imager"
	"matrixos/vector/lib/ostree"
	"matrixos/vector/lib/releaser"
	"matrixos/vector/lib/runner"
)

var (
	stage0CleanOrder = []string{"chroots", "releases", "ostree", "images", "logs"}
	hostCleanOrder   = []string{"host-images", "host-logs", "boot-cache", "host-binpkgs", "host-distfiles", "host-downloads"}

	cleanNeedsUserNS = runner.NeedsUserNS
	cleanUserNSRun   = runner.UserNSRun

	exportedRawImageExts       = append(append([]string(nil), bootableImageExts...), ".img.zstd")
	exportedImageExtraSuffixes = []string{
		".img" + imager.PackagesFileExt, ".img" + imager.GpgPubKeyAscExt,
	}
)

// CleanupUsage summarizes reclaimable space in Stage 0 and host directories.
type CleanupUsage struct {
	WorkspaceExists    bool   `json:"workspaceExists"`
	WorkspaceAllocated int64  `json:"workspaceAllocated"`
	WorkspaceVirtual   int64  `json:"workspaceVirtual"`
	WorkspaceTotal     int64  `json:"workspaceTotal"`
	WorkspaceFree      int64  `json:"workspaceFree"`
	WorkspaceFreeExact bool   `json:"workspaceFreeExact"`
	HostImagesCount    int    `json:"hostImagesCount"`
	HostImagesBytes    int64  `json:"hostImagesBytes"`
	HostLogsCount      int    `json:"hostLogsCount"`
	HostLogsBytes      int64  `json:"hostLogsBytes"`
	BootCacheCount     int    `json:"bootCacheCount"`
	BootCacheBytes     int64  `json:"bootCacheBytes"`
	BinpkgsPath        string `json:"binpkgsPath"`
	BinpkgsCount       int    `json:"binpkgsCount"`
	BinpkgsBytes       int64  `json:"binpkgsBytes"`
	BinpkgsError       string `json:"binpkgsError,omitempty"`
	DistfilesPath      string `json:"distfilesPath"`
	DistfilesCount     int    `json:"distfilesCount"`
	DistfilesBytes     int64  `json:"distfilesBytes"`
	DistfilesError     string `json:"distfilesError,omitempty"`
	DownloadsPath      string `json:"downloadsPath"`
	DownloadsCount     int    `json:"downloadsCount"`
	DownloadsBytes     int64  `json:"downloadsBytes"`
	DownloadsError     string `json:"downloadsError,omitempty"`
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

func estimateWorkspaceFree(space WorkspaceSpace, currentAllocated int64) int64 {
	if currentAllocated > space.HostAllocatedBytes {
		usedDelta := currentAllocated - space.HostAllocatedBytes
		if usedDelta >= space.FreeBytes {
			return 0
		}
		return space.FreeBytes - usedDelta
	}
	freedDelta := space.HostAllocatedBytes - currentAllocated
	if freedDelta >= space.TotalBytes-space.FreeBytes {
		return space.TotalBytes
	}
	return space.FreeBytes + freedDelta
}

var protectedRepoDirs = []string{"conf", "vector", "build", "release", "image", "dev", "pubkeys", "ostree", "logs", "locks", ".git", "private"}

func validateNoSymlinkUnder(base, target string) error {
	cleanBase := filepath.Clean(base)
	cleanTarget := filepath.Clean(target)
	rel, err := filepath.Rel(cleanBase, cleanTarget)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("path %q is outside %q", cleanTarget, cleanBase)
	}
	if rel == "." {
		return nil
	}
	cur := cleanBase
	for _, seg := range strings.Split(rel, string(filepath.Separator)) {
		if seg == "" || seg == "." {
			continue
		}
		cur = filepath.Join(cur, seg)
		info, err := os.Lstat(cur)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("cannot stat path component %q: %w", cur, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing symlink path component %q", cur)
		}
	}
	return nil
}

func validateCacheLayoutForClean(cacheDir, outputDir, localRepoPath string) (seederCacheLayout, string, bool, error) {
	if _, _, err := validateSafeHostDir(localRepoPath); err != nil {
		return seederCacheLayout{}, "", false, err
	}
	cleanCache, cacheExists, err := validateSafeHostDir(cacheDir)
	if err != nil {
		return seederCacheLayout{}, "", false, err
	}
	if _, _, err := validateSafeHostDir(outputDir); err != nil {
		return seederCacheLayout{}, "", false, err
	}
	layout, err := resolveHostSeederCacheLayout(cleanCache, localRepoPath, true)
	if err != nil {
		return seederCacheLayout{}, "", false, err
	}
	return layout, cleanCache, cacheExists, nil
}

func validateCacheTargetSafeForClean(layout seederCacheLayout, targetDir, cacheDir, outputDir string) (string, bool, error) {
	if strings.TrimSpace(targetDir) == "" {
		return "", false, errors.New("cache directory cannot be empty")
	}
	if layout.baseDir != "" {
		cleanBase, baseExists, berr := validateSafeHostDir(layout.baseDir)
		if berr != nil {
			return "", false, berr
		}
		if baseExists {
			if err := validateNoSymlinkUnder(cleanBase, targetDir); err != nil {
				return "", false, err
			}
		}
	}
	cleanCache, _, cerr := validateSafeHostDir(cacheDir)
	if cerr != nil {
		return "", false, cerr
	}
	cleanOut, _, oerr := validateSafeHostDir(outputDir)
	if oerr != nil {
		return "", false, oerr
	}
	cleanTarget, exists, err := validateSafeHostDir(targetDir)
	if err != nil {
		return "", false, err
	}
	realTarget, err := filesystems.CanonicalPathStrict(cleanTarget)
	if err != nil {
		return "", false, fmt.Errorf("cannot resolve cache path %q: %w", cleanTarget, err)
	}
	if cleanCache != "" {
		realCache, rerr := filesystems.CanonicalPathStrict(cleanCache)
		if rerr != nil {
			return "", false, fmt.Errorf("cannot resolve cacheDir %q: %w", cleanCache, rerr)
		}
		if realTarget == realCache || isWithinDir(realCache, realTarget) || (layout.isRepoBase && isWithinDir(realTarget, realCache)) {
			return "", false, fmt.Errorf("refusing cache path %q overlapping cacheDir %q", cleanTarget, cleanCache)
		}
	}
	if cleanOut != "" {
		realOut, rerr := filesystems.CanonicalPathStrict(cleanOut)
		if rerr != nil {
			return "", false, fmt.Errorf("cannot resolve outputDir %q: %w", cleanOut, rerr)
		}
		if realTarget == realOut || isWithinDir(realOut, realTarget) || isWithinDir(realTarget, realOut) {
			return "", false, fmt.Errorf("refusing cache path %q overlapping outputDir %q", cleanTarget, cleanOut)
		}
	}
	if layout.isRepoBase && layout.baseDir != "" {
		cleanBase := filepath.Clean(layout.baseDir)
		realBase, rerr := filesystems.CanonicalPathStrict(cleanBase)
		if rerr != nil {
			return "", false, fmt.Errorf("cannot resolve repo root %q: %w", cleanBase, rerr)
		}
		if realTarget == realBase {
			return "", false, fmt.Errorf("refusing cache path equal to repo root %q", cleanBase)
		}
		for _, top := range protectedRepoDirs {
			protected := filepath.Join(realBase, top)
			if isWithinDir(realTarget, protected) || isWithinDir(protected, realTarget) {
				return "", false, fmt.Errorf("refusing cache path %q overlapping protected repo directory %q", cleanTarget, protected)
			}
		}
		for _, cfgProt := range layout.protectedPaths {
			realProt, perr := filesystems.CanonicalPathStrict(cfgProt)
			if perr != nil {
				return "", false, fmt.Errorf("cannot resolve protected path %q: %w", cfgProt, perr)
			}
			if isWithinDir(realTarget, realProt) || isWithinDir(realProt, realTarget) {
				return "", false, fmt.Errorf("refusing cache path %q overlapping configured protected path %q", cleanTarget, cfgProt)
			}
		}
		if layout.artifactsRoot != "" {
			realArt, aerr := filesystems.CanonicalPathStrict(filepath.Clean(layout.artifactsRoot))
			if aerr != nil {
				return "", false, fmt.Errorf("cannot resolve ArtifactsRoot %q: %w", layout.artifactsRoot, aerr)
			}
			for _, p := range []string{realArt, filepath.Join(realArt, "seeder")} {
				if realTarget == p || isWithinDir(p, realTarget) {
					return "", false, fmt.Errorf("refusing cache path %q overlapping protected artifacts directory %q", cleanTarget, p)
				}
			}
			for _, rel := range []string{
				"ostree",
				"ostree-gpg-private",
				"releases",
				"mounts",
				filepath.Join("seeder", "chroots"),
				filepath.Join("seeder", "repos"),
				filepath.Join("seeder", "gpg-keys"),
			} {
				p := filepath.Join(realArt, rel)
				if isWithinDir(realTarget, p) || isWithinDir(p, realTarget) {
					return "", false, fmt.Errorf("refusing cache path %q overlapping protected artifacts directory %q", cleanTarget, p)
				}
			}
		}
	}
	return cleanTarget, exists, nil
}

func scanDirTreeUsage(dir, excludePath string) (count int, total int64, partialErr string) {
	clean, exists, err := validateSafeHostDir(dir)
	if err != nil {
		return 0, 0, err.Error()
	}
	if !exists {
		return 0, 0, ""
	}
	excludeInfo, err := resolveExcludeInfo(excludePath)
	if err != nil {
		return 0, 0, err.Error()
	}
	_ = filepath.WalkDir(clean, func(_ string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if partialErr == "" {
				partialErr = walkErr.Error()
			}
			if d != nil && d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 || d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			if partialErr == "" {
				partialErr = err.Error()
			}
			return nil
		}
		if excludeInfo != nil && os.SameFile(info, excludeInfo) {
			return nil
		}
		count++
		total += info.Size()
		return nil
	})
	return count, total, partialErr
}

func inspectOneSeederCache(layout seederCacheLayout, targetDir, cacheDir, outputDir, wsExclude string) (path string, count int, total int64, errMsg string) {
	clean, _, err := validateCacheTargetSafeForClean(layout, targetDir, cacheDir, outputDir)
	if err != nil {
		return "", 0, 0, err.Error()
	}
	count, total, errMsg = scanDirTreeUsage(clean, wsExclude)
	return clean, count, total, errMsg
}

// InspectCleanupUsage computes current reclaimable usage for the Cleanup UI.
func InspectCleanupUsage(cacheDir, outputDir, localRepoPath string) CleanupUsage {
	var u CleanupUsage
	wsExclude := workspaceExcludePath(cacheDir)
	if cleanCache, exists, err := validateSafeHostDir(cacheDir); err == nil && exists {
		if _, info, err := statRegularWorkspace(cleanCache); err == nil {
			u.WorkspaceExists = true
			u.WorkspaceVirtual = info.Size()
			u.WorkspaceAllocated = fileAllocatedBytes(info)
			if space, ok := LoadWorkspaceSpaceCache(cleanCache); ok && space.TotalBytes <= u.WorkspaceVirtual {
				u.WorkspaceTotal = space.TotalBytes
				if space.HasHostAllocated && u.WorkspaceAllocated != space.HostAllocatedBytes {
					u.WorkspaceFree = estimateWorkspaceFree(space, u.WorkspaceAllocated)
					u.WorkspaceFreeExact = false
				} else {
					u.WorkspaceFree = space.FreeBytes
					u.WorkspaceFreeExact = true
				}
			} else {
				u.WorkspaceTotal = u.WorkspaceVirtual
				u.WorkspaceFree = max(u.WorkspaceVirtual-u.WorkspaceAllocated, 0)
			}
		}
		u.HostLogsCount, u.HostLogsBytes = scanMatchingFiles(filepath.Join(cleanCache, "logs"), "", isHostLogFile)
		u.BootCacheCount, u.BootCacheBytes = scanBootCacheUsage(filepath.Join(cleanCache, bootCacheDirName))
	}
	u.HostImagesCount, u.HostImagesBytes = scanMatchingFiles(outputDir, wsExclude, isExportedImageArtifact)
	layout, _, _, err := validateCacheLayoutForClean(cacheDir, outputDir, localRepoPath)
	if err != nil {
		msg := err.Error()
		u.BinpkgsError, u.DistfilesError, u.DownloadsError = msg, msg, msg
		return u
	}
	if layout.binpkgs != "" {
		u.BinpkgsPath, u.BinpkgsCount, u.BinpkgsBytes, u.BinpkgsError = inspectOneSeederCache(layout, layout.binpkgs, cacheDir, outputDir, wsExclude)
	}
	if layout.distfiles != "" {
		u.DistfilesPath, u.DistfilesCount, u.DistfilesBytes, u.DistfilesError = inspectOneSeederCache(layout, layout.distfiles, cacheDir, outputDir, wsExclude)
	}
	if layout.downloads != "" {
		u.DownloadsPath, u.DownloadsCount, u.DownloadsBytes, u.DownloadsError = inspectOneSeederCache(layout, layout.downloads, cacheDir, outputDir, wsExclude)
	}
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

func sameDevice(a, b os.FileInfo) bool {
	sa, okA := a.Sys().(*syscall.Stat_t)
	sb, okB := b.Sys().(*syscall.Stat_t)
	return okA && okB && sa.Dev == sb.Dev
}

func chmodWritablePreservingMode(dir string) func() {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return func() {}
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		_ = unix.Close(fd)
		return func() {}
	}
	orig := st.Mode & 0o7777
	target := orig | 0o700
	if target == orig {
		_ = unix.Close(fd)
		return func() {}
	}
	if err := unix.Fchmod(fd, target); err != nil {
		_ = unix.Close(fd)
		return func() {}
	}
	return func() {
		_ = unix.Fchmod(fd, orig)
		_ = unix.Close(fd)
	}
}

func removeWithUserNS(path, excludePath string, excludeInfo os.FileInfo) error {
	if excludeInfo != nil {
		if excludePath == "" {
			return fmt.Errorf("refusing userns remove of %s: missing excludePath", path)
		}
		info, err := os.Lstat(path)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("failed to stat %s before userns remove: %w", path, err)
		}
		if info.IsDir() && sameDevice(info, excludeInfo) {
			return cleanUserNSRun(&runner.Cmd{
				Name: "sh",
				Args: []string{
					"-c",
					`if ! out="$(find "$1" -xdev -samefile "$2" -print -quit)" || [ -n "$out" ]; then exit 42; fi; exec rm -rf --one-file-system -- "$1"`,
					"_",
					path,
					excludePath,
				},
			})
		}
	}
	return cleanUserNSRun(&runner.Cmd{
		Name: "rm",
		Args: []string{"-rf", "--one-file-system", "--", path},
	})
}

func removeEntrySafe(ctx context.Context, parentDir, name, excludePath string, excludeInfo, rootInfo os.FileInfo, ensureParentWritable func()) (int, int64, bool, error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, false, err
	}
	full := filepath.Join(parentDir, name)
	info, err := os.Lstat(full)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, 0, false, nil
		}
		return 0, 0, false, fmt.Errorf("failed to stat %s: %w", full, err)
	}
	if excludeInfo != nil && os.SameFile(info, excludeInfo) {
		return 0, 0, true, nil
	}
	if info.IsDir() {
		if rootInfo != nil && !sameDevice(info, rootInfo) {
			return 0, 0, false, fmt.Errorf("refusing to cross filesystem boundary at %s", full)
		}
		return removeSubtreeSafe(ctx, full, excludePath, excludeInfo, rootInfo, ensureParentWritable)
	}
	err = os.Remove(full)
	if err != nil && errors.Is(err, os.ErrPermission) && ensureParentWritable != nil {
		ensureParentWritable()
		err = os.Remove(full)
	}
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, 0, false, nil
		}
		if errors.Is(err, os.ErrPermission) && cleanNeedsUserNS() {
			if uerr := removeWithUserNS(full, excludePath, excludeInfo); uerr != nil {
				return 0, 0, false, fmt.Errorf("failed to remove %s: %w", full, uerr)
			}
		} else {
			return 0, 0, false, fmt.Errorf("failed to remove %s: %w", full, err)
		}
	}
	if info.Mode().IsRegular() {
		return 1, info.Size(), false, nil
	}
	return 1, 0, false, nil
}

func removeSubtreeSafe(ctx context.Context, dirPath, excludePath string, excludeInfo, rootInfo os.FileInfo, ensureParentWritable func()) (int, int64, bool, error) {
	if err := ctx.Err(); err != nil {
		return 0, 0, false, err
	}
	selfRelaxed := false
	restoreSelf := func() {}
	defer func() { restoreSelf() }()
	ensureSelfWritable := func() {
		if !selfRelaxed {
			selfRelaxed = true
			restoreSelf = chmodWritablePreservingMode(dirPath)
		}
	}
	entries, err := os.ReadDir(dirPath)
	if err != nil && errors.Is(err, os.ErrPermission) {
		ensureSelfWritable()
		entries, err = os.ReadDir(dirPath)
	}
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, 0, false, nil
		}
		if errors.Is(err, os.ErrPermission) && cleanNeedsUserNS() {
			if uerr := removeWithUserNS(dirPath, excludePath, excludeInfo); uerr != nil {
				return 0, 0, false, fmt.Errorf("failed to remove %s: %w", dirPath, uerr)
			}
			return 1, 0, false, nil
		}
		return 0, 0, false, fmt.Errorf("failed to read directory %s: %w", dirPath, err)
	}
	removed := 0
	var freed int64
	skipped := false
	for _, e := range entries {
		n, b, sk, rerr := removeEntrySafe(ctx, dirPath, e.Name(), excludePath, excludeInfo, rootInfo, ensureSelfWritable)
		removed += n
		freed += b
		if sk {
			skipped = true
		}
		if rerr != nil {
			return removed, freed, skipped, rerr
		}
	}
	if skipped {
		return removed, freed, true, nil
	}
	err = os.Remove(dirPath)
	if err != nil && errors.Is(err, os.ErrPermission) && ensureParentWritable != nil {
		ensureParentWritable()
		err = os.Remove(dirPath)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		if errors.Is(err, os.ErrPermission) && cleanNeedsUserNS() {
			if uerr := removeWithUserNS(dirPath, excludePath, excludeInfo); uerr != nil {
				return removed, freed, false, fmt.Errorf("failed to remove directory %s: %w", dirPath, uerr)
			}
		} else {
			return removed, freed, false, fmt.Errorf("failed to remove directory %s: %w", dirPath, err)
		}
	}
	return removed, freed, false, nil
}

func cleanDirContents(ctx context.Context, layout seederCacheLayout, dir, label, cacheDir, outputDir, excludePath string, onLine func(string)) (int, int64, error) {
	clean, exists, err := validateCacheTargetSafeForClean(layout, dir, cacheDir, outputDir)
	if err != nil {
		return 0, 0, err
	}
	if !exists {
		emitCleanLine(onLine, fmt.Sprintf("[host] No %s directory at %s; nothing to clean.", label, dir))
		return 0, 0, nil
	}
	if err := filesystems.CheckActiveMounts(clean); err != nil {
		return 0, 0, fmt.Errorf("refusing to clean %s cache %s: %w", label, clean, err)
	}
	rootInfo, err := os.Lstat(clean)
	if err != nil {
		return 0, 0, fmt.Errorf("failed to stat %s directory %s: %w", label, clean, err)
	}
	excludeInfo, err := resolveExcludeInfo(excludePath)
	if err != nil {
		return 0, 0, err
	}
	entries, err := os.ReadDir(clean)
	if err != nil {
		return 0, 0, fmt.Errorf("failed to read %s directory %s: %w", label, clean, err)
	}
	relaxed := false
	restore := func() {}
	ensureWritable := func() {
		if !relaxed {
			relaxed = true
			restore = chmodWritablePreservingMode(clean)
		}
	}
	defer func() { restore() }()
	removed := 0
	var freed int64
	for _, e := range entries {
		n, b, _, rerr := removeEntrySafe(ctx, clean, e.Name(), excludePath, excludeInfo, rootInfo, ensureWritable)
		removed += n
		freed += b
		if rerr != nil {
			return removed, freed, rerr
		}
	}
	if removed == 0 {
		emitCleanLine(onLine, fmt.Sprintf("[host] No files in %s cache (%s).", label, clean))
	} else {
		emitCleanLine(onLine, fmt.Sprintf("[host] Cleaned %d %s file(s) (%d bytes) from %s.", removed, label, freed, clean))
	}
	return removed, freed, nil
}

func cleanHostTargetsWithCtx(ctx context.Context, cacheDir, outputDir, localRepoPath string, hostTargets []string, excludeLogPath string, onLine func(string)) (int, int64, error) {
	if len(hostTargets) == 0 {
		return 0, 0, nil
	}
	if hasControlChars(cacheDir) || hasControlChars(outputDir) || hasControlChars(localRepoPath) {
		return 0, 0, errors.New("path contains forbidden control character")
	}
	s0, ordered, err := SplitCleanTargets(hostTargets)
	if err != nil {
		return 0, 0, err
	}
	if len(s0) > 0 {
		return 0, 0, fmt.Errorf("Stage 0 cleanup target %q is not a host target", s0[0])
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var (
		layout seederCacheLayout
		wsLock *os.File
	)
	needSeederCaches := slices.Contains(ordered, "host-binpkgs") ||
		slices.Contains(ordered, "host-distfiles") ||
		slices.Contains(ordered, "host-downloads")
	if needSeederCaches {
		var (
			cleanCache  string
			cacheExists bool
		)
		layout, cleanCache, cacheExists, err = validateCacheLayoutForClean(cacheDir, outputDir, localRepoPath)
		if err != nil {
			return 0, 0, err
		}
		if cacheExists {
			wsLock, err = acquireWorkspaceLock(cleanCache)
			if err != nil {
				return 0, 0, err
			}
			defer func() { _ = wsLock.Close() }()
		}
	}
	wsExclude := workspaceExcludePath(cacheDir)
	var totalRemoved int
	var totalFreed int64
	for _, target := range ordered {
		if err := ctx.Err(); err != nil {
			return totalRemoved, totalFreed, err
		}
		var (
			n int
			b int64
		)
		switch target {
		case "host-images":
			if strings.TrimSpace(outputDir) == "" {
				return totalRemoved, totalFreed, errors.New("outputDir cannot be empty")
			}
			n, b, err = removeMatchingFiles(outputDir, "exported image", wsExclude, isExportedImageArtifact, false, onLine)
		case "boot-cache":
			n, b, err = cleanCacheSubdir(cacheDir, bootCacheDirName, "boot cache", "", isBootCacheFile, true, onLine)
		case "host-logs":
			n, b, err = cleanCacheSubdir(cacheDir, "logs", "host log", excludeLogPath, isHostLogFile, false, onLine)
		case "host-binpkgs":
			n, b, err = cleanDirContents(ctx, layout, layout.binpkgs, "binpkgs", cacheDir, outputDir, wsExclude, onLine)
		case "host-distfiles":
			n, b, err = cleanDirContents(ctx, layout, layout.distfiles, "distfiles", cacheDir, outputDir, wsExclude, onLine)
		case "host-downloads":
			n, b, err = cleanDirContents(ctx, layout, layout.downloads, "downloads", cacheDir, outputDir, wsExclude, onLine)
		}
		totalRemoved += n
		totalFreed += b
		if err != nil {
			return totalRemoved, totalFreed, err
		}
	}
	return totalRemoved, totalFreed, nil
}

// CleanHostTargets safely removes selected host-side artifacts without touching
// unrelated files, symlinks, subdirectories, or unselected seeder caches.
func CleanHostTargets(cacheDir, outputDir, localRepoPath string, hostTargets []string, excludeLogPath string, onLine func(string)) (int, int64, error) {
	return cleanHostTargetsWithCtx(context.Background(), cacheDir, outputDir, localRepoPath, hostTargets, excludeLogPath, onLine)
}
