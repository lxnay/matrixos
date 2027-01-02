package seeder

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"matrixos/vector/lib/config"
)

// SeederConfig provides seeder configuration accessors. It wraps a
// config.IConfig and exposes the parsed, validated values that callers
// outside the seeder package need (parallelism settings, paths, etc.).
//
// Seeder embeds *SeederConfig, so all accessors are available on a
// Seeder instance as well. Callers that only need configuration (not
// build operations) can create a SeederConfig directly via
// NewSeederConfig.
type SeederConfig struct {
	cfg config.IConfig
}

// NewSeederConfig creates a new SeederConfig instance.
func NewSeederConfig(cfg config.IConfig) *SeederConfig {
	return &SeederConfig{cfg: cfg}
}

// configItem retrieves a non-empty config string or returns an error.
func (c *SeederConfig) configItem(key string) (string, error) {
	return config.GetRequiredItem(c.cfg, key)
}

// --- Config getters exposed to external callers via SeederConfig ---

func (c *SeederConfig) ParamsExecutableName() (string, error) {
	return c.configItem("Seeder.ParamsExecutableName")
}

func (c *SeederConfig) PrivateGitRepoPath() (string, error) {
	return c.configItem("matrixOS.PrivateGitRepoPath")
}

func (c *SeederConfig) DefaultPrivateGitRepoPath() (string, error) {
	return c.configItem("matrixOS.DefaultPrivateGitRepoPath")
}

// Parallelism returns the maximum number of seeders to build in parallel.
// Defaults to 1 (sequential) if not set or invalid.
func (c *SeederConfig) Parallelism() (int, error) {
	return config.GetParallelism(c.cfg, "Seeder.Parallelism")
}

// MaxMemoryGiB returns the maximum total memory (in GiB) to allocate across
// all parallel workers. 0 means use all available system memory.
func (c *SeederConfig) MaxMemoryGiB() (int, error) {
	v, err := c.cfg.GetItem("Seeder.MaxMemoryGiB")
	if err != nil {
		return 0, nil
	}
	trimmed := strings.TrimSpace(v)
	if trimmed == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil {
		return 0, fmt.Errorf("invalid Seeder.MaxMemoryGiB %q: %w", v, err)
	}
	if n < 0 {
		return 0, nil
	}
	return n, nil
}

// MaxCores returns the maximum number of CPU cores to allocate across all parallel
// workers. 0 means use all available cores.
func (c *SeederConfig) MaxCores() (int, error) {
	v, err := c.cfg.GetItem("Seeder.MaxCores")
	if err != nil {
		return 0, nil
	}
	trimmed := strings.TrimSpace(v)
	if trimmed == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil {
		return 0, fmt.Errorf("invalid Seeder.MaxCores %q: %w", v, err)
	}
	if n < 0 {
		return 0, nil
	}
	return n, nil
}

// CoresMultiplier returns the CPU cores oversubscription multiplier.
// Values > 1.0 allow overlapping cpuset ranges between workers, giving
// each worker more cores than a strict partition. Defaults to 1.0.
func (c *SeederConfig) CoresMultiplier() (float64, error) {
	v, err := c.cfg.GetItem("Seeder.CoresMultiplier")
	if err != nil || strings.TrimSpace(v) == "" {
		return 1.0, nil
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil {
		return 0, fmt.Errorf("invalid Seeder.CoresMultiplier %q: %w", v, err)
	}
	if f < 0.1 {
		return 0.1, nil
	}
	return f, nil
}

// ParseFsSync parses a Seeder.FsSync configuration string. Empty or
// whitespace-only values default to false.
func ParseFsSync(v string) (bool, error) {
	trimmed := strings.TrimSpace(v)
	switch trimmed {
	case "", "false":
		return false, nil
	case "true":
		return true, nil
	default:
		return true, fmt.Errorf("invalid Seeder.FsSync %q (expected \"true\" or \"false\")", v)
	}
}

// FsSync reports whether sync syscalls should execute normally inside
// ephemeral seeder chroots. Defaults to false if unset or empty.
func (c *SeederConfig) FsSync() (bool, error) {
	v, err := c.cfg.GetItem("Seeder.FsSync")
	if err != nil {
		return false, nil
	}
	return ParseFsSync(v)
}

// CommonFlagsPreset describes a selectable COMMON_FLAGS preset for UIs and configs.
type CommonFlagsPreset struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Flags string `json:"flags"`
}

// CommonFlagsPresets returns the canonical COMMON_FLAGS presets.
func CommonFlagsPresets() []CommonFlagsPreset {
	return []CommonFlagsPreset{
		{ID: "default", Label: "Default (from make.conf)", Flags: ""},
		{ID: "x86-64-v2", Label: "x86-64-v2 (compat)", Flags: "-O2 -pipe -march=x86-64-v2"},
		{ID: "x86-64-v3", Label: "x86-64-v3 (AVX2, default)", Flags: "-O2 -pipe -march=x86-64-v3"},
		{ID: "x86-64-v4", Label: "x86-64-v4 (AVX-512)", Flags: "-O2 -pipe -march=x86-64-v4"},
		{ID: "native", Label: "native (this CPU only)", Flags: "-O2 -pipe -march=native"},
	}
}

var (
	commonFlagsRe    = regexp.MustCompile(`^[A-Za-z0-9_=.,:/+ -]+$`)
	extraUseTokRe    = regexp.MustCompile(`^[-+]?[A-Za-z0-9][A-Za-z0-9+_@-]*$`)
	cpuFlagsX86TokRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
	portageFeatTokRe = regexp.MustCompile(`^-?[a-z0-9][a-z0-9_-]*$`)
	portageSetRe     = regexp.MustCompile(`^@[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	portageAtomRe    = regexp.MustCompile(`^(?:[<>]=?|[=~])?[A-Za-z0-9+_.-]+/[A-Za-z0-9+_.-]+(?::[A-Za-z0-9+_./=-]+)?(?:::[A-Za-z0-9_.-]+)?$`)
)

func rejectControlChars(field, v string) error {
	if strings.ContainsAny(v, "\r\n\x00") {
		return fmt.Errorf("invalid %s: contains forbidden control character", field)
	}
	return nil
}

func validateFlagString(field, v string, re *regexp.Regexp) error {
	if err := rejectControlChars(field, v); err != nil {
		return err
	}
	trimmed := strings.TrimSpace(v)
	if trimmed == "" {
		return nil
	}
	if !re.MatchString(trimmed) {
		return fmt.Errorf("invalid %s %q: contains disallowed characters", field, v)
	}
	return nil
}

func validateTokenList(field, v string, re *regexp.Regexp) error {
	if err := rejectControlChars(field, v); err != nil {
		return err
	}
	for _, tok := range strings.Fields(v) {
		if !re.MatchString(tok) {
			return fmt.Errorf("invalid %s token %q", field, tok)
		}
	}
	return nil
}

// ValidateCommonFlags validates Seeder.CommonFlags.
func ValidateCommonFlags(v string) error {
	return validateFlagString("Seeder.CommonFlags", v, commonFlagsRe)
}

// ValidateExtraUse validates Seeder.ExtraUse.
func ValidateExtraUse(v string) error {
	return validateTokenList("Seeder.ExtraUse", v, extraUseTokRe)
}

// ValidateCpuFlagsX86 validates Seeder.CpuFlagsX86.
func ValidateCpuFlagsX86(v string) error {
	return validateTokenList("Seeder.CpuFlagsX86", v, cpuFlagsX86TokRe)
}

// ValidateMakeOpts validates Seeder.MakeOpts.
func ValidateMakeOpts(v string) error {
	return validateFlagString("Seeder.MakeOpts", v, commonFlagsRe)
}

// ValidatePortageFeatures validates Seeder.PortageFeatures.
func ValidatePortageFeatures(v string) error {
	return validateTokenList("Seeder.PortageFeatures", v, portageFeatTokRe)
}

// ParseExtraPackages splits, validates, and deduplicates whitespace-separated Portage atoms/sets.
func ParseExtraPackages(v string) ([]string, error) {
	if err := rejectControlChars("Seeder.ExtraPackages", v); err != nil {
		return nil, err
	}
	tokens := strings.Fields(v)
	if len(tokens) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(tokens))
	out := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		if strings.HasPrefix(tok, "-") {
			return nil, fmt.Errorf("invalid extra package %q: flags starting with '-' are not allowed", tok)
		}
		if strings.Contains(tok, "..") {
			return nil, fmt.Errorf("invalid extra package %q: '..' is not allowed", tok)
		}
		if !portageSetRe.MatchString(tok) && !portageAtomRe.MatchString(tok) {
			return nil, fmt.Errorf("invalid extra package %q: expected category/pkg atom or @set", tok)
		}
		if !seen[tok] {
			seen[tok] = true
			out = append(out, tok)
		}
	}
	return out, nil
}

// ValidateExtraPackages validates a whitespace-separated list of Portage atoms/sets.
func ValidateExtraPackages(v string) error {
	_, err := ParseExtraPackages(v)
	return err
}

func (c *SeederConfig) optionalValidatedItem(key string, validate func(string) error) (string, error) {
	v, err := c.cfg.GetItem(key)
	if err != nil {
		return "", nil
	}
	if err := validate(v); err != nil {
		return "", err
	}
	return strings.TrimSpace(v), nil
}

func (c *SeederConfig) CommonFlags() (string, error) {
	return c.optionalValidatedItem("Seeder.CommonFlags", ValidateCommonFlags)
}

func (c *SeederConfig) ExtraUse() (string, error) {
	return c.optionalValidatedItem("Seeder.ExtraUse", ValidateExtraUse)
}

func (c *SeederConfig) CpuFlagsX86() (string, error) {
	return c.optionalValidatedItem("Seeder.CpuFlagsX86", ValidateCpuFlagsX86)
}

func (c *SeederConfig) MakeOpts() (string, error) {
	return c.optionalValidatedItem("Seeder.MakeOpts", ValidateMakeOpts)
}

func (c *SeederConfig) PortageFeatures() (string, error) {
	return c.optionalValidatedItem("Seeder.PortageFeatures", ValidatePortageFeatures)
}

func (c *SeederConfig) ExtraPackages(seederName string) ([]string, error) {
	if seederName == "" {
		return nil, nil
	}
	v, err := c.cfg.GetItem("Seeder.ExtraPackages." + seederName)
	if err != nil {
		return nil, nil
	}
	return ParseExtraPackages(v)
}

func (c *SeederConfig) PhasesStateDir() (string, error) {
	return c.configItem("Seeder.ChrootSeedersPhasesStateDir")
}

// --- Internal config getters (only used by Seeder methods) ---

func (s *Seeder) UseLocalGitRepoInsideChroot() (bool, error) {
	return s.cfg.GetBool("Seeder.UseLocalGitRepoInsideChroot")
}

func (s *Seeder) DeleteDotGitFromGitRepo() (bool, error) {
	return s.cfg.GetBool("Seeder.DeleteDotGitFromGitRepo")
}

func (s *Seeder) GitCloneArgs() (string, error) {
	return s.configItem("Seeder.GitCloneArgs")
}

func (s *Seeder) ChrootMetadataDir() (string, error) {
	return s.configItem("Seeder.ChrootMetadataDir")
}

func (s *Seeder) ChrootMetadataDirBuildFileName() (string, error) {
	return s.configItem("Seeder.ChrootMetadataDirBuildFileName")
}

func (s *Seeder) BuildMetadataFile() (string, error) {
	dir, err := s.ChrootMetadataDir()
	if err != nil {
		return "", err
	}
	fileName, err := s.ChrootMetadataDirBuildFileName()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, fileName), nil
}

func (s *Seeder) PreppersPhasesStateDir() (string, error) {
	return s.configItem("Seeder.ChrootPreppersPhasesStateDir")
}

func (s *Seeder) SeederDoneFlagFilePrefix() (string, error) {
	return s.configItem("Seeder.ChrootSeederDoneFlagFileNamePrefix")
}

func (s *Seeder) PrivateExampleGitRepo() (string, error) {
	return s.configItem("matrixOS.PrivateExampleGitRepo")
}

func (s *Seeder) LockDir() (string, error) {
	return s.configItem("Seeder.LocksDir")
}

func (s *Seeder) LockWaitSeconds() (string, error) {
	return s.configItem("Seeder.LockWaitSeconds")
}

func (s *Seeder) Stage3DownloadUrl() (string, error) {
	return s.configItem("Seeder.Stage3DownloadUrl")
}

func (s *Seeder) DownloadsDir() (string, error) {
	return s.configItem("Seeder.DownloadsDir")
}

func (s *Seeder) DistfilesDir() (string, error) {
	return s.configItem("Seeder.DistfilesDir")
}

func (s *Seeder) BinpkgsDir() (string, error) {
	return s.configItem("Seeder.BinpkgsDir")
}

func (s *Seeder) GpgKeysDir() (string, error) {
	return s.configItem("Seeder.GpgKeysDir")
}

func (s *SeederConfig) DevDir() (string, error) {
	return s.configItem("matrixOS.Root")
}

func (s *Seeder) DefaultDevDir() (string, error) {
	return s.configItem("matrixOS.DefaultRoot")
}

func (s *Seeder) GitRepo() (string, error) {
	return s.configItem("matrixOS.GitRepo")
}

// ErrInvalidSeedsVersioningCadence indicates an unsupported Seeder.SeedsVersioningCadence value.
var ErrInvalidSeedsVersioningCadence = errors.New("invalid Seeder.SeedsVersioningCadence")

// ValidateSeedsVersioningCadence checks that v is a supported seed versioning cadence.
func ValidateSeedsVersioningCadence(v string) error {
	switch v {
	case "daily", "subdaily", "weekly", "monthly":
		return nil
	default:
		return fmt.Errorf(
			"%w %q: must be daily, subdaily, weekly, or monthly",
			ErrInvalidSeedsVersioningCadence, v,
		)
	}
}

// SeedsVersioningCadence returns the configured seed versioning cadence.
// Valid values are "daily", "subdaily", "weekly", or "monthly".
// If the value is not set, it defaults to "weekly".
func (s *SeederConfig) SeedsVersioningCadence() (string, error) {
	v, err := s.cfg.GetItem("Seeder.SeedsVersioningCadence")
	if err != nil {
		return "", err
	}
	if v == "" {
		return "weekly", nil
	}
	if err := ValidateSeedsVersioningCadence(v); err != nil {
		return "", err
	}
	return v, nil
}
