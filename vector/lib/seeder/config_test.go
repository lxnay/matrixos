package seeder

import (
	"errors"
	"testing"

	"matrixos/vector/lib/config"
)

// configAccessorTestCase describes a single accessor under test.
type configAccessorTestCase struct {
	name    string
	key     string                          // expected config key
	call    func(s *Seeder) (string, error) // the accessor to invoke
	wantVal string                          // expected string value
}

// stringAccessors returns test cases for every string config accessor.
func stringAccessors() []configAccessorTestCase {
	return []configAccessorTestCase{
		{
			name:    "PhasesStateDir",
			key:     "Seeder.ChrootSeedersPhasesStateDir",
			call:    func(s *Seeder) (string, error) { return s.PhasesStateDir() },
			wantVal: "/build/.seeders_phases",
		},
		{
			name:    "PreppersPhasesStateDir",
			key:     "Seeder.ChrootPreppersPhasesStateDir",
			call:    func(s *Seeder) (string, error) { return s.PreppersPhasesStateDir() },
			wantVal: "/build/preppers/.preppers_phases",
		},
		{
			name:    "SeederDoneFlagFilePrefix",
			key:     "Seeder.ChrootSeederDoneFlagFileNamePrefix",
			call:    func(s *Seeder) (string, error) { return s.SeederDoneFlagFilePrefix() },
			wantVal: "seeder.complete",
		},
		{
			name:    "PrivateExampleGitRepo",
			key:     "matrixOS.PrivateExampleGitRepo",
			call:    func(s *Seeder) (string, error) { return s.PrivateExampleGitRepo() },
			wantVal: "https://example.com/private.git",
		},
		{
			name:    "PrivateGitRepoPath",
			key:     "matrixOS.PrivateGitRepoPath",
			call:    func(s *Seeder) (string, error) { return s.PrivateGitRepoPath() },
			wantVal: "/priv",
		},
		{
			name:    "GitCloneArgs",
			key:     "Seeder.GitCloneArgs",
			call:    func(s *Seeder) (string, error) { return s.GitCloneArgs() },
			wantVal: "--depth 1",
		},
		{
			name:    "LockDir",
			key:     "Seeder.LocksDir",
			call:    func(s *Seeder) (string, error) { return s.LockDir() },
			wantVal: "/locks/seeder",
		},
		{
			name:    "LockWaitSeconds",
			key:     "Seeder.LockWaitSeconds",
			call:    func(s *Seeder) (string, error) { return s.LockWaitSeconds() },
			wantVal: "86400",
		},
		{
			name:    "Stage3DownloadUrl",
			key:     "Seeder.Stage3DownloadUrl",
			call:    func(s *Seeder) (string, error) { return s.Stage3DownloadUrl() },
			wantVal: "https://distfiles.gentoo.org/releases/amd64/autobuilds/current-stage3-amd64-systemd/latest-stage3-amd64-systemd.txt",
		},
		{
			name:    "ChrootMetadataDir",
			key:     "Seeder.ChrootMetadataDir",
			call:    func(s *Seeder) (string, error) { return s.ChrootMetadataDir() },
			wantVal: "/build/.metadata",
		},
		{
			name:    "ChrootMetadataDirBuildFileName",
			key:     "Seeder.ChrootMetadataDirBuildFileName",
			call:    func(s *Seeder) (string, error) { return s.ChrootMetadataDirBuildFileName() },
			wantVal: "build.json",
		},
	}
}

func TestConfigAccessors_ReturnsValue(t *testing.T) {
	for _, tc := range stringAccessors() {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestSeeder()
			s.cfg.(*config.MockConfig).Items[tc.key] = []string{tc.wantVal}

			got, err := tc.call(s)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.wantVal {
				t.Errorf("got %q, want %q", got, tc.wantVal)
			}
		})
	}
}

func TestConfigAccessors_ErrorOnEmpty(t *testing.T) {
	for _, tc := range stringAccessors() {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestSeeder()
			// Key absent => GetItem returns "" => configItem returns error.

			_, err := tc.call(s)
			if err == nil {
				t.Fatal("expected error for empty config value, got nil")
			}
		})
	}
}

func TestBuildMetadataFile_ReturnsJoinedPath(t *testing.T) {
	s := newTestSeeder()
	s.cfg.(*config.MockConfig).Items["Seeder.ChrootMetadataDir"] = []string{"/build/.metadata"}
	s.cfg.(*config.MockConfig).Items["Seeder.ChrootMetadataDirBuildFileName"] = []string{"build.json"}

	got, err := s.BuildMetadataFile()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := "/build/.metadata/build.json"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestBuildMetadataFile_ErrorOnMissingDir(t *testing.T) {
	s := newTestSeeder()
	// ChrootMetadataDir key absent => error
	s.cfg.(*config.MockConfig).Items["Seeder.ChrootMetadataDirBuildFileName"] = []string{"build.json"}

	_, err := s.BuildMetadataFile()
	if err == nil {
		t.Fatal("expected error for missing ChrootMetadataDir, got nil")
	}
}

func TestBuildMetadataFile_ErrorOnMissingFileName(t *testing.T) {
	s := newTestSeeder()
	s.cfg.(*config.MockConfig).Items["Seeder.ChrootMetadataDir"] = []string{"/build/.metadata"}
	// ChrootMetadataDirBuildFileName key absent => error

	_, err := s.BuildMetadataFile()
	if err == nil {
		t.Fatal("expected error for missing ChrootMetadataDirBuildFileName, got nil")
	}
}

func TestConfigAccessors_PropagatesGetItemError(t *testing.T) {
	for _, tc := range stringAccessors() {
		t.Run(tc.name, func(t *testing.T) {
			wantErr := errors.New("cfg broken")
			s := newTestSeeder()
			s.cfg = &config.ErrConfig{Err: wantErr}

			_, err := tc.call(s)
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if !errors.Is(err, wantErr) {
				t.Errorf("got error %v, want %v", err, wantErr)
			}
		})
	}
}

func TestSeedsVersioningCadence_ValidValues(t *testing.T) {
	for _, val := range []string{"daily", "subdaily", "weekly", "monthly"} {
		t.Run(val, func(t *testing.T) {
			s := newTestSeeder()
			s.cfg.(*config.MockConfig).Items["Seeder.SeedsVersioningCadence"] = []string{val}

			got, err := s.SeedsVersioningCadence()
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != val {
				t.Errorf("got %q, want %q", got, val)
			}
		})
	}
}

func TestSeedsVersioningCadence_DefaultsToWeekly(t *testing.T) {
	s := newTestSeeder()
	// Key absent => GetItem returns "" => defaults to "weekly".

	got, err := s.SeedsVersioningCadence()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got != "weekly" {
		t.Errorf("got %q, want %q", got, "weekly")
	}
}

func TestSeedsVersioningCadence_InvalidValue(t *testing.T) {
	s := newTestSeeder()
	s.cfg.(*config.MockConfig).Items["Seeder.SeedsVersioningCadence"] = []string{"biweekly"}

	_, err := s.SeedsVersioningCadence()
	if err == nil {
		t.Fatal("expected error for invalid cadence value, got nil")
	}
}

func TestSeedsVersioningCadence_PropagatesError(t *testing.T) {
	wantErr := errors.New("cfg broken")
	s := newTestSeeder()
	s.cfg = &config.ErrConfig{Err: wantErr}

	_, err := s.SeedsVersioningCadence()
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !errors.Is(err, wantErr) {
		t.Errorf("got error %v, want %v", err, wantErr)
	}
}

func TestParallelism_Default(t *testing.T) {
	s := newTestSeeder()
	got, err := s.Parallelism()
	if err != nil {
		t.Fatalf("Parallelism: %v", err)
	}
	if got != 1 {
		t.Errorf("got %d, want 1", got)
	}
}

func TestParallelism_Set(t *testing.T) {
	s := newTestSeeder()
	s.cfg.(*config.MockConfig).Items["Seeder.Parallelism"] = []string{"4"}
	got, err := s.Parallelism()
	if err != nil {
		t.Fatalf("Parallelism: %v", err)
	}
	if got != 4 {
		t.Errorf("got %d, want 4", got)
	}
}

func TestParallelism_InvalidValue(t *testing.T) {
	s := newTestSeeder()
	s.cfg.(*config.MockConfig).Items["Seeder.Parallelism"] = []string{"notanumber"}
	_, err := s.Parallelism()
	if err == nil {
		t.Fatal("expected error for invalid parallelism, got nil")
	}
}

func TestParallelism_NegativeValue(t *testing.T) {
	s := newTestSeeder()
	s.cfg.(*config.MockConfig).Items["Seeder.Parallelism"] = []string{"-1"}
	got, err := s.Parallelism()
	if err != nil {
		t.Fatalf("Parallelism: %v", err)
	}
	if got != 1 {
		t.Errorf("got %d, want 1 (clamped)", got)
	}
}

func TestCoresMultiplier_Default(t *testing.T) {
	s := newTestSeeder()
	got, err := s.CoresMultiplier()
	if err != nil {
		t.Fatalf("CoresMultiplier: %v", err)
	}
	if got != 1.0 {
		t.Errorf("got %f, want 1.0", got)
	}
}

func TestCoresMultiplier_Set(t *testing.T) {
	s := newTestSeeder()
	s.cfg.(*config.MockConfig).Items["Seeder.CoresMultiplier"] = []string{"1.5"}
	got, err := s.CoresMultiplier()
	if err != nil {
		t.Fatalf("CoresMultiplier: %v", err)
	}
	if got != 1.5 {
		t.Errorf("got %f, want 1.5", got)
	}
}

func TestCoresMultiplier_InvalidValue(t *testing.T) {
	s := newTestSeeder()
	s.cfg.(*config.MockConfig).Items["Seeder.CoresMultiplier"] = []string{"notfloat"}
	_, err := s.CoresMultiplier()
	if err == nil {
		t.Fatal("expected error for invalid CoresMultiplier, got nil")
	}
}

func TestCoresMultiplier_ClampLow(t *testing.T) {
	s := newTestSeeder()
	s.cfg.(*config.MockConfig).Items["Seeder.CoresMultiplier"] = []string{"0.01"}
	got, err := s.CoresMultiplier()
	if err != nil {
		t.Fatalf("CoresMultiplier: %v", err)
	}
	if got != 0.1 {
		t.Errorf("got %f, want 0.1 (clamped)", got)
	}
}

func TestFsSync(t *testing.T) {
	cases := []struct {
		name    string
		set     bool
		val     string
		want    bool
		wantErr bool
	}{
		{"unset defaults false", false, "", false, false},
		{"empty defaults false", true, "", false, false},
		{"true", true, "true", true, false},
		{"false", true, "false", false, false},
		{"whitespace trimmed false", true, " false ", false, false},
		{"invalid errors", true, "yes", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestSeeder()
			if tc.set {
				s.cfg.(*config.MockConfig).Items["Seeder.FsSync"] = []string{tc.val}
			}
			got, err := s.FsSync()
			if (err != nil) != tc.wantErr {
				t.Fatalf("FsSync() err=%v, wantErr=%v", err, tc.wantErr)
			}
			if got != tc.want {
				t.Fatalf("FsSync()=%v, want %v", got, tc.want)
			}
		})
	}
}

func TestCommonFlagsPresets(t *testing.T) {
	presets := CommonFlagsPresets()
	if len(presets) < 5 {
		t.Fatalf("expected at least 5 presets, got %d", len(presets))
	}
	if presets[0].ID != "default" || presets[0].Flags != "" {
		t.Fatalf("unexpected first preset: %+v", presets[0])
	}
	for _, p := range presets {
		if err := ValidateCommonFlags(p.Flags); err != nil {
			t.Fatalf("preset %q flags %q failed validation: %v", p.ID, p.Flags, err)
		}
	}
}

func TestCompileFlagValidators(t *testing.T) {
	valid := []struct {
		name string
		fn   func(string) error
		val  string
	}{
		{"common empty", ValidateCommonFlags, ""},
		{"common flags", ValidateCommonFlags, "-O2 -pipe -march=x86-64-v3 -mtune=native"},
		{"extra use", ValidateExtraUse, "lto -debug +wayland abi_x86_32"},
		{"cpu flags", ValidateCpuFlagsX86, "aes avx avx2 fma3 sse4_2"},
		{"makeopts", ValidateMakeOpts, "-j8 -l8"},
		{"features", ValidatePortageFeatures, "ccache -test parallel-install"},
	}
	for _, tc := range valid {
		if err := tc.fn(tc.val); err != nil {
			t.Errorf("%s(%q): unexpected error: %v", tc.name, tc.val, err)
		}
	}

	invalid := []struct {
		name string
		fn   func(string) error
		val  string
	}{
		{"common subshell", ValidateCommonFlags, "-O2 $(id)"},
		{"common quote", ValidateCommonFlags, `-O2 "bad"`},
		{"common newline", ValidateCommonFlags, "-O2\nEVIL=1"},
		{"common semi", ValidateCommonFlags, "-O2;id"},
		{"use backtick", ValidateExtraUse, "`id`"},
		{"use dollar", ValidateExtraUse, "$USE"},
		{"cpu uppercase", ValidateCpuFlagsX86, "AVX2"},
		{"cpu semi", ValidateCpuFlagsX86, "aes;id"},
		{"makeopts pipe", ValidateMakeOpts, "-j4|cat"},
		{"features dollar", ValidatePortageFeatures, "$(bad)"},
	}
	for _, tc := range invalid {
		if err := tc.fn(tc.val); err == nil {
			t.Errorf("%s(%q): expected error, got nil", tc.name, tc.val)
		}
	}
}

func TestParseExtraPackages_ValidAndInvalid(t *testing.T) {
	got, err := ParseExtraPackages("app-editors/neovim  sys-process/fastfetch @steam app-editors/neovim >=dev-lang/go-1.27:0::matrixos")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"app-editors/neovim", "sys-process/fastfetch", "@steam", ">=dev-lang/go-1.27:0::matrixos"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got[%d]=%q, want %q", i, got[i], want[i])
		}
	}
	for _, bad := range []string{
		"--depclean",
		"-v app-editors/neovim",
		"app-editors/../evil",
		"notanatom",
		"app-editors/neovim;id",
		"app-editors/neovim\nevil/pkg",
		"app-editors/$(id)",
	} {
		if _, err := ParseExtraPackages(bad); err == nil {
			t.Errorf("ParseExtraPackages(%q): expected error, got nil", bad)
		}
	}
}

func TestSeederCompileConfigGetters(t *testing.T) {
	s := newTestSeeder()
	items := s.cfg.(*config.MockConfig).Items
	items["Seeder.CommonFlags"] = []string{" -O2 -march=native "}
	items["Seeder.ExtraUse"] = []string{" lto -debug "}
	items["Seeder.CpuFlagsX86"] = []string{" aes avx2 "}
	items["Seeder.MakeOpts"] = []string{" -j4 "}
	items["Seeder.PortageFeatures"] = []string{" ccache -test "}
	items["Seeder.ExtraPackages.22-kde"] = []string{"app-editors/neovim app-editors/neovim sys-process/btop"}

	if v, err := s.CommonFlags(); err != nil || v != "-O2 -march=native" {
		t.Fatalf("CommonFlags = (%q, %v)", v, err)
	}
	if v, err := s.ExtraUse(); err != nil || v != "lto -debug" {
		t.Fatalf("ExtraUse = (%q, %v)", v, err)
	}
	if v, err := s.CpuFlagsX86(); err != nil || v != "aes avx2" {
		t.Fatalf("CpuFlagsX86 = (%q, %v)", v, err)
	}
	if v, err := s.MakeOpts(); err != nil || v != "-j4" {
		t.Fatalf("MakeOpts = (%q, %v)", v, err)
	}
	if v, err := s.PortageFeatures(); err != nil || v != "ccache -test" {
		t.Fatalf("PortageFeatures = (%q, %v)", v, err)
	}
	pkgs, err := s.ExtraPackages("22-kde")
	if err != nil || len(pkgs) != 2 || pkgs[0] != "app-editors/neovim" || pkgs[1] != "sys-process/btop" {
		t.Fatalf("ExtraPackages(22-kde) = (%v, %v)", pkgs, err)
	}
	if pkgs, err := s.ExtraPackages(""); err != nil || pkgs != nil {
		t.Fatalf("ExtraPackages(\"\") = (%v, %v)", pkgs, err)
	}
	items["Seeder.CommonFlags"] = []string{"$(id)"}
	if _, err := s.CommonFlags(); err == nil {
		t.Fatal("expected error for invalid CommonFlags")
	}
}
