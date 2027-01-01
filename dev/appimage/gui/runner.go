package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"matrixos/vector/lib/config"
	"matrixos/vector/lib/filesystems"
	"matrixos/vector/lib/imager"
)

const stage0ExitPrefix = "__MATRIXOS_STAGE0_EXIT="

// AssetPaths locates Stage 0 kernel, initrd, squashfs, OVMF firmware, and QEMU binaries.
type AssetPaths struct {
	AssetsDir  string `json:"assetsDir"`
	RepoDir    string `json:"repoDir"`
	Kernel     string `json:"kernel"`
	Initrd     string `json:"initrd"`
	Rootfs     string `json:"rootfs"`
	OVMFCode   string `json:"ovmfCode"`
	OVMFVars   string `json:"ovmfVars"`
	QemuBin    string `json:"qemuBin"`
	QemuImgBin string `json:"qemuImgBin"`
}

// PreflightResult summarizes host readiness without requiring any host edits.
type PreflightResult struct {
	KVMAvailable      bool     `json:"kvmAvailable"`
	KVMDetail         string   `json:"kvmDetail"`
	QemuFound         bool     `json:"qemuFound"`
	QemuPath          string   `json:"qemuPath"`
	QemuImgFound      bool     `json:"qemuImgFound"`
	QemuImgPath       string   `json:"qemuImgPath"`
	ZstdFound         bool     `json:"zstdFound"`
	QemuInstallHint   string   `json:"qemuInstallHint,omitempty"`
	SwtpmAvailable    bool     `json:"swtpmAvailable"`
	SwtpmPath         string   `json:"swtpmPath"`
	BridgeHelperPath  string   `json:"bridgeHelperPath"`
	AssetsReady       bool     `json:"assetsReady"`
	AssetsDir         string   `json:"assetsDir"`
	HostCPUs          int      `json:"hostCPUs"`
	HostRAMGiB        int      `json:"hostRAMGiB"`
	HostAvailRAMGiB   int      `json:"hostAvailRAMGiB"`
	HostHasAvailRAM   bool     `json:"hostHasAvailRAM"`
	HostCPUFlagsKnown bool     `json:"hostCPUFlagsKnown"`
	HostHasAVX2       bool     `json:"hostHasAVX2"`
	HostHasAVX512F    bool     `json:"hostHasAVX512F"`
	Warnings          []string `json:"warnings"`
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
	CustomDir     string
	BinpkgsDir    string
	DistfilesDir  string
	DownloadsDir  string
	MemoryGiB     int
	CPUs          int
	DiskCacheMode string
	UseKVM        bool
	Interactive   bool
	ShellSocket   string
}

// ResolveAssets locates Stage 0 images, bundled OVMF firmware, and host QEMU binaries.
func ResolveAssets() AssetPaths {
	assetsDir := os.Getenv("MATRIXOS_APPIMAGE_ASSETS")
	if assetsDir == "" {
		if appDir := os.Getenv("APPDIR"); appDir != "" {
			assetsDir = filepath.Join(appDir, "usr", "share", "matrixos-builder")
		} else if exe, err := os.Executable(); err == nil {
			assetsDir = filepath.Clean(filepath.Join(filepath.Dir(exe), "..", "share", "matrixos-builder"))
		}
	}

	repoDir := ""
	if assetsDir != "" {
		repoDir = filepath.Join(assetsDir, "repo")
	}

	return AssetPaths{
		AssetsDir:  assetsDir,
		RepoDir:    repoDir,
		Kernel:     filepath.Join(assetsDir, "vmlinuz"),
		Initrd:     filepath.Join(assetsDir, "initrd.img"),
		Rootfs:     filepath.Join(assetsDir, "rootfs.squashfs"),
		OVMFCode:   filepath.Join(assetsDir, "ovmf", "OVMF_CODE.fd"),
		OVMFVars:   filepath.Join(assetsDir, "ovmf", "OVMF_VARS.fd"),
		QemuBin:    findHostBinary("qemu-system-x86_64"),
		QemuImgBin: findHostBinary("qemu-img"),
	}
}

func parseMeminfoGiB(data string) (totalGiB, availGiB int, hasAvail bool) {
	for _, line := range strings.Split(data, "\n") {
		var dst *int
		isAvail := false
		switch {
		case strings.HasPrefix(line, "MemTotal:"):
			dst = &totalGiB
		case strings.HasPrefix(line, "MemAvailable:"):
			dst = &availGiB
			isAvail = true
		default:
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[2] != "kB" {
			continue
		}
		kb, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || kb < 0 || (kb == 0 && !isAvail) {
			continue
		}
		*dst = int(kb / (1024 * 1024))
		if isAvail {
			hasAvail = true
		}
	}
	if hasAvail && totalGiB > 0 && availGiB > totalGiB {
		availGiB = totalGiB
	}
	return totalGiB, availGiB, hasAvail
}

func hostMemoryGiB() (totalGiB, availGiB int, hasAvail bool) {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0, false
	}
	return parseMeminfoGiB(string(data))
}

func findQemuBridgeHelper() string {
	for _, p := range []string{
		"/usr/libexec/qemu-bridge-helper",
		"/usr/lib/qemu/qemu-bridge-helper",
		"/usr/lib64/qemu/qemu-bridge-helper",
	} {
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p
		}
	}
	return ""
}

// PreflightCheck inspects KVM access, host QEMU/zstd availability, and Stage 0 assets.
func PreflightCheck(assets AssetPaths) PreflightResult {
	totalRAM, availRAM, hasAvail := hostMemoryGiB()
	cpuFlagsKnown, hasAVX2, hasAVX512F := detectHostCPUFlags()
	distro := detectHostDistro()
	swtpmPath, swtpmErr := hostLookPath("swtpm")
	res := PreflightResult{
		QemuPath:          assets.QemuBin,
		QemuFound:         assets.QemuBin != "",
		QemuImgPath:       assets.QemuImgBin,
		QemuImgFound:      assets.QemuImgBin != "",
		ZstdFound:         findHostBinary("zstd") != "",
		SwtpmAvailable:    swtpmErr == nil,
		SwtpmPath:         swtpmPath,
		BridgeHelperPath:  findQemuBridgeHelper(),
		AssetsDir:         assets.AssetsDir,
		HostCPUs:          runtime.NumCPU(),
		HostRAMGiB:        totalRAM,
		HostAvailRAMGiB:   availRAM,
		HostHasAvailRAM:   hasAvail,
		HostCPUFlagsKnown: cpuFlagsKnown,
		HostHasAVX2:       hasAVX2,
		HostHasAVX512F:    hasAVX512F,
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

	switch {
	case !res.QemuFound && !res.QemuImgFound:
		res.QemuInstallHint = formatInstallCommand("qemu", distro)
		res.Warnings = append(res.Warnings, formatMissingToolMessage("qemu", distro))
	case !res.QemuFound:
		res.QemuInstallHint = formatInstallCommand("qemu-system-x86_64", distro)
		res.Warnings = append(res.Warnings, formatMissingToolMessage("qemu-system-x86_64", distro))
	case !res.QemuImgFound:
		res.QemuInstallHint = formatInstallCommand("qemu-img", distro)
		res.Warnings = append(res.Warnings, formatMissingToolMessage("qemu-img", distro))
	}
	if !res.ZstdFound {
		res.Warnings = append(res.Warnings, formatMissingToolMessage("zstd", distro))
	}

	res.AssetsReady = filesystems.FileExists(assets.Kernel) && filesystems.FileExists(assets.Initrd) && filesystems.FileExists(assets.Rootfs)
	if !res.AssetsReady {
		res.Warnings = append(res.Warnings, "Stage 0 assets missing in "+assets.AssetsDir+" (expected vmlinuz, initrd.img, rootfs.squashfs).")
	}
	return res
}

func validateDiskSizeGiB(targetGiB int) (int64, error) {
	if targetGiB < minDiskSizeGiB || targetGiB > maxDiskSizeGiB || int64(targetGiB) > math.MaxInt64/bytesPerGiB {
		return 0, fmt.Errorf("diskSizeGiB must be between %d and %d (got %d)", minDiskSizeGiB, maxDiskSizeGiB, targetGiB)
	}
	return int64(targetGiB) * bytesPerGiB, nil
}

// openAndGrowWorkspaceDisk validates targetGiB and opens an existing regular
// workspace.img without creating files or following symlinks, rejects
// shrinking, and extends the image in place when grow is true.
func openAndGrowWorkspaceDisk(cacheDir string, targetGiB int, grow bool) error {
	sizeBytes, err := validateDiskSizeGiB(targetGiB)
	if err != nil {
		return err
	}
	cleanCache, exists, err := validateSafeHostDir(cacheDir)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("no workspace.img found in %s", cacheDir)
	}
	wsPath := filepath.Join(cleanCache, "workspace.img")
	flags := os.O_RDONLY | syscall.O_NOFOLLOW
	if grow {
		flags = os.O_RDWR | syscall.O_NOFOLLOW
	}
	f, err := os.OpenFile(wsPath, flags, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("no workspace.img found in %s", cleanCache)
		}
		return err
	}
	defer f.Close()
	fst, err := f.Stat()
	if err != nil {
		return err
	}
	if !fst.Mode().IsRegular() {
		return fmt.Errorf("workspace disk path is not a regular file: %s", wsPath)
	}
	if sizeBytes < fst.Size() {
		return fmt.Errorf("cannot shrink workspace.img from %.1f GiB to %d GiB (grow-only)", float64(fst.Size())/float64(bytesPerGiB), targetGiB)
	}
	if !grow || sizeBytes == fst.Size() {
		return nil
	}
	return f.Truncate(sizeBytes)
}

// EnsureWorkspaceDisk creates a sparse raw disk image if it does not yet exist,
// and grows an existing smaller regular disk image (never shrinking).
func EnsureWorkspaceDisk(path string, sizeGiB int) error {
	if sizeGiB < 1 || int64(sizeGiB) > math.MaxInt64/bytesPerGiB {
		return fmt.Errorf("workspace disk size must be between 1 and %d GiB (got %d)", math.MaxInt64/bytesPerGiB, sizeGiB)
	}
	sizeBytes := int64(sizeGiB) * bytesPerGiB
	if st, err := os.Lstat(path); err == nil {
		if !st.Mode().IsRegular() {
			return fmt.Errorf("workspace disk path is not a regular file: %s", path)
		}
		if st.Size() >= sizeBytes {
			return nil
		}
		f, err := os.OpenFile(path, os.O_RDWR|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return err
		}
		fst, err := f.Stat()
		if err != nil {
			_ = f.Close()
			return err
		}
		if !fst.Mode().IsRegular() {
			_ = f.Close()
			return fmt.Errorf("workspace disk path is not a regular file: %s", path)
		}
		if fst.Size() >= sizeBytes {
			return f.Close()
		}
		if err := f.Truncate(sizeBytes); err != nil {
			_ = f.Close()
			return err
		}
		return f.Close()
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

// supportsUserXattr reports whether dir supports writing user.* xattrs
// (required for QEMU 9p security_model=mapped-xattr; false on tmpfs, etc.).
func supportsUserXattr(dir string) bool {
	f, err := os.CreateTemp(dir, ".matrixos-xattr-probe-*")
	if err != nil {
		return false
	}
	name := f.Name()
	defer func() {
		_ = f.Close()
		_ = os.Remove(name)
	}()
	return unix.Fsetxattr(int(f.Fd()), "user.matrixos_probe", []byte("1"), 0) == nil
}

func isSensitiveRepoRel(rel string) (string, bool) {
	top := strings.SplitN(rel, string(filepath.Separator), 2)[0]
	if top == ".git" || top == "private" {
		return top, true
	}
	return "", false
}

func isWithinDir(target, base string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// validateInRepoPath ensures raw stays strictly inside absRepo (rejecting /,
// control chars, .., .git, symlink escapes, and private when blockSensitive is true).
func validateInRepoPath(key, raw, absRepo string, blockSensitive bool) (string, error) {
	if hasControlChars(raw) {
		return "", fmt.Errorf("%s contains forbidden control character", key)
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", fmt.Errorf("invalid %s path %q: %w", key, raw, err)
	}
	abs = filepath.Clean(abs)
	if abs == "/" || abs == absRepo || !isWithinDir(abs, absRepo) {
		return "", fmt.Errorf("%s path %q escapes or matches local repo %q", key, raw, absRepo)
	}
	rel, err := filepath.Rel(absRepo, abs)
	if err != nil {
		return "", fmt.Errorf("%s path %q escapes local repo %q", key, raw, absRepo)
	}
	if top, bad := isSensitiveRepoRel(rel); bad && (blockSensitive || top == ".git") {
		return "", fmt.Errorf("%s path %q must not target %s inside local repo", key, raw, top)
	}
	realRepo, err := filepath.EvalSymlinks(absRepo)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("cannot resolve local repo %q: %w", absRepo, err)
		}
		return abs, nil
	}
	probe, realPath, _, err := filesystems.ResolveExistingAncestor(abs)
	if err != nil {
		return "", fmt.Errorf("%s path %q %w", key, raw, err)
	}
	if !isWithinDir(realPath, realRepo) || (realPath == realRepo && probe != absRepo) {
		return "", fmt.Errorf("%s path %q resolves outside or to local repo %q", key, raw, absRepo)
	}
	realRel, err := filepath.Rel(realRepo, realPath)
	if err != nil {
		return "", fmt.Errorf("%s path %q resolves outside local repo %q", key, raw, absRepo)
	}
	if top, bad := isSensitiveRepoRel(realRel); bad && (blockSensitive || top == ".git") {
		return "", fmt.Errorf("%s path %q resolves to %s inside local repo", key, raw, top)
	}
	return abs, nil
}

// validateCachePath ensures a resolved cache path from conf/matrixos.conf stays
// strictly inside absRepo (rejecting /, control chars, .., .git/private, and symlink escapes).
func validateCachePath(key, raw, absRepo string) (string, error) {
	return validateInRepoPath(key, raw, absRepo, true)
}

// findCacheRepoRoot returns the loaded config and repo root when cacheDir
// (after symlink resolution) resides inside a user-owned .matrixos checkout's
// ArtifactsRoot (default <root>/out). Ownership and marker checks run before
// parsing any INI files under root.
func findCacheRepoRoot(cacheDir string) (*config.IniConfig, string) {
	trimmed := strings.TrimSpace(cacheDir)
	if trimmed == "" {
		return nil, ""
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return nil, ""
	}
	realCache, err := filesystems.CanonicalPathStrict(abs)
	if err != nil {
		return nil, ""
	}
	root, err := config.FindMarkerDir(realCache)
	if err != nil || root == "" {
		return nil, ""
	}
	root = filepath.Clean(root)
	if root == "/" {
		return nil, ""
	}
	markerInfo, err := os.Lstat(filepath.Join(root, config.MarkerFileName))
	if err != nil || !markerInfo.Mode().IsRegular() {
		return nil, ""
	}
	rootInfo, err := os.Lstat(root)
	if err != nil {
		return nil, ""
	}
	if stat, ok := rootInfo.Sys().(*syscall.Stat_t); !ok || stat.Uid != uint32(os.Geteuid()) {
		return nil, ""
	}
	ini, err := config.NewIniConfigFromDir(config.BaseConfigFileName, root)
	if err != nil {
		return nil, ""
	}
	if err := ini.Load(); err != nil {
		return nil, ""
	}
	artifactsRoot := filepath.Join(root, "out")
	if v, gerr := ini.GetItem("matrixOS.ArtifactsRoot"); gerr == nil && v != "" {
		artifactsRoot = v
	}
	cleanArtifacts, verr := validateInRepoPath("matrixOS.ArtifactsRoot", artifactsRoot, root, true)
	if verr != nil {
		return nil, ""
	}
	realArtifacts, err := filesystems.CanonicalPathStrict(cleanArtifacts)
	if err != nil || !isWithinDir(realCache, realArtifacts) {
		return nil, ""
	}
	return ini, root
}

type seederCacheLayout struct {
	baseDir        string
	artifactsRoot  string
	protectedPaths []string
	binpkgs        string
	distfiles      string
	downloads      string
	isRepoBase     bool
}

var protectedConfigKeys = []string{
	"Ostree.RepoDir",
	"Ostree.DevGpgHomeDir",
	"Seeder.PortageReposDir",
	"Seeder.GpgKeysDir",
	"Imager.MountDir",
	"matrixOS.LogsDir",
	"matrixOS.LocksDir",
}

// resolveHostSeederCacheLayout resolves host binpkgs, distfiles, downloads,
// base directory, and ArtifactsRoot from localRepoPath (or the user-owned
// .matrixos checkout whose ArtifactsRoot contains cacheDir when localRepoPath
// is empty), falling back to <cacheDir>/seeder/* for standalone runs.
func resolveHostSeederCacheLayout(cacheDir, localRepoPath string, includeBinpkgs bool) (seederCacheLayout, error) {
	var (
		layout  seederCacheLayout
		repo    string
		repoIni *config.IniConfig
	)
	if trimmed := strings.TrimSpace(localRepoPath); trimmed != "" {
		repo = trimmed
	} else {
		repoIni, repo = findCacheRepoRoot(cacheDir)
	}
	if repo != "" {
		absRepo, err := filepath.Abs(repo)
		if err != nil {
			return seederCacheLayout{}, fmt.Errorf("invalid localRepoPath %q: %w", repo, err)
		}
		absRepo = filepath.Clean(absRepo)
		layout.baseDir = absRepo
		layout.isRepoBase = true
		type cacheSpec struct {
			key  string
			name string
			dst  *string
		}
		var specs []cacheSpec
		if includeBinpkgs {
			specs = append(specs, cacheSpec{"Seeder.BinpkgsDir", "binpkgs", &layout.binpkgs})
		}
		specs = append(specs,
			cacheSpec{"Seeder.DistfilesDir", "distfiles", &layout.distfiles},
			cacheSpec{"Seeder.DownloadsDir", "downloads", &layout.downloads},
		)
		// Require .matrixos directly inside absRepo so FindMarkerDir cannot walk up
		// to an unrelated parent checkout's conf/matrixos.conf.
		if repoIni == nil && filesystems.FileExists(filepath.Join(absRepo, config.MarkerFileName)) {
			repoIni, _ = loadMatrixConfigFromDir(absRepo)
		}
		artifactsRoot := filepath.Join(absRepo, "out")
		if repoIni != nil {
			if v, gerr := repoIni.GetItem("matrixOS.ArtifactsRoot"); gerr == nil && v != "" {
				artifactsRoot = v
			}
			for _, pk := range protectedConfigKeys {
				if v, gerr := repoIni.GetItem(pk); gerr == nil && v != "" {
					if clean, verr := validateInRepoPath(pk, v, absRepo, true); verr == nil {
						layout.protectedPaths = append(layout.protectedPaths, clean)
					}
				}
			}
			for _, spec := range specs {
				v, gerr := repoIni.GetItem(spec.key)
				if gerr != nil || v == "" {
					continue
				}
				clean, verr := validateCachePath(spec.key, v, absRepo)
				if verr != nil {
					return seederCacheLayout{}, verr
				}
				*spec.dst = clean
			}
		}
		if cleanArtifacts, verr := validateInRepoPath("matrixOS.ArtifactsRoot", artifactsRoot, absRepo, true); verr == nil {
			layout.artifactsRoot = cleanArtifacts
		} else {
			layout.artifactsRoot = filepath.Join(absRepo, "out")
		}
		for _, spec := range specs {
			if *spec.dst == "" {
				clean, verr := validateCachePath(spec.key, filepath.Join(layout.artifactsRoot, "seeder", spec.name), absRepo)
				if verr != nil {
					return seederCacheLayout{}, verr
				}
				*spec.dst = clean
			}
		}
		return layout, nil
	}
	if strings.TrimSpace(cacheDir) == "" {
		return seederCacheLayout{}, nil
	}
	absCache, err := filepath.Abs(cacheDir)
	if err != nil {
		return seederCacheLayout{}, fmt.Errorf("invalid cacheDir %q: %w", cacheDir, err)
	}
	layout.baseDir = filepath.Clean(absCache)
	base := filepath.Join(layout.baseDir, "seeder")
	if includeBinpkgs {
		layout.binpkgs = filepath.Join(base, "binpkgs")
	}
	layout.distfiles = filepath.Join(base, "distfiles")
	layout.downloads = filepath.Join(base, "downloads")
	return layout, nil
}

func resolveHostSeederCachePaths(cacheDir, localRepoPath string, includeBinpkgs bool) (binpkgs, distfiles, downloads string, err error) {
	layout, err := resolveHostSeederCacheLayout(cacheDir, localRepoPath, includeBinpkgs)
	if err != nil {
		return "", "", "", err
	}
	return layout.binpkgs, layout.distfiles, layout.downloads, nil
}

// resolveHostSeederCaches resolves host seeder cache directories for Stage 0.
// Host binpkgs is only shared when PrivateKeysDir is set so throwaway-key runs
// never mix into a real-key binpkgs cache; distfiles and downloads remain shared.
func resolveHostSeederCaches(cfg BuilderConfig) (binpkgs, distfiles, downloads string, err error) {
	return resolveHostSeederCachePaths(cfg.CacheDir, cfg.LocalRepoPath, strings.TrimSpace(cfg.PrivateKeysDir) != "")
}

// appendStage0CacheOverrides pins Seeder cache dirs inside Stage 0's ephemeral
// 99-appimage.conf so vector always hits the 9p shares regardless of custom
// ArtifactsRoot or Seeder.*Dir values in conf/matrixos.conf.
func appendStage0CacheOverrides(dropIn, binpkgs, distfiles, downloads string) string {
	var lines []string
	if binpkgs != "" {
		lines = append(lines, "BinpkgsDir=/workspace/matrixos/out/seeder/binpkgs")
	}
	if distfiles != "" {
		lines = append(lines, "DistfilesDir=/workspace/matrixos/out/seeder/distfiles")
	}
	if downloads != "" {
		lines = append(lines, "DownloadsDir=/workspace/matrixos/out/seeder/downloads")
	}
	if len(lines) == 0 {
		return dropIn
	}
	return dropIn + "\n[Seeder]\n" + strings.Join(lines, "\n") + "\n"
}

func appendStage0ImagerOverrides(dropIn, guestCustomDir, rawCustomDir string) string {
	if guestCustomDir != "" {
		return dropIn + "\n[Imager]\nCustomDir=" + guestCustomDir + "\n"
	}
	if strings.TrimSpace(rawCustomDir) != "" {
		return dropIn + "\n[Imager]\nCustomDir=\n"
	}
	return dropIn
}

func writeStagedCustomProfile(stagedDir string, baseProfile *imager.CustomProfile, cfg BuilderConfig) error {
	if err := os.MkdirAll(stagedDir, 0o755); err != nil {
		return fmt.Errorf("failed to create staged custom profile dir: %w", err)
	}
	hostname := strings.TrimSpace(cfg.CustomHostname)
	if hostname == "" && baseProfile != nil {
		hostname = baseProfile.Hostname
	}
	var kargs []string
	if baseProfile != nil {
		kargs = append(kargs, baseProfile.Kargs...)
	}
	kargs = append(kargs, strings.Fields(cfg.CustomKargs)...)

	flatpakMode := strings.TrimSpace(cfg.CustomFlatpakMode)
	if flatpakMode == "" && baseProfile != nil {
		flatpakMode = baseProfile.FlatpakMode
	}

	var profLines []string
	if hostname != "" {
		profLines = append(profLines, "Hostname="+hostname)
	}
	if len(kargs) > 0 {
		profLines = append(profLines, "Kargs="+strings.Join(kargs, " "))
	}
	if flatpakMode != "" {
		profLines = append(profLines, "FlatpakMode="+flatpakMode)
	}
	if baseProfile != nil {
		if baseProfile.FlatpakRemoteName != "" {
			profLines = append(profLines, "FlatpakRemoteName="+baseProfile.FlatpakRemoteName)
		}
		if baseProfile.FlatpakRemoteURL != "" {
			profLines = append(profLines, "FlatpakRemoteURL="+baseProfile.FlatpakRemoteURL)
		}
	}
	if len(profLines) > 0 {
		content := "[Profile]\n" + strings.Join(profLines, "\n") + "\n"
		if err := os.WriteFile(filepath.Join(stagedDir, "profile.conf"), []byte(content), 0o644); err != nil {
			return fmt.Errorf("failed to write staged profile.conf: %w", err)
		}
	}
	var rawApps strings.Builder
	if baseProfile != nil && len(baseProfile.Flatpaks) > 0 {
		rawApps.WriteString(strings.Join(baseProfile.Flatpaks, "\n"))
		rawApps.WriteByte('\n')
	}
	if strings.TrimSpace(cfg.CustomFlatpaks) != "" {
		rawApps.WriteString(cfg.CustomFlatpaks)
		rawApps.WriteByte('\n')
	}
	if rawApps.Len() > 0 {
		apps, err := imager.ParseFlatpaks(rawApps.String())
		if err != nil {
			return err
		}
		if len(apps) > 0 {
			if err := os.WriteFile(filepath.Join(stagedDir, "flatpaks.txt"), []byte(strings.Join(apps, "\n")+"\n"), 0o644); err != nil {
				return fmt.Errorf("failed to write staged flatpaks.txt: %w", err)
			}
		}
	}
	if _, err := imager.LoadCustomProfile(stagedDir); err != nil {
		return fmt.Errorf("staged custom profile invalid: %w", err)
	}
	return nil
}

// stageCustomProfile prepares the host 9p share and/or cfgShare/custom-profile
// overlay for Stage 0 image builds.
func stageCustomProfile(cfgShare string, cfg BuilderConfig) (hostCustomDir, guestCustomDir string, err error) {
	if !subcommandBuildsImages(cfg) {
		return "", "", nil
	}
	var baseProfile *imager.CustomProfile
	var cleanCustom string
	if raw := strings.TrimSpace(cfg.CustomDir); raw != "" {
		var exists bool
		cleanCustom, exists, err = validateSafeHostDir(raw)
		if err != nil {
			return "", "", fmt.Errorf("invalid custom profile directory: %w", err)
		}
		if !exists {
			return "", "", fmt.Errorf("custom profile directory does not exist: %s", cleanCustom)
		}
		if baseProfile, err = imager.LoadCustomProfile(cleanCustom); err != nil {
			return "", "", err
		}
	}
	hasOverrides := hasInlineCustomTweaks(cfg) || (cleanCustom != "" && strings.TrimSpace(cfg.CustomFlatpakMode) != "")
	if cleanCustom == "" && !hasOverrides {
		return "", "", nil
	}
	if cleanCustom != "" && !hasOverrides {
		return cleanCustom, "/mnt/host-custom", nil
	}
	if err := writeStagedCustomProfile(filepath.Join(cfgShare, "custom-profile"), baseProfile, cfg); err != nil {
		return "", "", err
	}
	if cleanCustom == "" {
		return "", "/mnt/host-cfg/custom-profile", nil
	}
	return cleanCustom, "/run/matrixos-custom-profile", nil
}

// append9pShare appends a QEMU virtio-9p-pci share with comma-escaped path.
func append9pShare(args []string, id, tag, path string, readOnly, mappedXattr bool) []string {
	secModel := "security_model=none"
	if !readOnly && mappedXattr {
		secModel = "security_model=mapped-xattr,fmode=0644,dmode=0755"
	}
	fsdev := fmt.Sprintf("local,id=%s,path=%s,%s", id, escapeQemuOpt(path), secModel)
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
	if err := validateVMResources(opts.MemoryGiB, opts.CPUs); err != nil {
		return nil, err
	}
	cacheMode, err := normalizeDiskCacheMode(opts.DiskCacheMode)
	if err != nil {
		return nil, err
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
		"-monitor", "none",
		"-no-reboot",
		"-kernel", opts.Assets.Kernel,
		"-initrd", opts.Assets.Initrd,
		"-append", "console=ttyS0 panic=-1 quiet loglevel=4",
		"-drive", fmt.Sprintf("file=%s,if=virtio,format=raw,cache=%s,discard=unmap", escapeQemuOpt(absWS), cacheMode),
		"-drive", fmt.Sprintf("file=%s,if=virtio,format=raw,readonly=on", escapeQemuOpt(absRootfs)),
		"-netdev", "user,id=net0",
		"-device", "virtio-net-pci,netdev=net0",
		"-device", "virtio-rng-pci",
	}
	args = append9pShare(args, "fs_cfg", "hostcfg", opts.ConfigShare, true, false)
	args = append9pShare(args, "fs_out", "hostout", opts.OutputShare, false, false)

	if opts.Interactive {
		args = append(args, "-chardev", "stdio,id=char0,signal=off", "-serial", "chardev:char0")
	} else {
		args = append(args, "-serial", "stdio")
	}
	if opts.ShellSocket != "" {
		args = append(args,
			"-chardev", fmt.Sprintf("socket,id=shell0,path=%s,server=on,wait=off", escapeQemuOpt(opts.ShellSocket)),
			"-device", "virtio-serial-pci",
			"-device", "virtconsole,chardev=shell0,name=shell0",
		)
	}

	if opts.UseKVM {
		args = append([]string{"-accel", "kvm", "-cpu", "host"}, args...)
	} else {
		args = append([]string{"-accel", "tcg", "-cpu", "max"}, args...)
	}

	if opts.LocalRepoDir != "" {
		args = append9pShare(args, "fs_repo", "hostrepo", opts.LocalRepoDir, true, false)
	}
	if opts.PrivateDir != "" {
		args = append9pShare(args, "fs_priv", "hostpriv", opts.PrivateDir, true, false)
	}
	if opts.CustomDir != "" {
		absCustom := opts.CustomDir
		if a, err := filepath.Abs(opts.CustomDir); err == nil {
			absCustom = a
		}
		args = append9pShare(args, "fs_custom", "hostcustom", absCustom, true, false)
	}
	for _, cache := range []struct {
		id  string
		tag string
		dir string
	}{
		{"fs_binpkgs", "hostbinpkgs", opts.BinpkgsDir},
		{"fs_distfiles", "hostdistfiles", opts.DistfilesDir},
		{"fs_downloads", "hostdownloads", opts.DownloadsDir},
	} {
		if cache.dir == "" {
			continue
		}
		abs := cache.dir
		if a, err := filepath.Abs(cache.dir); err == nil {
			abs = a
		}
		args = append9pShare(args, cache.id, cache.tag, abs, false, supportsUserXattr(abs))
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
	mu            sync.Mutex
	runID         uint64
	running       bool
	action        string
	cancel        context.CancelFunc
	cfgShare      string
	stopRequested bool
	graceTimer    *time.Timer
	writeLineFn   func(string)
	graceTimeout  time.Duration
	assets        AssetPaths
}

const defaultGracefulStopTimeout = 35 * time.Second

// NewStage0Runner creates a new Stage0Runner using resolved runtime assets.
func NewStage0Runner(assets AssetPaths) *Stage0Runner {
	return &Stage0Runner{assets: assets, graceTimeout: defaultGracefulStopTimeout}
}

// IsRunning reports whether a run is currently active.
func (r *Stage0Runner) IsRunning() (bool, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.running, r.action
}

func (r *Stage0Runner) setActiveShare(cfgShare string, writeLine func(string)) {
	r.mu.Lock()
	r.cfgShare = cfgShare
	r.writeLineFn = writeLine
	r.mu.Unlock()
}

func (r *Stage0Runner) clearActiveShare() {
	r.mu.Lock()
	if r.graceTimer != nil {
		r.graceTimer.Stop()
		r.graceTimer = nil
	}
	r.cfgShare = ""
	r.writeLineFn = nil
	r.mu.Unlock()
}

func (r *Stage0Runner) wasStopRequested() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stopRequested
}

func writeStopRequestedMarker(cfgShare string) error {
	target := filepath.Join(cfgShare, "stop-requested")
	tmp, err := os.CreateTemp(cfgShare, ".stop-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	_ = tmp.Close()
	if err := os.Chmod(tmpName, 0o644); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, target); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// Stop requests a graceful Stage 0 shutdown on the first call during a build
// (allowing Stage 1 to sync/clear nosync dirty markers and unmount /workspace),
// escalating to immediate QEMU termination after the grace timeout or on a
// second Stop call (Force Stop).
func (r *Stage0Runner) Stop() (graceful bool) {
	r.mu.Lock()
	id := r.runID
	cancel := r.cancel
	action := r.action
	cfgShare := r.cfgShare
	alreadyRequested := r.stopRequested
	writeLine := r.writeLineFn
	timeout := r.graceTimeout
	if timeout <= 0 {
		timeout = defaultGracefulStopTimeout
	}
	if cancel == nil {
		r.mu.Unlock()
		return false
	}
	tryGraceful := action == "build" && cfgShare != "" && !alreadyRequested
	r.mu.Unlock()

	if tryGraceful {
		if err := writeStopRequestedMarker(cfgShare); err == nil {
			r.mu.Lock()
			if r.runID != id || r.cancel == nil {
				r.mu.Unlock()
				return false
			}
			if !r.stopRequested {
				r.stopRequested = true
				wl := r.writeLineFn
				r.graceTimer = time.AfterFunc(timeout, func() {
					r.mu.Lock()
					if r.runID != id {
						r.mu.Unlock()
						return
					}
					c := r.cancel
					twl := r.writeLineFn
					r.graceTimer = nil
					r.mu.Unlock()
					if twl != nil {
						twl("[host] Graceful stop timed out; force-stopping Stage 0 VM...")
					}
					if c != nil {
						c()
					}
				})
				r.mu.Unlock()
				if wl != nil {
					wl("[host] Graceful stop requested (waiting for clean chroot sync & unmount; click Force Stop to terminate immediately)...")
				}
				return true
			}
			alreadyRequested = true
			writeLine = r.writeLineFn
			cancel = r.cancel
			r.mu.Unlock()
		}
	}

	r.mu.Lock()
	if r.runID != id || r.cancel == nil {
		r.mu.Unlock()
		return false
	}
	if r.graceTimer != nil {
		r.graceTimer.Stop()
		r.graceTimer = nil
	}
	r.stopRequested = true
	cancel = r.cancel
	writeLine = r.writeLineFn
	r.mu.Unlock()
	if alreadyRequested && writeLine != nil {
		writeLine("[host] Force-stopping Stage 0 VM...")
	}
	cancel()
	return false
}

// ForceStop immediately cancels the running Stage 0 VM without waiting for the
// graceful stop timeout.
func (r *Stage0Runner) ForceStop() {
	r.mu.Lock()
	cancel := r.cancel
	if r.graceTimer != nil {
		r.graceTimer.Stop()
		r.graceTimer = nil
	}
	r.stopRequested = true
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
	r.runID++
	r.running, r.action, r.cancel = true, action, cancel
	r.cfgShare, r.stopRequested, r.writeLineFn = "", false, nil
	if r.graceTimer != nil {
		r.graceTimer.Stop()
		r.graceTimer = nil
	}
	return runCtx, cancel, true
}

func (r *Stage0Runner) finish(cancel context.CancelFunc) {
	cancel()
	r.mu.Lock()
	if r.graceTimer != nil {
		r.graceTimer.Stop()
		r.graceTimer = nil
	}
	r.running, r.action, r.cancel = false, "", nil
	r.cfgShare, r.stopRequested, r.writeLineFn = "", false, nil
	r.mu.Unlock()
}

// wipeWorkspaceCacheFile deletes workspace.img and metadata caches. Caller
// must ensure no concurrent Stage 0 operation is active.
func wipeWorkspaceCacheFile(cacheDir string, clearCompileState bool) error {
	trimmed := strings.TrimSpace(cacheDir)
	if trimmed == "" {
		return errors.New("cacheDir cannot be empty")
	}
	cleanDir, exists, err := validateSafeHostDir(trimmed)
	if err != nil {
		return err
	}
	if !exists {
		return nil
	}
	wsLock, err := acquireWorkspaceLock(cleanDir)
	if err != nil {
		return err
	}
	defer func() { _ = wsLock.Close() }()
	ws, _, err := statRegularWorkspace(cleanDir)
	if err != nil {
		if errors.Is(err, errWorkspaceNotFound) {
			clearWorkspaceMetadataCaches(cleanDir)
			if clearCompileState || !hasHostBinpkgs(cleanDir, "") {
				removeCacheFile(cleanDir, compileFlagsStateFile)
			}
			return nil
		}
		return err
	}
	if err := os.Remove(ws); err != nil {
		return err
	}
	clearWorkspaceMetadataCaches(cleanDir)
	if clearCompileState || !hasHostBinpkgs(cleanDir, "") {
		removeCacheFile(cleanDir, compileFlagsStateFile)
	}
	return nil
}

// WipeWorkspaceCache deletes the persistent workspace disk image when idle.
func (r *Stage0Runner) WipeWorkspaceCache(cacheDir string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.running {
		return errors.New("cannot wipe workspace cache while a Stage 0 operation is running")
	}
	return wipeWorkspaceCacheFile(cacheDir, false)
}

type preparedRun struct {
	logPath      string
	logF         *os.File
	cfgShare     string
	wsLock       *os.File
	shellSock    string
	qemuArgs     []string
	useKVM       bool
	binpkgsDir   string
	distfilesDir string
	downloadsDir string
}

func (p *preparedRun) close() {
	if p.logF != nil {
		_ = p.logF.Close()
	}
	if p.cfgShare != "" {
		_ = os.RemoveAll(p.cfgShare)
	}
	if p.shellSock != "" {
		if info, err := os.Lstat(p.shellSock); err == nil && info.Mode()&os.ModeSocket != 0 {
			_ = os.Remove(p.shellSock)
		}
	}
	if p.wsLock != nil {
		_ = p.wsLock.Close()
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
	if action == "grow-workspace" {
		if err := openAndGrowWorkspaceDisk(cfg.CacheDir, cfg.DiskSizeGiB, false); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(cfg.OutputDir, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create output dir: %w", err)
	}
	wsLock, err := acquireWorkspaceLock(cfg.CacheDir)
	if err != nil {
		return nil, err
	}
	p := &preparedRun{
		useKVM: cfg.UseKVM && pf.KVMAvailable,
		wsLock: wsLock,
	}

	wsDisk := filepath.Join(cfg.CacheDir, "workspace.img")
	if action == "grow-workspace" {
		if err := openAndGrowWorkspaceDisk(cfg.CacheDir, cfg.DiskSizeGiB, true); err != nil {
			p.close()
			return nil, err
		}
		stampLegacyWorkspaceSpaceAllocated(cfg.CacheDir)
	} else {
		_, existedErr := ensureExistingWorkspace(cfg.CacheDir)
		if existedErr != nil && !errors.Is(existedErr, errWorkspaceNotFound) {
			p.close()
			return nil, existedErr
		}
		wsExisted := existedErr == nil
		if err := EnsureWorkspaceDisk(wsDisk, cfg.DiskSizeGiB); err != nil {
			p.close()
			return nil, fmt.Errorf("failed to prepare workspace disk: %w", err)
		}
		if !wsExisted {
			clearWorkspaceMetadataCaches(cfg.CacheDir)
		} else {
			stampLegacyWorkspaceSpaceAllocated(cfg.CacheDir)
		}
	}
	interactive := action == "enter" || action == "shell"
	if !interactive {
		logsDir := filepath.Join(cfg.CacheDir, "logs")
		if err := os.MkdirAll(logsDir, 0o755); err != nil {
			p.close()
			return nil, fmt.Errorf("failed to create logs dir: %w", err)
		}
		p.logPath = filepath.Join(logsDir, fmt.Sprintf("%s-%s.log", action, start.Format("20060102-150405")))
		logF, err := os.OpenFile(p.logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			p.close()
			return nil, fmt.Errorf("failed to create log file: %w", err)
		}
		p.logF = logF
	}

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
	var binpkgsDir, distfilesDir, downloadsDir string
	var hostCustomDir, guestCustomDir string
	if action == "build" {
		hostCustomDir, guestCustomDir, err = stageCustomProfile(cfgShare, cfg)
		if err != nil {
			p.close()
			return nil, err
		}
	}
	if action == "build" || action == "check" || interactive {
		b, dist, dl, err := resolveHostSeederCaches(cfg)
		if err != nil {
			p.close()
			return nil, err
		}
		if action == "build" {
			for _, d := range []string{b, dist, dl} {
				if d == "" {
					continue
				}
				if err := os.MkdirAll(d, 0o755); err != nil {
					p.close()
					return nil, fmt.Errorf("failed to create host cache dir %s: %w", d, err)
				}
			}
			binpkgsDir, distfilesDir, downloadsDir = b, dist, dl
		} else {
			for _, pair := range []struct {
				src string
				dst *string
			}{
				{b, &binpkgsDir},
				{dist, &distfilesDir},
				{dl, &downloadsDir},
			} {
				if pair.src == "" {
					continue
				}
				if st, err := os.Stat(pair.src); err == nil && st.IsDir() {
					*pair.dst = pair.src
				}
			}
		}

		dropIn, err := RenderDropInConf(cfg)
		if err != nil {
			p.close()
			return nil, err
		}
		dropIn = appendStage0CacheOverrides(dropIn, binpkgsDir, distfilesDir, downloadsDir)
		dropIn = appendStage0ImagerOverrides(dropIn, guestCustomDir, cfg.CustomDir)
		if err := os.WriteFile(filepath.Join(cfgShare, "99-appimage.conf"), []byte(dropIn), 0o600); err != nil {
			p.close()
			return nil, fmt.Errorf("failed to write 99-appimage.conf: %w", err)
		}
	}

	if action == "build" || action == "check" {
		p.binpkgsDir = binpkgsDir
		p.distfilesDir = distfilesDir
		p.downloadsDir = downloadsDir
	}

	var localRepoDir, privateDir, shellSock string
	if action == "build" || action == "check" || interactive {
		localRepoDir = cfg.LocalRepoPath
		privateDir = strings.TrimSpace(cfg.PrivateKeysDir)
	}
	if action == "build" {
		runDir, err := stage0RunDir(cfg.CacheDir)
		if err != nil {
			p.close()
			return nil, err
		}
		shellSock = filepath.Join(runDir, "stage0-shell.sock")
		if info, err := os.Lstat(shellSock); err == nil {
			if info.Mode()&os.ModeSocket == 0 {
				p.close()
				return nil, fmt.Errorf("refusing non-socket path at %s", shellSock)
			}
			_ = os.Remove(shellSock)
		}
		p.shellSock = shellSock
	}

	qemuArgs, err := BuildQemuArgs(QemuOptions{
		Assets:        r.assets,
		WorkspaceDisk: wsDisk,
		ConfigShare:   cfgShare,
		OutputShare:   cfg.OutputDir,
		LocalRepoDir:  localRepoDir,
		PrivateDir:    privateDir,
		CustomDir:     hostCustomDir,
		BinpkgsDir:    binpkgsDir,
		DistfilesDir:  distfilesDir,
		DownloadsDir:  downloadsDir,
		MemoryGiB:     cfg.VMMemoryGiB,
		CPUs:          cfg.VMCPUs,
		DiskCacheMode: cfg.DiskCacheMode,
		UseKVM:        p.useKVM,
		Interactive:   interactive,
		ShellSocket:   shellSock,
	})
	if err != nil {
		p.close()
		return nil, err
	}
	p.qemuArgs = qemuArgs
	if action == "build" && subcommandBuildsSeeds(cfg.Subcommand) {
		if err := SaveCompileSettings(cfg.CacheDir, CompileSettingsFromConfig(cfg)); err != nil {
			p.close()
			return nil, fmt.Errorf("failed to record compile settings: %w", err)
		}
	}
	return p, nil
}

func execStage0Qemu(
	ctx context.Context,
	qemuBin string,
	args []string,
	writeLine func(string),
	onChroots func([]ChrootEntry),
	onImages func([]Stage0ImageEntry),
	onSpace func(WorkspaceSpace),
) (gotSentinel bool, code int, waitErr error) {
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
				} else if entries, ok := parseChrootsSentinel(trimmed); ok {
					if onChroots != nil {
						onChroots(entries)
					}
				} else if imgs, ok := parseStage0ImagesSentinel(trimmed); ok {
					if onImages != nil {
						onImages(imgs)
					}
				} else if space, ok := parseWorkspaceSpaceSentinel(trimmed); ok {
					if onSpace != nil {
						onSpace(space)
					}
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

func formatHostSeederCachesLog(binpkgs, distfiles, downloads string) string {
	var parts []string
	if binpkgs != "" {
		parts = append(parts, "binpkgs="+binpkgs)
	}
	if distfiles != "" {
		parts = append(parts, "distfiles="+distfiles)
	}
	if downloads != "" {
		parts = append(parts, "downloads="+downloads)
	}
	if len(parts) == 0 {
		return "[host] Host seeder caches: none"
	}
	return "[host] Host seeder caches: " + strings.Join(parts, ", ")
}

func (r *Stage0Runner) runWithCtx(runCtx context.Context, action string, cfg BuilderConfig, onLine func(string)) RunResult {
	start := time.Now()
	result := RunResult{Action: action, OutputDir: cfg.OutputDir, ExitCode: 1}
	if strings.TrimSpace(r.assets.QemuBin) == "" {
		result.Error = formatMissingToolMessage("qemu-system-x86_64", detectHostDistro())
		return result
	}

	prep, err := r.prepareStage0Run(action, cfg, start)
	if err != nil {
		result.Error = err.Error()
		return result
	}
	defer prep.close()
	result.LogFile = prep.logPath

	var logMu sync.Mutex
	logClosed := false
	writeLine := func(line string) {
		logMu.Lock()
		closed := logClosed
		if !closed {
			_, _ = io.WriteString(prep.logF, line+"\n")
		}
		logMu.Unlock()
		if !closed && onLine != nil {
			onLine(line)
		}
	}
	defer func() {
		r.clearActiveShare()
		logMu.Lock()
		logClosed = true
		logMu.Unlock()
	}()
	r.setActiveShare(prep.cfgShare, writeLine)

	cacheMode, err := normalizeDiskCacheMode(cfg.DiskCacheMode)
	if err != nil {
		cacheMode = defaultDiskCacheMode
	}
	writeLine(fmt.Sprintf("[host] Starting Stage 0 MicroVM (action=%s, kvm=%t, mem=%dG, cpus=%d, cache=%s)", action, prep.useKVM, cfg.VMMemoryGiB, cfg.VMCPUs, cacheMode))
	writeLine(fmt.Sprintf("[host] Log file: %s", prep.logPath))
	if action == "build" || action == "check" {
		writeLine(formatHostSeederCachesLog(prep.binpkgsDir, prep.distfilesDir, prep.downloadsDir))
	}

	var lastSpace WorkspaceSpace
	var hasSpace bool
	gotSentinel, code, waitErr := execStage0Qemu(
		runCtx,
		r.assets.QemuBin,
		prep.qemuArgs,
		writeLine,
		func(entries []ChrootEntry) { _ = SaveChrootsCache(cfg.CacheDir, entries) },
		func(imgs []Stage0ImageEntry) { _ = SaveStage0ImagesCache(cfg.CacheDir, imgs) },
		func(space WorkspaceSpace) {
			lastSpace = space
			hasSpace = true
		},
	)
	if hasSpace {
		_ = saveWorkspaceSpaceSnapshot(cfg.CacheDir, lastSpace)
	}
	cancelled := runCtx.Err() != nil || (r.wasStopRequested() && gotSentinel && code == 130)
	finalizeRunResult(&result, start, cfg.OutputDir, cancelled, gotSentinel, code, waitErr)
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

func (r *Stage0Runner) runCleanWithCtx(runCtx context.Context, cfg BuilderConfig, targets []string, onLine func(string)) (res CleanResult) {
	start := time.Now()
	defer func() {
		res.Duration = time.Since(start).Round(time.Second).String()
	}()
	s0Targets, hostTargets, err := SplitCleanTargets(targets)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	res.Targets = append(append([]string(nil), s0Targets...), hostTargets...)

	cleanChroots, cerr := normalizeAndValidateCleanChroots(s0Targets, cfg.CleanChroots)
	if cerr != nil {
		res.Error = cerr.Error()
		return res
	}
	cleanImages, ierr := normalizeAndValidateCleanImages(s0Targets, cfg.CleanImages)
	if ierr != nil {
		res.Error = ierr.Error()
		return res
	}

	if len(s0Targets) > 0 {
		s0Cfg := cfg
		s0Cfg.CleanTargets = append([]string(nil), s0Targets...)
		s0Cfg.CleanChroots = cleanChroots
		s0Cfg.CleanImages = cleanImages
		if verr := s0Cfg.Validate("clean"); verr != nil {
			res.Error = verr.Error()
			return res
		}
		cleanCache, exists, verr := validateSafeHostDir(cfg.CacheDir)
		if verr != nil {
			res.Error = verr.Error()
			return res
		}
		bootVM := false
		if exists {
			if _, _, serr := statRegularWorkspace(cleanCache); serr == nil {
				bootVM = true
			} else if !errors.Is(serr, errWorkspaceNotFound) {
				res.Error = serr.Error()
				return res
			}
		}
		if !bootVM {
			emitCleanLine(onLine, "[host] No workspace.img found; Stage 0 workspace is already clean.")
		} else {
			runRes := r.runWithCtx(runCtx, "clean", s0Cfg, onLine)
			res.LogFile = runRes.LogFile
			if !runRes.Success {
				res.Error = runRes.Error
				return res
			}
		}
	}

	if len(hostTargets) > 0 {
		if runCtx.Err() != nil {
			res.Error = "operation cancelled"
			return res
		}
		removed, freed, cerr := cleanHostTargetsWithCtx(runCtx, cfg.CacheDir, cfg.OutputDir, cfg.LocalRepoPath, hostTargets, res.LogFile, onLine)
		res.RemovedFiles = removed
		res.FreedBytes = freed
		if cerr != nil {
			res.Error = cerr.Error()
			return res
		}
	}

	res.Success = true
	return res
}

// RunClean executes selective Stage 0 and/or host cleanup synchronously.
func (r *Stage0Runner) RunClean(ctx context.Context, cfg BuilderConfig, targets []string, onLine func(string)) CleanResult {
	runCtx, cancel, ok := r.tryStart(ctx, "clean")
	if !ok {
		return CleanResult{Targets: append([]string(nil), targets...), Error: "a Stage 0 operation is already running"}
	}
	defer r.finish(cancel)
	return r.runCleanWithCtx(runCtx, cfg, targets, onLine)
}
