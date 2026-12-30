package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

const compileFlagsStateFile = "compile-flags-state.json"

// CompileSettings captures compile-time settings that affect built artifacts
// inside Stage 0 chroots and shared binpkgs (MAKEOPTS is intentionally excluded).
type CompileSettings struct {
	CommonFlags     string            `json:"commonFlags"`
	ExtraUse        string            `json:"extraUse"`
	CpuFlagsX86     string            `json:"cpuFlagsX86"`
	PortageFeatures string            `json:"portageFeatures"`
	ExtraPackages   map[string]string `json:"extraPackages,omitempty"`
}

// CompileFlagsConflict describes a mismatch between requested compile settings
// and existing Stage 0 / host binpkgs artifacts.
type CompileFlagsConflict struct {
	HasConflict      bool            `json:"hasConflict"`
	Previous         CompileSettings `json:"previous"`
	Current          CompileSettings `json:"current"`
	ChangedFields    []string        `json:"changedFields,omitempty"`
	WorkspaceExists  bool            `json:"workspaceExists"`
	HostBinpkgsPath  string          `json:"hostBinpkgsPath,omitempty"`
	HostBinpkgsCount int             `json:"hostBinpkgsCount,omitempty"`
	HostBinpkgsBytes int64           `json:"hostBinpkgsBytes,omitempty"`
}

func normalizeFlagTokens(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func normalizeExtraPackagesMap(m map[string]string) map[string]string {
	var out map[string]string
	for k, v := range m {
		normKey := strings.TrimSpace(k)
		normVal := normalizeFlagTokens(v)
		if normKey == "" || normVal == "" {
			continue
		}
		if out == nil {
			out = make(map[string]string)
		}
		out[normKey] = normVal
	}
	return out
}

func normalizeCompileSettings(cs CompileSettings) CompileSettings {
	return CompileSettings{
		CommonFlags:     normalizeFlagTokens(cs.CommonFlags),
		ExtraUse:        normalizeFlagTokens(cs.ExtraUse),
		CpuFlagsX86:     normalizeFlagTokens(cs.CpuFlagsX86),
		PortageFeatures: normalizeFlagTokens(cs.PortageFeatures),
		ExtraPackages:   normalizeExtraPackagesMap(cs.ExtraPackages),
	}
}

// CompileSettingsFromConfig extracts normalized artifact-affecting compile settings.
func CompileSettingsFromConfig(cfg BuilderConfig) CompileSettings {
	return normalizeCompileSettings(CompileSettings{
		CommonFlags:     cfg.CommonFlags,
		ExtraUse:        cfg.ExtraUse,
		CpuFlagsX86:     cfg.CpuFlagsX86,
		PortageFeatures: cfg.PortageFeatures,
		ExtraPackages:   cfg.ExtraPackages,
	})
}

// Equal reports whether two CompileSettings match after whitespace normalization.
func (c CompileSettings) Equal(other CompileSettings) bool {
	a := normalizeCompileSettings(c)
	b := normalizeCompileSettings(other)
	if a.CommonFlags != b.CommonFlags ||
		a.ExtraUse != b.ExtraUse ||
		a.CpuFlagsX86 != b.CpuFlagsX86 ||
		a.PortageFeatures != b.PortageFeatures ||
		len(a.ExtraPackages) != len(b.ExtraPackages) {
		return false
	}
	for k, v := range a.ExtraPackages {
		if b.ExtraPackages[k] != v {
			return false
		}
	}
	return true
}

// DiffLabels returns human-readable labels for each field that differs from prev.
func (c CompileSettings) DiffLabels(prev CompileSettings) []string {
	cur := normalizeCompileSettings(c)
	old := normalizeCompileSettings(prev)
	var out []string
	if cur.CommonFlags != old.CommonFlags {
		out = append(out, "COMMON_FLAGS")
	}
	if cur.ExtraUse != old.ExtraUse {
		out = append(out, "Extra USE")
	}
	if cur.CpuFlagsX86 != old.CpuFlagsX86 {
		out = append(out, "CPU_FLAGS_X86")
	}
	if cur.PortageFeatures != old.PortageFeatures {
		out = append(out, "Portage FEATURES")
	}
	keys := make(map[string]bool, len(cur.ExtraPackages)+len(old.ExtraPackages))
	for k := range cur.ExtraPackages {
		keys[k] = true
	}
	for k := range old.ExtraPackages {
		keys[k] = true
	}
	var flavors []string
	for k := range keys {
		if cur.ExtraPackages[k] != old.ExtraPackages[k] {
			flavors = append(flavors, k)
		}
	}
	sort.Strings(flavors)
	for _, f := range flavors {
		out = append(out, fmt.Sprintf("Extra Packages (%s)", f))
	}
	return out
}

// LoadCompileSettings reads the last-built compile settings stamp from cacheDir.
// Returns (zero, false, nil) when the stamp file does not exist.
func LoadCompileSettings(cacheDir string) (CompileSettings, bool, error) {
	data, ok, err := readRegularCacheFile(cacheDir, compileFlagsStateFile)
	if err != nil || !ok {
		return CompileSettings{}, false, err
	}
	var cs CompileSettings
	if err := json.Unmarshal(data, &cs); err != nil {
		return CompileSettings{}, false, fmt.Errorf("invalid %s: %w", compileFlagsStateFile, err)
	}
	return normalizeCompileSettings(cs), true, nil
}

// SaveCompileSettings atomically persists cs to <cacheDir>/compile-flags-state.json.
func SaveCompileSettings(cacheDir string, cs CompileSettings) error {
	return writeJSONCacheFile(cacheDir, compileFlagsStateFile, normalizeCompileSettings(cs))
}

func subcommandBuildsSeeds(subcommand string) bool {
	return subcommand == "" || subcommand == "all" || subcommand == "seeds"
}

func hasHostBinpkgs(cacheDir, localRepoPath string) bool {
	layout, err := resolveHostSeederCacheLayout(cacheDir, localRepoPath, true)
	if err != nil {
		return true // fail closed: keep stamp rather than risk silent default/custom mix
	}
	if layout.binpkgs == "" {
		return false
	}
	count, _, partialErr := scanDirTreeUsage(layout.binpkgs, workspaceExcludePath(cacheDir))
	if partialErr != "" {
		return true // fail closed
	}
	return count > 0
}

// CheckCompileFlagsConflict detects whether requested compile settings differ
// from existing Stage 0 workspace or shared host binpkgs artifacts.
func CheckCompileFlagsConflict(cfg BuilderConfig) (CompileFlagsConflict, error) {
	if !subcommandBuildsSeeds(cfg.Subcommand) {
		return CompileFlagsConflict{}, nil
	}
	if hasControlChars(cfg.CacheDir) || hasControlChars(cfg.OutputDir) || hasControlChars(cfg.LocalRepoPath) {
		return CompileFlagsConflict{}, errors.New("path contains forbidden control character")
	}
	trimmedCache := strings.TrimSpace(cfg.CacheDir)
	if trimmedCache == "" {
		return CompileFlagsConflict{}, nil
	}
	cleanCache, exists, err := validateSafeHostDir(trimmedCache)
	if err != nil {
		return CompileFlagsConflict{}, err
	}

	wsExists := false
	if exists {
		if _, _, wsErr := statRegularWorkspace(cleanCache); wsErr == nil {
			wsExists = true
		} else if !errors.Is(wsErr, errWorkspaceNotFound) {
			return CompileFlagsConflict{}, wsErr
		}
	}

	var binpkgsPath string
	var binpkgsCount int
	var binpkgsBytes int64
	if strings.TrimSpace(cfg.PrivateKeysDir) != "" {
		layout, _, _, err := validateCacheLayoutForClean(cleanCache, cfg.OutputDir, cfg.LocalRepoPath)
		if err != nil {
			return CompileFlagsConflict{}, err
		}
		if layout.binpkgs != "" {
			wsExclude := workspaceExcludePath(cleanCache)
			p, cnt, sz, scanErr := inspectOneSeederCache(layout, layout.binpkgs, cleanCache, cfg.OutputDir, wsExclude)
			if scanErr != "" {
				return CompileFlagsConflict{}, errors.New(scanErr)
			}
			binpkgsPath, binpkgsCount, binpkgsBytes = p, cnt, sz
		}
	}

	if !wsExists && binpkgsCount == 0 {
		return CompileFlagsConflict{}, nil
	}

	prev, _, err := LoadCompileSettings(cleanCache)
	if err != nil {
		return CompileFlagsConflict{}, err
	}
	cur := CompileSettingsFromConfig(cfg)
	if cur.Equal(prev) {
		return CompileFlagsConflict{}, nil
	}
	return CompileFlagsConflict{
		HasConflict:      true,
		Previous:         prev,
		Current:          cur,
		ChangedFields:    cur.DiffLabels(prev),
		WorkspaceExists:  wsExists,
		HostBinpkgsPath:  binpkgsPath,
		HostBinpkgsCount: binpkgsCount,
		HostBinpkgsBytes: binpkgsBytes,
	}, nil
}
