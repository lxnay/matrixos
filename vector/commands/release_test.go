package commands

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"matrixos/vector/lib/config"
	"matrixos/vector/lib/ostree"
)

// --- Test helpers ---

type mockReleaserEnvVerifier struct {
	envErr      error
	rootlessErr error
	rootlessHit bool
}

func (m *mockReleaserEnvVerifier) VerifyReleaserEnvironmentSetup(string) error {
	return m.envErr
}

func (m *mockReleaserEnvVerifier) VerifyRootlessSetup() error {
	m.rootlessHit = true
	return m.rootlessErr
}

// newTestReleaseCommand creates a ReleaseCommand with injected mocks,
// bypassing Init() which requires real config, ostree binary, etc.
func newTestReleaseCommand(
	ot ostree.IOstree,
	cfg *config.MockConfig,
	args []string,
) (*ReleaseCommand, error) {
	cmd := NewReleaseCommand()
	cmd.ot = ot
	cmd.cfg = cfg
	cmd.qa = &mockReleaserEnvVerifier{}
	cmd.StartUI()

	if err := cmd.parseArgs(args); err != nil {
		return nil, err
	}
	return cmd, nil
}

// defaultReleaseTestConfig returns a config with enough entries for the
// release command's QA checks to pass. The returned config references a
// temp directory as the private git repo path so that
// VerifyReleaserEnvironmentSetup can resolve it.
func defaultReleaseTestConfig() *config.MockConfig {
	tmpDir := filepath.Join(os.TempDir(), "matrixos-release-test-private")
	os.MkdirAll(tmpDir, 0755)
	return &config.MockConfig{
		Items: map[string][]string{
			"Ostree.Sysroot":              {"/sysroot"},
			"Ostree.FullBranchSuffix":     {"full"},
			"matrixOS.OsName":             {"matrixos"},
			"matrixOS.PrivateGitRepoPath": {tmpDir},
		},
	}
}

// --- Tests ---

func TestReleaseName(t *testing.T) {
	cmd := NewReleaseCommand()
	if name := cmd.Name(); name != "release" {
		t.Errorf("Expected name 'release', got %q", name)
	}
}

func TestNewReleaseCommand(t *testing.T) {
	cmd := NewReleaseCommand()
	if cmd == nil {
		t.Fatal("NewReleaseCommand returned nil")
	}
	if cmd.Name() != "release" {
		t.Errorf("Expected name 'release', got %q", cmd.Name())
	}
}

func TestReleaseParseArgsMissingBranch(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 0 }
	defer func() { getEuid = origEuid }()

	cmd := NewReleaseCommand()
	cmd.StartUI()
	err := cmd.parseArgs([]string{
		"--chroot-dir", "/some/chroot",
		"--image-dir", "/some/image",
	})
	if err == nil {
		t.Fatal("Expected error for missing --ref, got nil")
	}
	if !strings.Contains(err.Error(), "--ref is required") {
		t.Errorf("Unexpected error: %v", err)
	}
}

func TestReleaseParseArgsMissingChrootDir(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 0 }
	defer func() { getEuid = origEuid }()

	cmd := NewReleaseCommand()
	cmd.StartUI()
	err := cmd.parseArgs([]string{
		"--ref", "matrixos/x86_64/dev/gnome",
		"--image-dir", "/some/image",
	})
	if err == nil {
		t.Fatal("Expected error for missing --chroot-dir, got nil")
	}
	if !strings.Contains(err.Error(), "--chroot-dir is required") {
		t.Errorf("Unexpected error: %v", err)
	}
}

func TestReleaseParseArgsMissingImageDir(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 0 }
	defer func() { getEuid = origEuid }()

	cmd := NewReleaseCommand()
	cmd.StartUI()
	err := cmd.parseArgs([]string{
		"--ref", "matrixos/x86_64/dev/gnome",
		"--chroot-dir", "/some/chroot",
	})
	if err == nil {
		t.Fatal("Expected error for missing --image-dir, got nil")
	}
	if !strings.Contains(err.Error(), "--image-dir is required") {
		t.Errorf("Unexpected error: %v", err)
	}
}

func TestReleaseParseArgsNonRootAllowed(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 1000 }
	defer func() { getEuid = origEuid }()

	cmd := NewReleaseCommand()
	cmd.StartUI()
	err := cmd.parseArgs([]string{
		"--ref", "matrixos/x86_64/dev/gnome",
		"--chroot-dir", "/some/chroot",
		"--image-dir", "/some/image",
	})
	if err != nil {
		t.Fatalf("expected non-root parseArgs to succeed, got: %v", err)
	}
}

func TestReleaseRunUserNSReexec(t *testing.T) {
	origNeeds := needsUserNS
	origIn := inUserNS
	origReexec := reexecInUserNS
	defer func() {
		needsUserNS = origNeeds
		inUserNS = origIn
		reexecInUserNS = origReexec
	}()

	sentinel := errors.New("reexec invoked")

	t.Run("VerifyFailureSkipsReexec", func(t *testing.T) {
		needsUserNS = func() bool { return true }
		inUserNS = func() bool { return false }
		reexecCalled := false
		reexecInUserNS = func() error {
			reexecCalled = true
			return sentinel
		}

		qa := &mockReleaserEnvVerifier{rootlessErr: errors.New("missing subuid")}
		cmd, err := newTestReleaseCommand(&ostree.MockOstree{}, defaultReleaseTestConfig(), []string{
			"--ref", "matrixos/x86_64/dev/gnome",
			"--chroot-dir", "/some/chroot",
			"--image-dir", "/some/image",
		})
		if err != nil {
			t.Fatalf("newTestReleaseCommand: %v", err)
		}
		cmd.qa = qa

		err = cmd.Run()
		if err == nil || !strings.Contains(err.Error(), "missing subuid") {
			t.Fatalf("expected rootless verify error, got %v", err)
		}
		if reexecCalled {
			t.Error("reexecInUserNS should not be called when VerifyRootlessSetup fails")
		}
	})

	t.Run("NonRootCallsReexecAfterVerify", func(t *testing.T) {
		needsUserNS = func() bool { return true }
		inUserNS = func() bool { return false }
		reexecCalled := false
		reexecInUserNS = func() error {
			reexecCalled = true
			return sentinel
		}

		qa := &mockReleaserEnvVerifier{}
		cmd, err := newTestReleaseCommand(&ostree.MockOstree{}, defaultReleaseTestConfig(), []string{
			"--ref", "matrixos/x86_64/dev/gnome",
			"--chroot-dir", "/some/chroot",
			"--image-dir", "/some/image",
		})
		if err != nil {
			t.Fatalf("newTestReleaseCommand: %v", err)
		}
		cmd.qa = qa

		err = cmd.Run()
		if !errors.Is(err, sentinel) {
			t.Fatalf("expected sentinel reexec error, got %v", err)
		}
		if !qa.rootlessHit || !reexecCalled {
			t.Errorf("expected VerifyRootlessSetup and reexecInUserNS to run, got rootlessHit=%v reexecCalled=%v", qa.rootlessHit, reexecCalled)
		}
	})

	t.Run("LoopGuardPreventsReexec", func(t *testing.T) {
		needsUserNS = func() bool { return true }
		inUserNS = func() bool { return true }
		reexecCalled := false
		reexecInUserNS = func() error {
			reexecCalled = true
			return sentinel
		}

		cmd, err := newTestReleaseCommand(&ostree.MockOstree{}, defaultReleaseTestConfig(), []string{
			"--ref", "matrixos/x86_64/dev/gnome",
			"--chroot-dir", "/some/chroot",
			"--image-dir", "/some/image",
		})
		if err != nil {
			t.Fatalf("newTestReleaseCommand: %v", err)
		}

		err = cmd.Run()
		if err == nil || !strings.Contains(err.Error(), "MATRIXOS_IN_USERNS") {
			t.Fatalf("expected loop guard error, got %v", err)
		}
		if reexecCalled {
			t.Error("reexecInUserNS should not be called when already marked in userns")
		}
	})
}

func TestReleaseParseArgsRemotePrefix(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 0 }
	defer func() { getEuid = origEuid }()

	cmd := NewReleaseCommand()
	cmd.StartUI()
	err := cmd.parseArgs([]string{
		"--ref", "origin:matrixos/x86_64/dev/gnome",
		"--chroot-dir", "/some/chroot",
		"--image-dir", "/some/image",
	})
	if err == nil {
		t.Fatal("Expected error for remote-prefixed ref, got nil")
	}
	if !strings.Contains(err.Error(), "remote prefix") {
		t.Errorf("Unexpected error: %v", err)
	}
}

func TestReleaseParseArgsValid(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 0 }
	defer func() { getEuid = origEuid }()

	cmd := NewReleaseCommand()
	cmd.StartUI()
	if err := cmd.parseArgs([]string{
		"--ref", "matrixos/x86_64/dev/gnome",
		"--chroot-dir", "/some/chroot",
		"--image-dir", "/some/image",
		"--verbose",
	}); err != nil {
		t.Fatalf("parseArgs failed: %v", err)
	}

	checks := []struct {
		name string
		got  interface{}
		want interface{}
	}{
		{"ref", cmd.ref, "matrixos/x86_64/dev/gnome"},
		{"chrootDir", cmd.chrootDir, "/some/chroot"},
		{"imageDir", cmd.imageDir, "/some/image"},
		{"verbose", cmd.verbose, true},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, c.got, c.want)
		}
	}
}

func TestReleaseParseArgsDefaults(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 0 }
	defer func() { getEuid = origEuid }()

	cmd := NewReleaseCommand()
	cmd.StartUI()
	if err := cmd.parseArgs([]string{
		"--ref", "matrixos/x86_64/dev/gnome",
		"--chroot-dir", "/some/chroot",
		"--image-dir", "/some/image",
	}); err != nil {
		t.Fatalf("parseArgs failed: %v", err)
	}

	if cmd.verbose {
		t.Error("Expected verbose false")
	}
}

func TestReleaseRunShortNameRefRejected(t *testing.T) {
	origEuid := getEuid
	origNeeds := needsUserNS
	getEuid = func() int { return 0 }
	needsUserNS = func() bool { return false }
	defer func() {
		getEuid = origEuid
		needsUserNS = origNeeds
	}()

	ot := &ostree.MockOstree{}
	cfg := defaultReleaseTestConfig()

	// Use a branch shortname (no slashes).
	cmd, err := newTestReleaseCommand(ot, cfg, []string{
		"--ref", "gnome",
		"--chroot-dir", "/some/chroot",
		"--image-dir", "/some/image",
	})
	if err != nil {
		t.Fatalf("newTestReleaseCommand failed: %v", err)
	}

	err = cmd.Run()
	if err == nil {
		t.Fatal("Expected error for ref shortname, got nil")
	}
	if !strings.Contains(err.Error(), "specify a complete branch name") {
		t.Errorf("Expected 'specify a complete branch name' error, got: %v", err)
	}
}

// TestReleaseBuildSubcommand verifies that "release" is registered as a build subcommand.
func TestReleaseBuildSubcommand(t *testing.T) {
	bc := NewBuildCommand()
	err := bc.Init([]string{"release", "--help"})
	// --help causes flag.Parse to return an ErrHelp, which is acceptable.
	// What matters is that "release" is recognized (not "unknown subcommand").
	if err != nil && strings.Contains(err.Error(), "unknown subcommand") {
		t.Errorf("Expected 'release' to be a known subcommand, got: %v", err)
	}
}

func TestReleaseParseArgsRejectsPositionalArgs(t *testing.T) {
	cmd := NewReleaseCommand()
	err := cmd.parseArgs([]string{"--ref", "matrixos/amd64/dev/bedrock", "--chroot-dir", "/a", "--image-dir", "/b", "extra"})
	if err == nil {
		t.Fatal("expected error for unexpected positional arguments")
	}
	if !strings.Contains(err.Error(), "unexpected positional arguments") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestReleaseParseArgsVariant(t *testing.T) {
	cmd := NewReleaseCommand()
	if err := cmd.parseArgs([]string{
		"--ref", "matrixos/amd64/dev/gnome-htpc",
		"--chroot-dir", "/a",
		"--image-dir", "/b",
		"--variant", "gnome-htpc",
	}); err != nil {
		t.Fatalf("parseArgs failed: %v", err)
	}
	if cmd.variant != "gnome-htpc" {
		t.Fatalf("variant got %q, want gnome-htpc", cmd.variant)
	}
}

func TestReleaseRunVariantPropagatesDetectorError(t *testing.T) {
	origEuid := getEuid
	origNeeds := needsUserNS
	getEuid = func() int { return 0 }
	needsUserNS = func() bool { return false }
	defer func() {
		getEuid = origEuid
		needsUserNS = origNeeds
	}()

	cfg := defaultReleaseTestConfig()
	cfg.Items["Seeder.SeedersDir"] = []string{filepath.Join(t.TempDir(), "missing-seeders")}
	cmd, err := newTestReleaseCommand(&ostree.MockOstree{}, cfg, []string{
		"--ref", "matrixos/amd64/dev/gnome-htpc",
		"--chroot-dir", t.TempDir(),
		"--image-dir", t.TempDir(),
		"--variant", "gnome-htpc",
	})
	if err != nil {
		t.Fatalf("newTestReleaseCommand failed: %v", err)
	}
	err = cmd.Run()
	if err == nil || !strings.Contains(err.Error(), "seeder detection failed") {
		t.Fatalf("expected seeder detection error, got: %v", err)
	}
}
