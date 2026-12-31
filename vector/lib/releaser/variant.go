package releaser

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"matrixos/vector/lib/config"
	"matrixos/vector/lib/filesystems"
	"matrixos/vector/lib/ostree"
	"matrixos/vector/lib/seeder"
	"matrixos/vector/lib/validation"
)

var (
	validVariantName    = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	validBaseSeederName = regexp.MustCompile(`^[0-9]{2}-[a-z0-9][a-z0-9_-]*$`)
)

// VariantInfo describes a validated multi-variant release overlay directory
// under Releaser.VariantsDir (1 seed -> N OSTree branches).
type VariantInfo struct {
	Name        string
	Dir         string
	BaseSeeder  string
	Hostname    string
	HasRootfs   bool
	HasServices bool
	HasHook     bool
}

// ChrootDirForVariantImageDir computes the staging directory for a variant
// release, keeping the OstreeRootfsSuffix so AppImage release cleaners remove it.
func ChrootDirForVariantImageDir(chrootDir, variantName string) string {
	return chrootDir + "--" + variantName + OstreeRootfsSuffix
}

// ValidateVariantName validates that name is a safe single-segment variant name.
func ValidateVariantName(name string) error {
	if !validVariantName.MatchString(name) {
		return fmt.Errorf("invalid variant name %q", name)
	}
	return nil
}

// LoadVariantByName resolves name strictly as a direct child of
// Releaser.VariantsDir, loads it, and validates it against repo rules
// (full-branch suffix and, when knownSeeders is non-empty, BaseSeeder/collision checks).
func LoadVariantByName(cfg config.IConfig, name string, knownSeeders []seeder.SeederInfo) (*VariantInfo, error) {
	if err := ValidateVariantName(name); err != nil {
		return nil, err
	}
	variantsDir, err := NewReleaserConfig(cfg).VariantsDir()
	if err != nil {
		return nil, err
	}
	if variantsDir == "" {
		return nil, fmt.Errorf("variant %q requested but Releaser.VariantsDir is not set", name)
	}
	v, err := LoadVariant(filepath.Join(variantsDir, name))
	if err != nil {
		return nil, err
	}
	fullSuffix, err := ostree.FullBranchSuffixFromConfig(cfg)
	if err != nil {
		return nil, err
	}
	seederNames, seederShortnames := indexSeeders(knownSeeders)
	if err := validateVariantAgainstRepo(v, fullSuffix, seederNames, seederShortnames); err != nil {
		return nil, err
	}
	return v, nil
}

// LoadVariant reads and validates a single variant overlay directory.
func LoadVariant(dir string) (*VariantInfo, error) {
	cleanDir := filepath.Clean(dir)
	info, err := os.Lstat(cleanDir)
	if err != nil {
		return nil, fmt.Errorf("variant directory %s: %w", cleanDir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return nil, fmt.Errorf("variant path %s must be a real directory (not a symlink or file)", cleanDir)
	}

	name := filepath.Base(cleanDir)
	if err := ValidateVariantName(name); err != nil {
		return nil, fmt.Errorf("%w in %s", err, cleanDir)
	}
	v := &VariantInfo{Name: name, Dir: cleanDir}
	if err := loadVariantConf(v, filepath.Join(cleanDir, "variant.conf")); err != nil {
		return nil, err
	}
	if err := inspectVariantEntries(v); err != nil {
		return nil, err
	}
	return v, nil
}

func loadVariantConf(v *VariantInfo, path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("failed to stat %s: %w", path, err)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("%s must be a regular file (not a symlink or directory)", path)
	}
	ini, err := config.LoadConfig(path)
	if err != nil {
		return fmt.Errorf("failed to parse %s: %w", path, err)
	}
	for section, entries := range ini {
		if section == "" && len(entries) == 0 {
			continue
		}
		if section != "Variant" {
			return fmt.Errorf("unknown section [%s] in %s (only [Variant] is allowed)", section, path)
		}
		for k, val := range entries {
			switch k {
			case "BaseSeeder":
				v.BaseSeeder = val
			case "Hostname":
				v.Hostname = val
			default:
				return fmt.Errorf("unknown key %q in [Variant] section of %s", k, path)
			}
		}
	}
	if !validBaseSeederName.MatchString(v.BaseSeeder) {
		return fmt.Errorf("invalid or missing BaseSeeder %q in %s", v.BaseSeeder, path)
	}
	if v.Hostname != "" {
		if err := validation.ValidateHostname(v.Hostname); err != nil {
			return fmt.Errorf("in %s: %w", path, err)
		}
	}
	return nil
}

func inspectVariantEntries(v *VariantInfo) error {
	rootfsDir := filepath.Join(v.Dir, "rootfs")
	if fi, err := os.Lstat(rootfsDir); err == nil {
		if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
			return fmt.Errorf("%s must be a real directory (not a symlink or file)", rootfsDir)
		}
		v.HasRootfs = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	servicesPath := filepath.Join(v.Dir, "services.conf")
	if fi, err := os.Lstat(servicesPath); err == nil {
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("%s must be a regular file", servicesPath)
		}
		actions, err := parseServicesFile(servicesPath)
		if err != nil {
			return fmt.Errorf("failed to parse %s: %w", servicesPath, err)
		}
		if err := validateServiceActions(actions, servicesPath); err != nil {
			return err
		}
		v.HasServices = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	hookPath := filepath.Join(v.Dir, "hook.sh")
	if fi, err := os.Lstat(hookPath); err == nil {
		if !fi.Mode().IsRegular() || fi.Mode().Perm()&0111 == 0 {
			return fmt.Errorf("%s must be a regular executable file", hookPath)
		}
		v.HasHook = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// DetectVariants discovers and validates variant overlays under Releaser.VariantsDir.
// Missing or empty VariantsDir returns (nil, nil). When knownSeeders is non-empty,
// every variant's BaseSeeder must exist and its name must not collide with any
// base seeder's branch shortname.
func DetectVariants(cfg config.IConfig, knownSeeders []seeder.SeederInfo) ([]VariantInfo, error) {
	variantsDir, err := NewReleaserConfig(cfg).VariantsDir()
	if err != nil {
		return nil, err
	}
	if variantsDir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(variantsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to read variants dir %s: %w", variantsDir, err)
	}
	var fullSuffix string
	seederNames, seederShortnames := indexSeeders(knownSeeders)

	var variants []VariantInfo
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		entryPath := filepath.Join(variantsDir, name)
		fi, err := os.Lstat(entryPath)
		if err != nil {
			return nil, err
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("variant entry %s must not be a symlink", entryPath)
		}
		if !fi.IsDir() {
			continue // ignore README.md, .gitkeep, etc.
		}
		if fullSuffix == "" {
			fullSuffix, err = ostree.FullBranchSuffixFromConfig(cfg)
			if err != nil {
				return nil, err
			}
		}
		v, err := LoadVariant(entryPath)
		if err != nil {
			return nil, err
		}
		if err := validateVariantAgainstRepo(v, fullSuffix, seederNames, seederShortnames); err != nil {
			return nil, err
		}
		variants = append(variants, *v)
	}
	sort.Slice(variants, func(i, j int) bool { return variants[i].Name < variants[j].Name })
	return variants, nil
}

func indexSeeders(knownSeeders []seeder.SeederInfo) (names, shortnames map[string]bool) {
	names = make(map[string]bool, len(knownSeeders))
	shortnames = make(map[string]bool, len(knownSeeders))
	for _, s := range knownSeeders {
		names[s.Name] = true
		shortnames[seeder.SeederNameWithoutOrderPrefix(s.Name)] = true
	}
	return names, shortnames
}

func validateVariantAgainstRepo(v *VariantInfo, fullSuffix string, seederNames, seederShortnames map[string]bool) error {
	if strings.HasSuffix(v.Name, "-"+fullSuffix) {
		return fmt.Errorf("variant %q must not end with full branch suffix -%s", v.Name, fullSuffix)
	}
	if len(seederNames) == 0 {
		return nil
	}
	if !seederNames[v.BaseSeeder] {
		return fmt.Errorf("variant %q references unknown BaseSeeder %q", v.Name, v.BaseSeeder)
	}
	if seederShortnames[v.Name] {
		return fmt.Errorf("variant %q collides with existing base seeder branch shortname", v.Name)
	}
	return nil
}

// ResolveVariantBaseRef maps a stripped (non-"-full") variant branch ref
// (e.g. "matrixos/amd64/dev/gnome-htpc") to its base flavor ref
// ("matrixos/amd64/dev/gnome") when a matching variant directory exists under
// Releaser.VariantsDir. Returns ("", false, nil) for non-variant refs.
func ResolveVariantBaseRef(cfg config.IConfig, ref string) (string, bool, error) {
	if cfg == nil || ref == "" {
		return "", false, nil
	}
	short := ostree.BranchShortname(ref)
	if !validVariantName.MatchString(short) {
		return "", false, nil
	}
	variantsDir, err := NewReleaserConfig(cfg).VariantsDir()
	if err != nil {
		return "", false, err
	}
	if variantsDir == "" {
		return "", false, nil
	}
	variantDir := filepath.Join(variantsDir, short)
	if _, err := os.Lstat(variantDir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	v, err := LoadVariant(variantDir)
	if err != nil {
		return "", false, err
	}
	fullSuffix, err := ostree.FullBranchSuffixFromConfig(cfg)
	if err != nil {
		return "", false, err
	}
	if err := validateVariantAgainstRepo(v, fullSuffix, nil, nil); err != nil {
		return "", false, err
	}
	baseShort := seeder.SeederNameWithoutOrderPrefix(v.BaseSeeder)
	baseRef, err := ostree.ReplaceBranchShortname(ref, baseShort)
	if err != nil {
		return "", false, err
	}
	return baseRef, true, nil
}

// baseRef returns the base flavor ref used for looking up base services and hooks.
// For non-variant releases it matches cleanAndStripRef().
func (r *Releaser) baseRef() (string, error) {
	ref, err := r.cleanAndStripRef()
	if err != nil {
		return "", err
	}
	if r.variant == nil {
		return ref, nil
	}
	return ostree.ReplaceBranchShortname(ref, seeder.SeederNameWithoutOrderPrefix(r.variant.BaseSeeder))
}

// ApplyVariantOverlay merges the variant's optional rootfs/ overlay into
// r.imageDir before SetupServices and ReleaseHook execute.
func (r *Releaser) ApplyVariantOverlay() error {
	if r.variant == nil || !r.variant.HasRootfs {
		return nil
	}
	if err := checkImageDir(r.imageDir); err != nil {
		return err
	}
	srcDir := filepath.Join(r.variant.Dir, "rootfs")
	r.Print("Applying variant %s rootfs overlay from %s ...\n", r.variant.Name, srcDir)
	return filesystems.MergeDirIntoRoot(srcDir, r.imageDir, r.imageDir)
}
