package main

import (
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"matrixos/vector/lib/config"
	"matrixos/vector/lib/filesystems"
	"matrixos/vector/lib/imager"
	"matrixos/vector/lib/releaser"
	"matrixos/vector/lib/seeder"
	"matrixos/vector/lib/validation"
)

const (
	minDiskSizeGiB     = 20
	defaultDiskSizeGiB = 300
	maxDiskSizeGiB     = 2048
	bytesPerGiB        = int64(1024 * 1024 * 1024)

	minVMMemoryGiB             = 2
	defaultFallbackVMMemoryGiB = 8
	maxVMMemoryGiB             = 256

	defaultFallbackBootMemoryGiB = 4
	defaultMaxBootMemoryGiB      = 8

	minVMCPUs             = 1
	defaultFallbackVMCPUs = 4
	maxVMCPUs             = 128

	defaultMaxBootCPUs = 8

	defaultDiskCacheMode = "writeback"
	diskCacheModeUnsafe  = "unsafe"
)

func normalizeDiskCacheMode(mode string) (string, error) {
	switch strings.TrimSpace(mode) {
	case "", defaultDiskCacheMode:
		return defaultDiskCacheMode, nil
	case diskCacheModeUnsafe:
		return diskCacheModeUnsafe, nil
	default:
		return "", fmt.Errorf("invalid diskCacheMode %q (want %s or %s)", mode, defaultDiskCacheMode, diskCacheModeUnsafe)
	}
}

var (
	flavorRe       = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)
	branchRe       = regexp.MustCompile(`^([a-zA-Z0-9._/][a-zA-Z0-9._/-]*)?$`)
	gitRepoRe      = regexp.MustCompile(`^(https?|git|ssh|file)://\S+$`)
	ostreeRemoteRe = regexp.MustCompile(`^(https?|file)://\S+$`)
)

// VariantSummary describes a discovered release variant overlay.
type VariantSummary struct {
	Name       string `json:"name"`
	BaseSeeder string `json:"baseSeeder"`
}

// CustomProfileSummary reports validation status and detected contents of a custom profile dir.
type CustomProfileSummary struct {
	Valid        bool     `json:"valid"`
	Error        string   `json:"error,omitempty"`
	Hostname     string   `json:"hostname,omitempty"`
	Kargs        []string `json:"kargs,omitempty"`
	FlatpakMode  string   `json:"flatpakMode,omitempty"`
	FlatpakCount int      `json:"flatpakCount,omitempty"`
	HasUsr       bool     `json:"hasUsr"`
	HasOpt       bool     `json:"hasOpt"`
	HasEtc       bool     `json:"hasEtc"`
}

// BuilderConfig holds both matrixOS INI overrides and AppImage Stage 0 VM
// settings. It loads/saves standard INI files compatible with conf/matrixos.conf.
type BuilderConfig struct {
	// Pipeline selection
	Subcommand           string            `json:"subcommand"` // all, seeds, releases, images
	Flavors              []string          `json:"flavors"`
	OnlyVariants         []string          `json:"onlyVariants,omitempty"`
	SkipVariants         []string          `json:"skipVariants,omitempty"`
	ImagesUseLocalOstree bool              `json:"imagesUseLocalOstree"`
	IncludeFullBranches  bool              `json:"includeFullBranches"`
	Resume               bool              `json:"resume"`
	ForceSeeds           bool              `json:"forceSeeds"`
	ForceRelease         bool              `json:"forceRelease"`
	ForceImages          bool              `json:"forceImages"`
	SkipImages           bool              `json:"skipImages"`
	Verbose              bool              `json:"verbose"`
	SeederFsSync         bool              `json:"seederFsSync"`
	CommonFlags          string            `json:"commonFlags"`
	ExtraUse             string            `json:"extraUse"`
	CpuFlagsX86          string            `json:"cpuFlagsX86"`
	MakeOpts             string            `json:"makeOpts"`
	PortageFeatures      string            `json:"portageFeatures"`
	ExtraPackages        map[string]string `json:"extraPackages,omitempty"`

	// Repository & signing keys
	GitRepo              string `json:"gitRepo"`
	GitBranch            string `json:"gitBranch"`
	LocalRepoPath        string `json:"localRepoPath"`
	PrivateKeysDir       string `json:"privateKeysDir"`
	EnableGpg            bool   `json:"enableGpg"`
	OstreeRemoteUrl      string `json:"ostreeRemoteUrl,omitempty"`
	GenerateStaticDeltas bool   `json:"generateStaticDeltas,omitempty"`

	// Image & encryption
	Bootloader         string `json:"bootloader"`         // systemd-boot, grub
	BootFilesystemType string `json:"bootFilesystemType"` // vfat, btrfs
	ImageSize          string `json:"imageSize"`
	CreateQcow2        bool   `json:"createQcow2"`
	ImageTests         bool   `json:"imageTests"`
	Encryption         bool   `json:"encryption"`
	EncryptionKey      string `json:"encryptionKey"`

	// Personal image tweaks (--custom-dir + inline profile overrides)
	CustomDir         string `json:"customDir,omitempty"`
	CustomHostname    string `json:"customHostname,omitempty"`
	CustomKargs       string `json:"customKargs,omitempty"`
	CustomFlatpakMode string `json:"customFlatpakMode,omitempty"`
	CustomFlatpaks    string `json:"customFlatpaks,omitempty"`

	// Stage 0 VM, Boot & Test VM, and host storage
	VMMemoryGiB       int                          `json:"vmMemoryGiB"`
	VMCPUs            int                          `json:"vmCPUs"`
	BootMemoryGiB     int                          `json:"bootMemoryGiB"`
	BootCPUs          int                          `json:"bootCPUs"`
	BootDisplayMode   string                       `json:"bootDisplayMode,omitempty"`
	BootGPUModel      string                       `json:"bootGPUModel,omitempty"`
	BootNetworkMode   string                       `json:"bootNetworkMode,omitempty"`
	BootBridgeName    string                       `json:"bootBridgeName,omitempty"`
	BootAudioBackend  string                       `json:"bootAudioBackend,omitempty"`
	BootSharedDir     string                       `json:"bootSharedDir,omitempty"`
	BootUSBTablet     bool                         `json:"bootUSBTablet"`
	BootEnableTPM     bool                         `json:"bootEnableTPM"`
	BootUseKVM        bool                         `json:"bootUseKVM"`
	BootSSHPort       int                          `json:"bootSSHPort"`
	BootPersistWrites bool                         `json:"bootPersistWrites"`
	DiskSizeGiB       int                          `json:"diskSizeGiB"`
	DiskCacheMode     string                       `json:"diskCacheMode"`
	UseKVM            bool                         `json:"useKVM"`
	CacheDir          string                       `json:"cacheDir"`
	OutputDir         string                       `json:"outputDir"`
	ExtraSections     map[string]map[string]string `json:"extraSections,omitempty"` // preserved unknown INI sections/keys
	CleanTargets      []string                     `json:"cleanTargets,omitempty"`  // ephemeral for action="clean"; not saved to INI
	CleanChroots      []string                     `json:"cleanChroots,omitempty"`  // ephemeral for action="clean"; not saved to INI
	CleanImages       []string                     `json:"cleanImages,omitempty"`   // ephemeral for action="clean"; not saved to INI
	EnterTarget       string                       `json:"-"`                       // ephemeral for action="enter"
	EnterTerm         string                       `json:"-"`                       // ephemeral for action="enter"|"shell"
	EnterRows         int                          `json:"-"`                       // ephemeral for action="enter"|"shell"
	EnterCols         int                          `json:"-"`                       // ephemeral for action="enter"|"shell"
}

var (
	managedMatrixKeys = map[string]map[string]bool{
		"matrixOS": {
			"GitRepo": true,
		},
		"Seeder": {
			"FsSync":          true,
			"CommonFlags":     true,
			"ExtraUse":        true,
			"CpuFlagsX86":     true,
			"MakeOpts":        true,
			"PortageFeatures": true,
		},
		"Imager": {
			"Bootloader":         true,
			"BootFilesystemType": true,
			"ImageSize":          true,
			"CustomDir":          true,
			"CreateQcow2":        true,
			"ImageTests":         true,
			"Encryption":         true,
			"EncryptionKey":      true,
		},
		"Ostree": {
			"Gpg":       true,
			"RemoteUrl": true,
		},
		"Releaser": {
			"GenerateStaticDeltas": true,
		},
	}
	managedAppImageKeys = map[string]bool{
		"Subcommand":           true,
		"Flavors":              true,
		"OnlyVariants":         true,
		"SkipVariants":         true,
		"ImagesUseLocalOstree": true,
		"IncludeFullBranches":  true,
		"CustomHostname":       true,
		"CustomKargs":          true,
		"CustomFlatpakMode":    true,
		"CustomFlatpaks":       true,
		"Resume":               true,
		"ForceSeeds":           true,
		"ForceRelease":         true,
		"ForceImages":          true,
		"SkipImages":           true,
		"Verbose":              true,
		"GitBranch":            true,
		"LocalRepoPath":        true,
		"PrivateKeysDir":       true,
		"VMMemoryGiB":          true,
		"VMCPUs":               true,
		"BootMemoryGiB":        true,
		"BootCPUs":             true,
		"BootDisplayMode":      true,
		"BootGPUModel":         true,
		"BootNetworkMode":      true,
		"BootBridgeName":       true,
		"BootAudioBackend":     true,
		"BootSharedDir":        true,
		"BootUSBTablet":        true,
		"BootEnableTPM":        true,
		"BootUseKVM":           true,
		"BootSSHPort":          true,
		"BootPersistWrites":    true,
		"DiskSizeGiB":          true,
		"DiskCacheMode":        true,
		"UseKVM":               true,
		"CacheDir":             true,
		"OutputDir":            true,
	}
)

// loadBaseMatrixConfig discovers conf/matrixos.conf via the .matrixos marker
// starting from CWD, APPIMAGE dir, or the executable dir, falling back to the
// repo snapshot bundled inside the AppImage.
func loadBaseMatrixConfig() (ini *config.IniConfig, root string, isLocal bool) {
	localCandidates := []string{""}
	if appImage := os.Getenv("APPIMAGE"); appImage != "" {
		localCandidates = append(localCandidates, filepath.Dir(appImage))
	}
	if exe, err := os.Executable(); err == nil {
		localCandidates = append(localCandidates, filepath.Dir(exe))
	}
	for _, dir := range localCandidates {
		if ini, root := loadMatrixConfigFromDir(dir); ini != nil {
			return ini, root, true
		}
	}
	if bundled := ResolveAssets().RepoDir; bundled != "" {
		if ini, root := loadMatrixConfigFromDir(bundled); ini != nil {
			return ini, root, false
		}
	}
	return nil, "", false
}

func loadMatrixConfigFromDir(dir string) (*config.IniConfig, string) {
	markerDir, err := config.FindMarkerDir(dir)
	if err != nil || markerDir == "" {
		return nil, ""
	}
	ini, err := config.NewIniConfigFromDir(config.BaseConfigFileName, markerDir)
	if err != nil {
		return nil, ""
	}
	if err := ini.Load(); err != nil {
		return nil, ""
	}
	return ini, markerDir
}

func detectSeedersFromConfig(ini *config.IniConfig) ([]seeder.SeederInfo, error) {
	det, err := seeder.NewSeederDetector(ini)
	if err != nil {
		return nil, err
	}
	det.SetStderr(io.Discard)
	return det.Detect(nil, nil)
}

func detectFlavorsFromConfig(ini *config.IniConfig) []string {
	infos, err := detectSeedersFromConfig(ini)
	if err != nil || len(infos) == 0 {
		return nil
	}
	names := make([]string, 0, len(infos))
	for _, info := range infos {
		if isValidFlavor(info.Name) {
			names = append(names, info.Name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	sort.Strings(names)
	return names
}

// DiscoverFlavors returns sorted seeder names from localRepoPath, a detected
// host checkout, or the bundled AppImage repo snapshot (nil if none is found).
func DiscoverFlavors(localRepoPath string) []string {
	if trimmed := strings.TrimSpace(localRepoPath); trimmed != "" {
		if ini, _ := loadMatrixConfigFromDir(trimmed); ini != nil {
			if flavors := detectFlavorsFromConfig(ini); len(flavors) > 0 {
				return flavors
			}
		}
	}
	if ini, _, _ := loadBaseMatrixConfig(); ini != nil {
		if flavors := detectFlavorsFromConfig(ini); len(flavors) > 0 {
			return flavors
		}
	}
	return nil
}

func detectVariantsFromConfig(ini *config.IniConfig) []VariantSummary {
	infos, err := detectSeedersFromConfig(ini)
	if err != nil {
		return nil
	}
	variants, err := releaser.DetectVariants(ini, infos)
	if err != nil || len(variants) == 0 {
		return nil
	}
	out := make([]VariantSummary, len(variants))
	for i, v := range variants {
		out[i] = VariantSummary{Name: v.Name, BaseSeeder: v.BaseSeeder}
	}
	return out
}

// DiscoverVariants returns validated release variants discovered from localRepoPath,
// a detected host checkout, or the bundled AppImage repo snapshot.
func DiscoverVariants(localRepoPath string) []VariantSummary {
	if trimmed := strings.TrimSpace(localRepoPath); trimmed != "" {
		if ini, _ := loadMatrixConfigFromDir(trimmed); ini != nil {
			return detectVariantsFromConfig(ini)
		}
	}
	if ini, _, _ := loadBaseMatrixConfig(); ini != nil {
		return detectVariantsFromConfig(ini)
	}
	return nil
}

// InspectCustomProfileDir validates a host custom profile directory via imager.LoadCustomProfile.
func InspectCustomProfileDir(dir string) CustomProfileSummary {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return CustomProfileSummary{}
	}
	if hasControlChars(trimmed) {
		return CustomProfileSummary{Error: "custom profile path contains forbidden control character"}
	}
	cleanDir, exists, err := validateSafeHostDir(trimmed)
	if err != nil {
		return CustomProfileSummary{Error: err.Error()}
	}
	if !exists {
		return CustomProfileSummary{Error: fmt.Sprintf("directory does not exist: %s", cleanDir)}
	}
	p, err := imager.LoadCustomProfile(cleanDir)
	if err != nil {
		return CustomProfileSummary{Error: err.Error()}
	}
	return CustomProfileSummary{
		Valid:        true,
		Hostname:     p.Hostname,
		Kargs:        p.Kargs,
		FlatpakMode:  p.FlatpakMode,
		FlatpakCount: len(p.Flatpaks),
		HasUsr:       p.HasUsr,
		HasOpt:       p.HasOpt,
		HasEtc:       p.HasEtc,
	}
}

func detectLocalPrivateKeysDir(base *config.IniConfig, root string) string {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return ""
	}
	absRoot = filepath.Clean(absRoot)
	privPath := filepath.Join(absRoot, "private")
	if v, err := base.GetItem("matrixOS.PrivateGitRepoPath"); err == nil && v != "" {
		privPath = v
	}
	clean, err := validateInRepoPath("matrixOS.PrivateGitRepoPath", privPath, absRoot, false)
	if err != nil || !filesystems.DirectoryExists(clean) {
		return ""
	}
	if empty, err := filesystems.DirEmpty(clean); err == nil && !empty {
		return clean
	}
	return ""
}

func applyBaseMatrixDefaults(cfg *BuilderConfig, base *config.IniConfig, root string, applyPaths bool) {
	if applyPaths {
		artifactsRoot := filepath.Join(root, "out")
		if v, err := base.GetItem("matrixOS.ArtifactsRoot"); err == nil && v != "" {
			artifactsRoot = v
		}
		cfg.CacheDir = filepath.Join(artifactsRoot, "appimage", "cache")
		cfg.OutputDir = filepath.Join(artifactsRoot, "images")
		if v, err := base.GetItem("Imager.ImagesDir"); err == nil && v != "" {
			cfg.OutputDir = v
		}
		if privDir := detectLocalPrivateKeysDir(base, root); privDir != "" {
			cfg.PrivateKeysDir = privDir
		}
		if customDir, err := imager.NewImagerConfig(base).CustomDir(); err == nil && customDir != "" {
			if filesystems.DirectoryExists(customDir) {
				cfg.CustomDir = customDir
			}
		}
	}
	if flavors := detectFlavorsFromConfig(base); len(flavors) > 0 {
		cfg.Flavors = flavors
	}

	sc := seeder.NewSeederConfig(base)
	if b, err := sc.FsSync(); err == nil {
		cfg.SeederFsSync = b
	} else {
		cfg.SeederFsSync = true
	}
	if v, err := sc.CommonFlags(); err == nil && v != "" {
		cfg.CommonFlags = v
	}
	if v, err := sc.ExtraUse(); err == nil && v != "" {
		cfg.ExtraUse = v
	}
	if v, err := sc.CpuFlagsX86(); err == nil && v != "" {
		cfg.CpuFlagsX86 = v
	}
	if v, err := sc.MakeOpts(); err == nil && v != "" {
		cfg.MakeOpts = v
	}
	if v, err := sc.PortageFeatures(); err == nil && v != "" {
		cfg.PortageFeatures = v
	}
	for _, f := range cfg.Flavors {
		if pkgs, err := sc.ExtraPackages(f); err == nil && len(pkgs) > 0 {
			if cfg.ExtraPackages == nil {
				cfg.ExtraPackages = make(map[string]string)
			}
			cfg.ExtraPackages[f] = strings.Join(pkgs, " ")
		}
	}
	if v, err := base.GetItem("matrixOS.GitRepo"); err == nil && v != "" {
		cfg.GitRepo = v
	}
	if v, err := base.GetItem("Imager.Bootloader"); err == nil && v != "" {
		cfg.Bootloader = v
	}
	if v, err := base.GetItem("Imager.BootFilesystemType"); err == nil && v != "" {
		cfg.BootFilesystemType = v
	}
	if v, err := base.GetItem("Imager.ImageSize"); err == nil && v != "" {
		cfg.ImageSize = v
	}
	if b, err := base.GetBool("Imager.CreateQcow2"); err == nil {
		cfg.CreateQcow2 = b
	}
	if b, err := base.GetBool("Imager.ImageTests"); err == nil {
		cfg.ImageTests = b
	}
	if b, err := base.GetBool("Imager.Encryption"); err == nil {
		cfg.Encryption = b
		if b {
			if k, err := base.GetItem("Imager.EncryptionKey"); err == nil {
				cfg.EncryptionKey = k
			}
		}
	}
	// Enable GPG signing by default only when a non-empty local private/ repo was detected.
	if cfg.PrivateKeysDir != "" {
		if b, err := base.GetBool("Ostree.Gpg"); err == nil {
			cfg.EnableGpg = b
		}
	}
	if v, err := base.GetItem("Ostree.RemoteUrl"); err == nil && v != "" {
		cfg.OstreeRemoteUrl = v
	}
	if b, err := base.GetBool("Releaser.GenerateStaticDeltas"); err == nil {
		cfg.GenerateStaticDeltas = b
	}
}

func validateVMMemoryGiB(memGiB int) error {
	if memGiB < minVMMemoryGiB || memGiB > maxVMMemoryGiB {
		return fmt.Errorf("memoryGiB must be between %d and %d (got %d)", minVMMemoryGiB, maxVMMemoryGiB, memGiB)
	}
	return nil
}

func validateVMCPUs(cpus int) error {
	if cpus < minVMCPUs || cpus > maxVMCPUs {
		return fmt.Errorf("CPUs must be between %d and %d (got %d)", minVMCPUs, maxVMCPUs, cpus)
	}
	return nil
}

func validateVMResources(memGiB, cpus int) error {
	if err := validateVMMemoryGiB(memGiB); err != nil {
		return err
	}
	return validateVMCPUs(cpus)
}

func defaultVMMemoryGiB(availGiB int, hasAvail bool, totalGiB int) int {
	var basis int
	switch {
	case hasAvail:
		basis = availGiB
	case totalGiB > 0:
		basis = totalGiB
	default:
		return defaultFallbackVMMemoryGiB
	}
	return min(max(basis/2, minVMMemoryGiB), maxVMMemoryGiB)
}

func defaultVMCPUs(hostCPUs int) int {
	if hostCPUs <= 0 {
		return defaultFallbackVMCPUs
	}
	return min(max(hostCPUs/2, minVMCPUs), maxVMCPUs)
}

func defaultBootMemoryGiB(availGiB int, hasAvail bool, totalGiB int) int {
	if !hasAvail && totalGiB <= 0 {
		return defaultFallbackBootMemoryGiB
	}
	return min(defaultVMMemoryGiB(availGiB, hasAvail, totalGiB), defaultMaxBootMemoryGiB)
}

func defaultBootCPUs(hostCPUs int) int {
	return min(defaultVMCPUs(hostCPUs), defaultMaxBootCPUs)
}

// DefaultConfig returns defaults derived from the detected matrixOS root (or
// the embedded repo snapshot) and conf/matrixos.conf.
func DefaultConfig() BuilderConfig {
	totalRAM, availRAM, hasAvail := hostMemoryGiB()
	hostCPUs := runtime.NumCPU()
	cfg := BuilderConfig{
		Subcommand:           "all",
		ImagesUseLocalOstree: true,
		SeederFsSync:         false,
		VMMemoryGiB:          defaultVMMemoryGiB(availRAM, hasAvail, totalRAM),
		VMCPUs:               defaultVMCPUs(hostCPUs),
		BootMemoryGiB:        defaultBootMemoryGiB(availRAM, hasAvail, totalRAM),
		BootCPUs:             defaultBootCPUs(hostCPUs),
		BootDisplayMode:      "graphical",
		BootGPUModel:         "virtio-vga",
		BootNetworkMode:      "user",
		BootBridgeName:       "virbr0",
		BootAudioBackend:     "none",
		BootUSBTablet:        true,
		BootUseKVM:           true,
		BootSSHPort:          2222,
		DiskSizeGiB:          defaultDiskSizeGiB,
		DiskCacheMode:        defaultDiskCacheMode,
		UseKVM:               true,
	}

	if base, root, isLocal := loadBaseMatrixConfig(); base != nil {
		applyBaseMatrixDefaults(&cfg, base, root, isLocal)
		if isLocal {
			return cfg
		}
	}

	root, err := os.UserHomeDir()
	if err != nil || root == "" {
		root, _ = os.Getwd()
	} else {
		root = filepath.Join(root, "matrixos")
	}
	artifactsRoot := filepath.Join(root, "out")
	cfg.CacheDir = filepath.Join(artifactsRoot, "appimage", "cache")
	cfg.OutputDir = filepath.Join(artifactsRoot, "images")
	return cfg
}

func hasControlChars(s string) bool {
	return strings.ContainsAny(s, "\r\n\x00")
}

func isValidFlavor(f string) bool {
	return f != "" && flavorRe.MatchString(f) && !strings.Contains(f, "..")
}

func validateTermOptions(term string, rows, cols int) error {
	if term != "" && (len(term) > 64 || !shellTermRe.MatchString(term)) {
		return fmt.Errorf("invalid terminal type %q", term)
	}
	if rows < 0 || rows > maxTermSize || cols < 0 || cols > maxTermSize {
		return fmt.Errorf("invalid terminal size %dx%d", rows, cols)
	}
	return nil
}

func resolveEffectiveBootloader(localRepoPath string) string {
	var ini *config.IniConfig
	if trimmed := strings.TrimSpace(localRepoPath); trimmed != "" {
		ini, _ = loadMatrixConfigFromDir(trimmed)
	}
	if ini == nil {
		ini, _, _ = loadBaseMatrixConfig()
	}
	if ini != nil {
		if v, err := imager.NewImagerConfig(ini).Bootloader(); err == nil {
			return v
		}
	}
	return imager.SupportedBootloaders()[0]
}

// Validate checks all fields before serializing to run.env or 99-appimage.conf.
func (c BuilderConfig) Validate(action string) error {
	return c.validate(action, false)
}

func validateExtraSections(extra map[string]map[string]string) error {
	for sec, kv := range extra {
		trimmedSec := strings.TrimSpace(sec)
		if trimmedSec == "" || trimmedSec != sec || hasControlChars(sec) || strings.ContainsAny(sec, "[]") {
			return fmt.Errorf("invalid extra INI section name %q", sec)
		}
		if sec == "Seeder.ExtraPackages" {
			return fmt.Errorf("managed INI section %q is not allowed in extraSections", sec)
		}
		for k, v := range kv {
			trimmedKey := strings.TrimSpace(k)
			if trimmedKey == "" || trimmedKey != k || hasControlChars(k) || strings.Contains(k, "=") || strings.HasPrefix(trimmedKey, "#") || strings.HasPrefix(trimmedKey, ";") {
				return fmt.Errorf("invalid extra INI key %q in [%s]", k, sec)
			}
			if sec == "AppImage" && managedAppImageKeys[k] {
				return fmt.Errorf("managed INI key [%s].%s is not allowed in extraSections", sec, k)
			}
			if managed := managedMatrixKeys[sec]; managed != nil && managed[k] {
				return fmt.Errorf("managed INI key [%s].%s is not allowed in extraSections", sec, k)
			}
			if hasControlChars(v) {
				return fmt.Errorf("extra INI value for [%s].%s contains forbidden control character", sec, k)
			}
		}
	}
	return nil
}

func (c BuilderConfig) validate(action string, allowEmptyEncKey bool) error {
	switch action {
	case "build", "check", "clean-chroots", "list-chroots", "grow-workspace":
	case "clean":
		s0, err := validateStage0CleanTargets(c.CleanTargets)
		if err != nil {
			return err
		}
		if _, err := normalizeAndValidateCleanChroots(s0, c.CleanChroots); err != nil {
			return err
		}
		if _, err := normalizeAndValidateCleanImages(s0, c.CleanImages); err != nil {
			return err
		}
	case "enter":
		if !isValidChrootTarget(c.EnterTarget) {
			return fmt.Errorf("invalid enter target %q", c.EnterTarget)
		}
		if err := validateTermOptions(c.EnterTerm, c.EnterRows, c.EnterCols); err != nil {
			return err
		}
	case "shell":
		if c.EnterTarget != "" {
			return errors.New("enter target is not valid for shell action")
		}
		if err := validateTermOptions(c.EnterTerm, c.EnterRows, c.EnterCols); err != nil {
			return err
		}
	default:
		return fmt.Errorf("invalid action %q", action)
	}
	if action != "clean" && len(c.CleanChroots) > 0 {
		return errors.New("cleanChroots is only valid for clean action")
	}
	if action != "clean" && len(c.CleanImages) > 0 {
		return errors.New("cleanImages is only valid for clean action")
	}
	switch c.Subcommand {
	case "all", "seeds", "releases", "images":
	default:
		return fmt.Errorf("invalid subcommand %q (want all|seeds|releases|images)", c.Subcommand)
	}
	if c.Resume && c.ForceSeeds {
		return errors.New("resume and forceSeeds cannot both be enabled")
	}
	effectiveBL := c.Bootloader
	if effectiveBL == "" {
		effectiveBL = resolveEffectiveBootloader(c.LocalRepoPath)
	}
	if err := imager.ValidateBootloaderAndFilesystem(effectiveBL, c.BootFilesystemType); err != nil {
		return err
	}
	if c.ImageSize != "" {
		if hasControlChars(c.ImageSize) || strings.TrimSpace(c.ImageSize) != c.ImageSize ||
			strings.HasPrefix(c.ImageSize, "+") || strings.HasPrefix(c.ImageSize, "-") {
			return fmt.Errorf("invalid image size %q", c.ImageSize)
		}
		if sz, err := filesystems.ParseHumanSize(c.ImageSize); err != nil || sz <= 0 {
			return fmt.Errorf("invalid image size %q", c.ImageSize)
		}
	}
	for _, f := range c.Flavors {
		if !isValidFlavor(f) {
			return fmt.Errorf("invalid flavor %q", f)
		}
	}
	onlySet := make(map[string]bool, len(c.OnlyVariants))
	for _, v := range c.OnlyVariants {
		if err := releaser.ValidateVariantName(v); err != nil {
			return err
		}
		onlySet[v] = true
	}
	for _, v := range c.SkipVariants {
		if err := releaser.ValidateVariantName(v); err != nil {
			return err
		}
		if onlySet[v] {
			return fmt.Errorf("variant %q cannot be in both onlyVariants and skipVariants", v)
		}
	}
	for _, s := range []string{
		c.CustomDir, c.CustomHostname, c.CustomKargs, c.CustomFlatpakMode,
	} {
		if hasControlChars(s) {
			return fmt.Errorf("custom profile value contains forbidden control character")
		}
	}
	if strings.ContainsRune(c.CustomFlatpaks, 0) {
		return fmt.Errorf("custom profile value contains forbidden control character")
	}
	if h := strings.TrimSpace(c.CustomHostname); h != "" {
		if err := validation.ValidateHostname(h); err != nil {
			return err
		}
	}
	if c.CustomKargs != "" {
		if err := imager.ValidateKargs(c.CustomKargs); err != nil {
			return err
		}
	}
	if m := strings.TrimSpace(c.CustomFlatpakMode); m != "" {
		if err := imager.ValidateFlatpakMode(m); err != nil {
			return err
		}
	}
	if c.CustomFlatpaks != "" {
		if _, err := imager.ParseFlatpaks(c.CustomFlatpaks); err != nil {
			return err
		}
	}
	for _, check := range []struct {
		val string
		fn  func(string) error
	}{
		{c.CommonFlags, seeder.ValidateCommonFlags},
		{c.ExtraUse, seeder.ValidateExtraUse},
		{c.CpuFlagsX86, seeder.ValidateCpuFlagsX86},
		{c.MakeOpts, seeder.ValidateMakeOpts},
		{c.PortageFeatures, seeder.ValidatePortageFeatures},
	} {
		if err := check.fn(check.val); err != nil {
			return err
		}
	}
	for flavor, rawPkgs := range c.ExtraPackages {
		if strings.TrimSpace(rawPkgs) == "" {
			continue
		}
		if !isValidFlavor(flavor) {
			return fmt.Errorf("invalid extraPackages flavor %q", flavor)
		}
		if err := seeder.ValidateExtraPackages(rawPkgs); err != nil {
			return fmt.Errorf("extraPackages[%s]: %w", flavor, err)
		}
	}
	if u := strings.TrimSpace(c.OstreeRemoteUrl); u != "" && (hasControlChars(u) || !ostreeRemoteRe.MatchString(u)) {
		return fmt.Errorf("invalid Ostree.RemoteUrl %q (want http://, https://, or file://)", u)
	}
	if !branchRe.MatchString(c.GitBranch) || strings.Contains(c.GitBranch, "..") {
		return fmt.Errorf("invalid gitBranch value %q", c.GitBranch)
	}
	if c.GitRepo != "" && !gitRepoRe.MatchString(c.GitRepo) {
		return fmt.Errorf("invalid gitRepo URL %q (must start with https://, http://, git://, ssh://, or file://)", c.GitRepo)
	}
	if strings.TrimSpace(c.CacheDir) == "" {
		return fmt.Errorf("cacheDir cannot be empty")
	}
	if strings.TrimSpace(c.OutputDir) == "" {
		return fmt.Errorf("outputDir cannot be empty")
	}
	for _, s := range []string{
		c.GitRepo, c.GitBranch, c.LocalRepoPath, c.PrivateKeysDir,
		c.EncryptionKey, c.CacheDir, c.OutputDir,
	} {
		if hasControlChars(s) {
			return fmt.Errorf("config value contains forbidden control character")
		}
	}
	if c.Encryption && !allowEmptyEncKey && strings.TrimSpace(c.EncryptionKey) == "" {
		return fmt.Errorf("encryption is enabled but encryptionKey is empty")
	}
	if err := validateVMResources(c.VMMemoryGiB, c.VMCPUs); err != nil {
		return err
	}
	if c.BootMemoryGiB != 0 {
		if err := validateVMMemoryGiB(c.BootMemoryGiB); err != nil {
			return fmt.Errorf("boot %w", err)
		}
	}
	if c.BootCPUs != 0 {
		if err := validateVMCPUs(c.BootCPUs); err != nil {
			return fmt.Errorf("boot %w", err)
		}
	}
	if c.BootDisplayMode != "" {
		if err := validateDisplayMode(c.BootDisplayMode); err != nil {
			return err
		}
	}
	if c.BootGPUModel != "" {
		if err := validateGPUModel(c.BootGPUModel); err != nil {
			return err
		}
	}
	if c.BootNetworkMode != "" {
		bridge := c.BootBridgeName
		if c.BootNetworkMode == "bridge" && strings.TrimSpace(bridge) == "" {
			bridge = "virbr0"
		}
		if err := validateNetworkMode(c.BootNetworkMode, bridge); err != nil {
			return err
		}
	}
	if c.BootNetworkMode != "bridge" && c.BootBridgeName != "" && !bridgeNameRe.MatchString(c.BootBridgeName) {
		return fmt.Errorf("invalid bridgeName %q", c.BootBridgeName)
	}
	if c.BootAudioBackend != "" {
		effDisplay := c.BootDisplayMode
		if effDisplay == "" {
			effDisplay = "graphical"
		}
		if err := validateAudioBackend(c.BootAudioBackend, effDisplay); err != nil {
			return err
		}
	}
	if hasControlChars(c.BootSharedDir) {
		return errors.New("bootSharedDir contains forbidden control character")
	}
	if err := validateSSHPort(c.BootSSHPort); err != nil {
		return err
	}
	if err := validateExtraSections(c.ExtraSections); err != nil {
		return err
	}
	if _, err := validateDiskSizeGiB(c.DiskSizeGiB); err != nil {
		return err
	}
	if _, err := normalizeDiskCacheMode(c.DiskCacheMode); err != nil {
		return err
	}
	return nil
}

// onlySeedersCSV returns comma-separated deduplicated flavors when a strict subset is selected.
func (c BuilderConfig) onlySeedersCSV() string {
	seen := make(map[string]bool, len(c.Flavors))
	unique := make([]string, 0, len(c.Flavors))
	for _, f := range c.Flavors {
		if !seen[f] {
			seen[f] = true
			unique = append(unique, f)
		}
	}
	all := DiscoverFlavors(c.LocalRepoPath)
	if len(unique) == 0 {
		return ""
	}
	if len(all) > 0 && len(unique) == len(all) {
		allMatch := true
		for _, f := range all {
			if !seen[f] {
				allMatch = false
				break
			}
		}
		if allMatch {
			return ""
		}
	}
	return strings.Join(unique, ",")
}

// onlyReleasesCSV returns comma-separated release shortnames for Subcommand=="images"
// when a strict subset of discovered flavors/variants is selected, or "" to build all.
func (c BuilderConfig) onlyReleasesCSV() string {
	allFlavors := DiscoverFlavors(c.LocalRepoPath)
	allVariants := DiscoverVariants(c.LocalRepoPath)

	var selected []string
	seen := make(map[string]bool)
	addUnique := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		selected = append(selected, name)
	}

	flavorSet := make(map[string]bool, len(c.Flavors))
	for _, f := range c.Flavors {
		flavorSet[f] = true
		addUnique(seeder.SeederNameWithoutOrderPrefix(f))
	}

	allFlavorsSelected := len(allFlavors) == 0 && len(c.Flavors) == 0
	if len(allFlavors) > 0 {
		allFlavorsSelected = true
		for _, f := range allFlavors {
			if !flavorSet[f] {
				allFlavorsSelected = false
				break
			}
		}
	}

	allVariantsSelected := true
	if len(c.OnlyVariants) > 0 {
		onlySet := make(map[string]bool, len(c.OnlyVariants))
		for _, v := range c.OnlyVariants {
			onlySet[v] = true
			addUnique(v)
		}
		for _, v := range allVariants {
			if !onlySet[v.Name] {
				allVariantsSelected = false
				break
			}
		}
		if len(allVariants) == 0 {
			allVariantsSelected = false
		}
	} else {
		skipSet := make(map[string]bool, len(c.SkipVariants))
		for _, v := range c.SkipVariants {
			skipSet[v] = true
		}
		for _, v := range allVariants {
			if skipSet[v.Name] {
				allVariantsSelected = false
				continue
			}
			addUnique(v.Name)
		}
	}

	if allFlavorsSelected && allVariantsSelected {
		return ""
	}
	return strings.Join(selected, ",")
}

// normalizeCSVList trims, deduplicates (preserving order), and joins values with commas.
func normalizeCSVList(vals []string) string {
	seen := make(map[string]bool, len(vals))
	var out []string
	for _, v := range vals {
		t := strings.TrimSpace(v)
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	return strings.Join(out, ",")
}

func hasInlineCustomTweaks(c BuilderConfig) bool {
	if strings.TrimSpace(c.CustomHostname) != "" || strings.TrimSpace(c.CustomKargs) != "" {
		return true
	}
	if strings.TrimSpace(c.CustomFlatpaks) != "" {
		apps, err := imager.ParseFlatpaks(c.CustomFlatpaks)
		return err != nil || len(apps) > 0
	}
	return false
}

func subcommandBuildsImages(c BuilderConfig) bool {
	return c.Subcommand == "images" || (c.Subcommand == "all" && !c.SkipImages)
}

// RenderRunEnv renders a strict KEY=VALUE file parsed safely by stage0-init.sh.
func RenderRunEnv(action string, c BuilderConfig) (string, error) {
	if err := c.Validate(action); err != nil {
		return "", err
	}
	// When a local repo share is attached, skip remote GIT_REPO unless set.
	gitRepo := c.GitRepo
	if c.LocalRepoPath != "" {
		gitRepo = ""
	}
	lines := []string{
		"ACTION=" + action,
		"SUBCMD=" + c.Subcommand,
		"ONLY_SEEDERS=" + c.onlySeedersCSV(),
		"IMAGES_LOCAL_OSTREE=" + strconv.FormatBool(c.ImagesUseLocalOstree),
		"INCLUDE_FULL_BRANCHES=" + strconv.FormatBool(c.IncludeFullBranches),
		"RESUME=" + strconv.FormatBool(c.Resume),
		"FORCE_SEEDS=" + strconv.FormatBool(c.ForceSeeds),
		"FORCE_RELEASE=" + strconv.FormatBool(c.ForceRelease),
		"FORCE_IMAGES=" + strconv.FormatBool(c.ForceImages),
		"SKIP_IMAGES=" + strconv.FormatBool(c.SkipImages),
		"VERBOSE=" + strconv.FormatBool(c.Verbose),
		"GIT_REPO=" + gitRepo,
		"GIT_BRANCH=" + c.GitBranch,
	}
	if c.Subcommand == "images" {
		if or := c.onlyReleasesCSV(); or != "" {
			lines = append(lines, "ONLY_RELEASES="+or)
		}
	}
	if ov := normalizeCSVList(c.OnlyVariants); ov != "" {
		lines = append(lines, "ONLY_VARIANTS="+ov)
	}
	if sv := normalizeCSVList(c.SkipVariants); sv != "" {
		lines = append(lines, "SKIP_VARIANTS="+sv)
	}
	if action == "clean" {
		s0, err := validateStage0CleanTargets(c.CleanTargets)
		if err != nil {
			return "", err
		}
		lines = append(lines, "CLEAN_TARGETS="+strings.Join(s0, ","))
		if cleanChroots, err := normalizeAndValidateCleanChroots(s0, c.CleanChroots); err != nil {
			return "", err
		} else if len(cleanChroots) > 0 {
			lines = append(lines, "CLEAN_CHROOTS="+strings.Join(cleanChroots, ","))
		}
		if cleanImages, err := normalizeAndValidateCleanImages(s0, c.CleanImages); err != nil {
			return "", err
		} else if len(cleanImages) > 0 {
			lines = append(lines, "CLEAN_IMAGES="+strings.Join(cleanImages, ","))
		}
	}
	if action == "enter" || action == "shell" {
		rows, cols := clampTermSize(c.EnterRows, c.EnterCols)
		if action == "enter" {
			lines = append(lines, "ENTER_TARGET="+c.EnterTarget)
		}
		lines = append(lines,
			"ENTER_TERM="+sanitizeTerm(c.EnterTerm),
			"ENTER_ROWS="+strconv.Itoa(rows),
			"ENTER_COLS="+strconv.Itoa(cols),
		)
	}
	return strings.Join(lines, "\n") + "\n", nil
}

func writeSortedKeys(b *strings.Builder, sec map[string]string, skipKeys ...string) {
	if len(sec) == 0 {
		return
	}
	var skip map[string]bool
	if len(skipKeys) > 0 {
		skip = make(map[string]bool, len(skipKeys))
		for _, k := range skipKeys {
			skip[k] = true
		}
	}
	keys := make([]string, 0, len(sec))
	for k := range sec {
		if skip[k] {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(b, "%s=%s\n", k, sec[k])
	}
}

// RenderDropInConf renders a conf/matrixos.conf.d/99-appimage.conf overlay.
func RenderDropInConf(c BuilderConfig) (string, error) {
	return renderDropInConf(c, false)
}

func renderDropInConf(c BuilderConfig, allowEmptyEncKey bool) (string, error) {
	if err := c.validate("build", allowEmptyEncKey); err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("# Generated by matrixOS Builder AppImage.\n")
	if (c.GitRepo != "" && c.LocalRepoPath == "") || len(c.ExtraSections["matrixOS"]) > 0 {
		b.WriteString("\n[matrixOS]\n")
		if c.GitRepo != "" && c.LocalRepoPath == "" {
			fmt.Fprintf(&b, "GitRepo=%s\n", c.GitRepo)
		}
		writeSortedKeys(&b, c.ExtraSections["matrixOS"])
	}
	b.WriteString("\n[Seeder]\n")
	fmt.Fprintf(&b, "FsSync=%t\n", c.SeederFsSync)
	for _, kv := range [][2]string{
		{"CommonFlags", strings.TrimSpace(c.CommonFlags)},
		{"ExtraUse", strings.TrimSpace(c.ExtraUse)},
		{"CpuFlagsX86", strings.TrimSpace(c.CpuFlagsX86)},
		{"MakeOpts", strings.TrimSpace(c.MakeOpts)},
		{"PortageFeatures", strings.TrimSpace(c.PortageFeatures)},
	} {
		if kv[1] != "" {
			fmt.Fprintf(&b, "%s=%s\n", kv[0], kv[1])
		}
	}
	if c.LocalRepoPath != "" {
		b.WriteString("UseLocalGitRepoInsideChroot=true\n")
		writeSortedKeys(&b, c.ExtraSections["Seeder"], "UseLocalGitRepoInsideChroot")
	} else {
		writeSortedKeys(&b, c.ExtraSections["Seeder"])
	}
	if len(c.ExtraPackages) > 0 {
		flavors := make([]string, 0, len(c.ExtraPackages))
		for f, raw := range c.ExtraPackages {
			if strings.TrimSpace(raw) != "" {
				flavors = append(flavors, f)
			}
		}
		if len(flavors) > 0 {
			sort.Strings(flavors)
			b.WriteString("\n[Seeder.ExtraPackages]\n")
			for _, f := range flavors {
				pkgs, err := seeder.ParseExtraPackages(c.ExtraPackages[f])
				if err != nil {
					return "", fmt.Errorf("extraPackages[%s]: %w", f, err)
				}
				if len(pkgs) > 0 {
					fmt.Fprintf(&b, "%s=%s\n", f, strings.Join(pkgs, " "))
				}
			}
		}
	}
	b.WriteString("\n[Imager]\n")
	if c.Bootloader != "" {
		fmt.Fprintf(&b, "Bootloader=%s\n", c.Bootloader)
	}
	if c.BootFilesystemType != "" {
		fmt.Fprintf(&b, "BootFilesystemType=%s\n", c.BootFilesystemType)
	}
	if c.ImageSize != "" {
		fmt.Fprintf(&b, "ImageSize=%s\n", c.ImageSize)
	}
	if cd := strings.TrimSpace(c.CustomDir); cd != "" {
		fmt.Fprintf(&b, "CustomDir=%s\n", cd)
	}
	fmt.Fprintf(&b, "CreateQcow2=%t\n", c.CreateQcow2)
	fmt.Fprintf(&b, "ImageTests=%t\n", c.ImageTests)
	fmt.Fprintf(&b, "Encryption=%t\n", c.Encryption)
	if c.Encryption && c.EncryptionKey != "" {
		fmt.Fprintf(&b, "EncryptionKey=%s\n", c.EncryptionKey)
	}
	writeSortedKeys(&b, c.ExtraSections["Imager"])
	b.WriteString("\n[Ostree]\n")
	fmt.Fprintf(&b, "Gpg=%t\n", c.EnableGpg)
	if u := strings.TrimSpace(c.OstreeRemoteUrl); u != "" {
		fmt.Fprintf(&b, "RemoteUrl=%s\n", u)
	}
	writeSortedKeys(&b, c.ExtraSections["Ostree"])

	b.WriteString("\n[Releaser]\n")
	fmt.Fprintf(&b, "GenerateStaticDeltas=%t\n", c.GenerateStaticDeltas)
	writeSortedKeys(&b, c.ExtraSections["Releaser"])

	var otherSecs []string
	for sec, kv := range c.ExtraSections {
		if len(kv) == 0 || sec == "AppImage" || sec == "Seeder.ExtraPackages" || managedMatrixKeys[sec] != nil {
			continue
		}
		otherSecs = append(otherSecs, sec)
	}
	sort.Strings(otherSecs)
	for _, sec := range otherSecs {
		fmt.Fprintf(&b, "\n[%s]\n", sec)
		writeSortedKeys(&b, c.ExtraSections[sec])
	}
	return b.String(), nil
}

func captureExtraSections(raw map[string]map[string]string) map[string]map[string]string {
	var extra map[string]map[string]string
	add := func(sec, k, v string) {
		if extra == nil {
			extra = make(map[string]map[string]string)
		}
		if extra[sec] == nil {
			extra[sec] = make(map[string]string)
		}
		extra[sec][k] = v
	}
	for sec, kv := range raw {
		if sec == "" || sec == "Seeder.ExtraPackages" {
			continue
		}
		for k, v := range kv {
			if sec == "AppImage" {
				if !managedAppImageKeys[k] {
					add(sec, k, v)
				}
				continue
			}
			if sec == "Seeder" && k == "UseLocalGitRepoInsideChroot" && raw["AppImage"]["LocalRepoPath"] != "" {
				continue
			}
			if managed := managedMatrixKeys[sec]; managed != nil && managed[k] {
				continue
			}
			add(sec, k, v)
		}
	}
	return extra
}

// LoadConfig loads a matrixOS INI config (via matrixos/vector/lib/config)
// plus an optional [AppImage] section onto DefaultConfig().
func LoadConfig(path string) (BuilderConfig, error) {
	cfg := DefaultConfig()
	raw, err := config.LoadConfig(path)
	if err != nil {
		return cfg, fmt.Errorf("failed to read config %s: %w", path, err)
	}
	if err := applyRawMatrixSections(&cfg, raw); err != nil {
		return cfg, fmt.Errorf("failed to parse config %s: %w", path, err)
	}
	applyAppImageSection(&cfg, raw["AppImage"])
	cfg.ExtraSections = captureExtraSections(raw)
	return cfg, nil
}

func setStr(dst *string, sec map[string]string, key string, allowEmpty bool) {
	if v, ok := sec[key]; ok && (allowEmpty || v != "") {
		*dst = v
	}
}

func setBool(dst *bool, sec map[string]string, key string) {
	if v := sec[key]; v != "" {
		*dst = v == "true"
	}
}

func setPosInt(dst *int, sec map[string]string, key string) {
	if n, err := strconv.Atoi(sec[key]); err == nil && n > 0 {
		*dst = n
	}
}

func setNonNegInt(dst *int, sec map[string]string, key string) {
	v, ok := sec[key]
	if !ok || strings.TrimSpace(v) == "" {
		return
	}
	if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 0 {
		*dst = n
	}
}

func applyRawMatrixSections(cfg *BuilderConfig, raw map[string]map[string]string) error {
	if m := raw["matrixOS"]; m != nil {
		setStr(&cfg.GitRepo, m, "GitRepo", false)
	}
	if sd := raw["Seeder"]; sd != nil {
		if v, ok := sd["FsSync"]; ok && strings.TrimSpace(v) != "" {
			b, err := seeder.ParseFsSync(v)
			if err != nil {
				return err
			}
			cfg.SeederFsSync = b
		}
		for _, field := range []struct {
			key      string
			dst      *string
			validate func(string) error
		}{
			{"CommonFlags", &cfg.CommonFlags, seeder.ValidateCommonFlags},
			{"ExtraUse", &cfg.ExtraUse, seeder.ValidateExtraUse},
			{"CpuFlagsX86", &cfg.CpuFlagsX86, seeder.ValidateCpuFlagsX86},
			{"MakeOpts", &cfg.MakeOpts, seeder.ValidateMakeOpts},
			{"PortageFeatures", &cfg.PortageFeatures, seeder.ValidatePortageFeatures},
		} {
			if v, ok := sd[field.key]; ok {
				if err := field.validate(v); err != nil {
					return err
				}
				*field.dst = strings.TrimSpace(v)
			}
		}
	}
	if ep := raw["Seeder.ExtraPackages"]; ep != nil {
		for flavor, val := range ep {
			if !isValidFlavor(flavor) {
				return fmt.Errorf("invalid Seeder.ExtraPackages flavor %q", flavor)
			}
			if strings.TrimSpace(val) == "" {
				delete(cfg.ExtraPackages, flavor)
				continue
			}
			pkgs, err := seeder.ParseExtraPackages(val)
			if err != nil {
				return fmt.Errorf("Seeder.ExtraPackages.%s: %w", flavor, err)
			}
			if len(pkgs) > 0 {
				if cfg.ExtraPackages == nil {
					cfg.ExtraPackages = make(map[string]string)
				}
				cfg.ExtraPackages[flavor] = strings.Join(pkgs, " ")
			}
		}
	}
	if im := raw["Imager"]; im != nil {
		setStr(&cfg.Bootloader, im, "Bootloader", false)
		setStr(&cfg.BootFilesystemType, im, "BootFilesystemType", false)
		setStr(&cfg.ImageSize, im, "ImageSize", false)
		setStr(&cfg.CustomDir, im, "CustomDir", true)
		setBool(&cfg.CreateQcow2, im, "CreateQcow2")
		setBool(&cfg.ImageTests, im, "ImageTests")
		setBool(&cfg.Encryption, im, "Encryption")
		if cfg.Encryption {
			setStr(&cfg.EncryptionKey, im, "EncryptionKey", false)
		} else {
			cfg.EncryptionKey = ""
		}
	}
	if ot := raw["Ostree"]; ot != nil {
		setBool(&cfg.EnableGpg, ot, "Gpg")
		setStr(&cfg.OstreeRemoteUrl, ot, "RemoteUrl", false)
	}
	if rel := raw["Releaser"]; rel != nil {
		setBool(&cfg.GenerateStaticDeltas, rel, "GenerateStaticDeltas")
	}
	return nil
}

func applyAppImageSection(cfg *BuilderConfig, sec map[string]string) {
	if sec == nil {
		return
	}
	setStr(&cfg.Subcommand, sec, "Subcommand", false)
	parseCSVField := func(key string) ([]string, bool) {
		v, ok := sec[key]
		if !ok {
			return nil, false
		}
		var list []string
		for _, part := range strings.Split(v, ",") {
			if p := strings.TrimSpace(part); p != "" {
				list = append(list, p)
			}
		}
		return list, true
	}
	if list, ok := parseCSVField("OnlyVariants"); ok {
		cfg.OnlyVariants = list
	}
	if list, ok := parseCSVField("SkipVariants"); ok {
		cfg.SkipVariants = list
	}
	if list, ok := parseCSVField("Flavors"); ok {
		if len(list) > 0 {
			cfg.Flavors = list
		} else if (cfg.Subcommand == "releases" || cfg.Subcommand == "images") && len(cfg.OnlyVariants) > 0 {
			cfg.Flavors = nil
		}
	}
	setBool(&cfg.ImagesUseLocalOstree, sec, "ImagesUseLocalOstree")
	setBool(&cfg.IncludeFullBranches, sec, "IncludeFullBranches")
	setStr(&cfg.CustomHostname, sec, "CustomHostname", true)
	setStr(&cfg.CustomKargs, sec, "CustomKargs", true)
	setStr(&cfg.CustomFlatpakMode, sec, "CustomFlatpakMode", true)
	setStr(&cfg.CustomFlatpaks, sec, "CustomFlatpaks", true)
	setBool(&cfg.Resume, sec, "Resume")
	setBool(&cfg.ForceSeeds, sec, "ForceSeeds")
	setBool(&cfg.ForceRelease, sec, "ForceRelease")
	setBool(&cfg.ForceImages, sec, "ForceImages")
	setBool(&cfg.SkipImages, sec, "SkipImages")
	setBool(&cfg.Verbose, sec, "Verbose")
	setStr(&cfg.GitBranch, sec, "GitBranch", true)
	setStr(&cfg.LocalRepoPath, sec, "LocalRepoPath", true)
	setStr(&cfg.PrivateKeysDir, sec, "PrivateKeysDir", true)
	setPosInt(&cfg.VMMemoryGiB, sec, "VMMemoryGiB")
	setPosInt(&cfg.VMCPUs, sec, "VMCPUs")
	setPosInt(&cfg.BootMemoryGiB, sec, "BootMemoryGiB")
	setPosInt(&cfg.BootCPUs, sec, "BootCPUs")
	setStr(&cfg.BootDisplayMode, sec, "BootDisplayMode", false)
	setStr(&cfg.BootGPUModel, sec, "BootGPUModel", false)
	setStr(&cfg.BootNetworkMode, sec, "BootNetworkMode", false)
	setStr(&cfg.BootBridgeName, sec, "BootBridgeName", true)
	setStr(&cfg.BootAudioBackend, sec, "BootAudioBackend", false)
	setStr(&cfg.BootSharedDir, sec, "BootSharedDir", true)
	setBool(&cfg.BootUSBTablet, sec, "BootUSBTablet")
	setBool(&cfg.BootEnableTPM, sec, "BootEnableTPM")
	setBool(&cfg.BootUseKVM, sec, "BootUseKVM")
	setNonNegInt(&cfg.BootSSHPort, sec, "BootSSHPort")
	setBool(&cfg.BootPersistWrites, sec, "BootPersistWrites")
	setPosInt(&cfg.DiskSizeGiB, sec, "DiskSizeGiB")
	setStr(&cfg.DiskCacheMode, sec, "DiskCacheMode", false)
	setBool(&cfg.UseKVM, sec, "UseKVM")
	setStr(&cfg.CacheDir, sec, "CacheDir", false)
	setStr(&cfg.OutputDir, sec, "OutputDir", false)
}

// DefaultSessionConfigPath returns the per-user auto-saved session config path.
func DefaultSessionConfigPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil || strings.TrimSpace(dir) == "" {
		return "", fmt.Errorf("cannot determine user config directory: %w", err)
	}
	return filepath.Join(dir, "matrixos", "builder-session.conf"), nil
}

// LoadSessionConfig loads an auto-saved session config if present.
func LoadSessionConfig(path string) (BuilderConfig, bool, error) {
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return DefaultConfig(), false, nil
		}
		return DefaultConfig(), false, err
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		return DefaultConfig(), false, err
	}
	return cfg, true, nil
}

// SaveSessionConfig writes session preferences atomically with mode 0600 and
// strips EncryptionKey so secrets are never silently persisted on disk.
func SaveSessionConfig(path string, cfg BuilderConfig) error {
	sanitized := cfg
	sanitized.EncryptionKey = ""
	if im := sanitized.ExtraSections["Imager"]; im != nil {
		if _, hasKey := im["EncryptionKey"]; hasKey {
			return errors.New("managed INI key [Imager].EncryptionKey is not allowed in extraSections")
		}
	}
	return saveConfig(path, sanitized, true, true)
}

// SaveConfig writes a portable INI profile (0600 when EncryptionKey is set).
func SaveConfig(path string, cfg BuilderConfig) error {
	return saveConfig(path, cfg, false, false)
}

func isHostLocalPath(s string) bool {
	t := strings.TrimSpace(s)
	return filepath.IsAbs(t) || t == "~" || strings.HasPrefix(t, "~/")
}

var urlAuthorityUserRe = regexp.MustCompile(`^([a-zA-Z][a-zA-Z0-9+.-]*://)[^/\s?#]*@`)

func sanitizeURLForSharing(raw string, clearFile bool) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(trimmed), "file://") {
		if clearFile {
			return ""
		}
		return "<redacted-path>"
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		if urlAuthorityUserRe.MatchString(trimmed) {
			return urlAuthorityUserRe.ReplaceAllString(trimmed, "$1")
		}
		if clearFile && strings.Contains(trimmed, "://") && strings.Contains(trimmed, "@") {
			return ""
		}
		return trimmed
	}
	if u.User != nil {
		u.User = nil
		return u.String()
	}
	return trimmed
}

func isSensitiveConfigKey(key string) bool {
	lower := strings.ToLower(key)
	if strings.Contains(lower, "publickey") {
		return false
	}
	for _, needle := range []string{"key", "secret", "token", "pass", "auth", "cred", "cookie", "bearer"} {
		if strings.Contains(lower, needle) {
			return true
		}
	}
	return false
}

// SanitizeConfigForSharing returns a copy of cfg (with copied maps) with
// EncryptionKey, host-specific paths, URL credentials, and sensitive
// ExtraSections entries redacted.
func SanitizeConfigForSharing(cfg BuilderConfig) BuilderConfig {
	out := cfg
	out.EncryptionKey = ""
	out.LocalRepoPath = ""
	out.PrivateKeysDir = ""
	out.BootSharedDir = ""
	if isHostLocalPath(out.CustomDir) {
		out.CustomDir = ""
	}
	if isHostLocalPath(out.CacheDir) {
		out.CacheDir = "out/appimage/cache"
	}
	if isHostLocalPath(out.OutputDir) {
		out.OutputDir = "out/images"
	}
	out.GitRepo = sanitizeURLForSharing(out.GitRepo, true)
	out.OstreeRemoteUrl = sanitizeURLForSharing(out.OstreeRemoteUrl, true)
	if cfg.ExtraPackages != nil {
		out.ExtraPackages = make(map[string]string, len(cfg.ExtraPackages))
		for k, v := range cfg.ExtraPackages {
			out.ExtraPackages[k] = v
		}
	}
	if cfg.ExtraSections != nil {
		out.ExtraSections = make(map[string]map[string]string, len(cfg.ExtraSections))
		for sec, kv := range cfg.ExtraSections {
			copied := make(map[string]string, len(kv))
			for k, v := range kv {
				if sec == "Imager" && k == "EncryptionKey" {
					continue
				}
				switch {
				case v != "" && isSensitiveConfigKey(k):
					copied[k] = "<redacted>"
				case isHostLocalPath(v):
					copied[k] = "<redacted-path>"
				default:
					copied[k] = sanitizeURLForSharing(v, false)
				}
			}
			if len(copied) > 0 {
				out.ExtraSections[sec] = copied
			}
		}
	}
	return out
}

func renderPortableConfig(cfg BuilderConfig, allowEmptyEncKey bool) (string, error) {
	if err := cfg.validate("build", allowEmptyEncKey); err != nil {
		return "", err
	}
	dropIn, err := renderDropInConf(cfg, allowEmptyEncKey)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(dropIn)
	b.WriteString("\n[AppImage]\n")
	fmt.Fprintf(&b, "Subcommand=%s\n", cfg.Subcommand)
	fmt.Fprintf(&b, "Flavors=%s\n", strings.Join(cfg.Flavors, ","))
	fmt.Fprintf(&b, "ImagesUseLocalOstree=%t\n", cfg.ImagesUseLocalOstree)
	fmt.Fprintf(&b, "IncludeFullBranches=%t\n", cfg.IncludeFullBranches)
	if ov := normalizeCSVList(cfg.OnlyVariants); ov != "" {
		fmt.Fprintf(&b, "OnlyVariants=%s\n", ov)
	}
	if sv := normalizeCSVList(cfg.SkipVariants); sv != "" {
		fmt.Fprintf(&b, "SkipVariants=%s\n", sv)
	}
	if h := strings.TrimSpace(cfg.CustomHostname); h != "" {
		fmt.Fprintf(&b, "CustomHostname=%s\n", h)
	}
	if k := strings.Join(strings.Fields(cfg.CustomKargs), " "); k != "" {
		fmt.Fprintf(&b, "CustomKargs=%s\n", k)
	}
	if m := strings.TrimSpace(cfg.CustomFlatpakMode); m != "" {
		fmt.Fprintf(&b, "CustomFlatpakMode=%s\n", m)
	}
	if cfg.CustomFlatpaks != "" {
		if apps, err := imager.ParseFlatpaks(cfg.CustomFlatpaks); err == nil && len(apps) > 0 {
			fmt.Fprintf(&b, "CustomFlatpaks=%s\n", strings.Join(apps, " "))
		}
	}
	fmt.Fprintf(&b, "Resume=%t\n", cfg.Resume)
	fmt.Fprintf(&b, "ForceSeeds=%t\n", cfg.ForceSeeds)
	fmt.Fprintf(&b, "ForceRelease=%t\n", cfg.ForceRelease)
	fmt.Fprintf(&b, "ForceImages=%t\n", cfg.ForceImages)
	fmt.Fprintf(&b, "SkipImages=%t\n", cfg.SkipImages)
	fmt.Fprintf(&b, "Verbose=%t\n", cfg.Verbose)
	fmt.Fprintf(&b, "GitBranch=%s\n", cfg.GitBranch)
	fmt.Fprintf(&b, "LocalRepoPath=%s\n", cfg.LocalRepoPath)
	fmt.Fprintf(&b, "PrivateKeysDir=%s\n", cfg.PrivateKeysDir)
	fmt.Fprintf(&b, "VMMemoryGiB=%d\n", cfg.VMMemoryGiB)
	fmt.Fprintf(&b, "VMCPUs=%d\n", cfg.VMCPUs)
	if cfg.BootMemoryGiB > 0 {
		fmt.Fprintf(&b, "BootMemoryGiB=%d\n", cfg.BootMemoryGiB)
	}
	if cfg.BootCPUs > 0 {
		fmt.Fprintf(&b, "BootCPUs=%d\n", cfg.BootCPUs)
	}
	if cfg.BootDisplayMode != "" {
		fmt.Fprintf(&b, "BootDisplayMode=%s\n", cfg.BootDisplayMode)
	}
	if cfg.BootGPUModel != "" {
		fmt.Fprintf(&b, "BootGPUModel=%s\n", cfg.BootGPUModel)
	}
	if cfg.BootNetworkMode != "" {
		fmt.Fprintf(&b, "BootNetworkMode=%s\n", cfg.BootNetworkMode)
	}
	if cfg.BootBridgeName != "" {
		fmt.Fprintf(&b, "BootBridgeName=%s\n", cfg.BootBridgeName)
	}
	if cfg.BootAudioBackend != "" {
		fmt.Fprintf(&b, "BootAudioBackend=%s\n", cfg.BootAudioBackend)
	}
	if cfg.BootSharedDir != "" {
		fmt.Fprintf(&b, "BootSharedDir=%s\n", cfg.BootSharedDir)
	}
	fmt.Fprintf(&b, "BootUSBTablet=%t\n", cfg.BootUSBTablet)
	fmt.Fprintf(&b, "BootEnableTPM=%t\n", cfg.BootEnableTPM)
	fmt.Fprintf(&b, "BootUseKVM=%t\n", cfg.BootUseKVM)
	fmt.Fprintf(&b, "BootSSHPort=%d\n", cfg.BootSSHPort)
	fmt.Fprintf(&b, "BootPersistWrites=%t\n", cfg.BootPersistWrites)
	cacheMode, err := normalizeDiskCacheMode(cfg.DiskCacheMode)
	if err != nil {
		return "", err
	}
	fmt.Fprintf(&b, "DiskSizeGiB=%d\n", cfg.DiskSizeGiB)
	fmt.Fprintf(&b, "DiskCacheMode=%s\n", cacheMode)
	fmt.Fprintf(&b, "UseKVM=%t\n", cfg.UseKVM)
	fmt.Fprintf(&b, "CacheDir=%s\n", cfg.CacheDir)
	fmt.Fprintf(&b, "OutputDir=%s\n", cfg.OutputDir)
	writeSortedKeys(&b, cfg.ExtraSections["AppImage"])
	return b.String(), nil
}

// RenderSanitizedConfig renders a portable INI profile safe for sharing in bug
// reports (redacting EncryptionKey, credentials, and host-specific paths).
func RenderSanitizedConfig(cfg BuilderConfig) (string, error) {
	body, err := renderPortableConfig(SanitizeConfigForSharing(cfg), true)
	if err != nil {
		return "", err
	}
	return "# Sanitized for sharing: EncryptionKey and host-specific paths redacted.\n" + body, nil
}

func saveConfig(path string, cfg BuilderConfig, allowEmptyEncKey, forcePrivateMode bool) error {
	content, err := renderPortableConfig(cfg, allowEmptyEncKey)
	if err != nil {
		return err
	}

	mode := os.FileMode(0o644)
	if forcePrivateMode || cfg.EncryptionKey != "" {
		mode = 0o600
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// Write atomically via a 0600 temp file so overwriting an existing 0644
	// file never leaves EncryptionKey world-readable.
	tmp, err := os.CreateTemp(dir, ".matrixos-cfg-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.WriteString(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if mode != 0o600 {
		if err := tmp.Chmod(mode); err != nil {
			_ = tmp.Close()
			return err
		}
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
