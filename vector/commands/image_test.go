package commands

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"matrixos/vector/lib/config"
	"matrixos/vector/lib/filesystems"
	"matrixos/vector/lib/imager"
	"matrixos/vector/lib/ostree"
)

// --- Test helpers ---

type mockImagerEnvVerifier struct {
	envErr      error
	rootlessErr error
	rootlessHit bool
}

func (m *mockImagerEnvVerifier) VerifyImagerEnvironmentSetup(string) error {
	return m.envErr
}

func (m *mockImagerEnvVerifier) VerifyImageFileEnvironmentSetup(string) error {
	return m.envErr
}

func (m *mockImagerEnvVerifier) VerifyRootlessSetup() error {
	m.rootlessHit = true
	return m.rootlessErr
}

// defaultMockOstree returns a MockOstree with sensible defaults for image tests.
func defaultMockOstree() *ostree.MockOstree {
	return &ostree.MockOstree{}
}

// newTestImageCommand creates an ImageCommand with injected mocks,
// bypassing Init() which requires real config, ostree binary, etc.
func newTestImageCommand(
	ot ostree.IOstree,
	im *imager.MockImager,
	fsenc *filesystems.MockFsenc,
	cfg *config.MockConfig,
	args []string,
) (*ImageCommand, error) {
	cmd := NewImageCommand()
	cmd.ot = ot
	cmd.im = im
	cmd.fsenc = fsenc
	cmd.cfg = cfg
	cmd.qa = &mockImagerEnvVerifier{}
	cmd.StartUI()

	if err := cmd.parseArgs(args); err != nil {
		return nil, err
	}
	return cmd, nil
}

func defaultImageTestConfig() *config.MockConfig {
	return &config.MockConfig{
		Items: map[string][]string{
			"Ostree.Sysroot":          {"/sysroot"},
			"Ostree.FullBranchSuffix": {"full"},
			"matrixOS.OsName":         {"matrixos"},
			"Imager.BootRoot":         {"/boot"},
			"Imager.EfiRoot":          {"/efi"},
			"Imager.Compressor":       {"xz"},
		},
	}
}

// --- Tests ---

func TestImageName(t *testing.T) {
	cmd := NewImageCommand()
	if name := cmd.Name(); name != "image" {
		t.Errorf("Expected name 'image', got %q", name)
	}
}

func TestNewImageCommand(t *testing.T) {
	cmd := NewImageCommand()
	if cmd == nil {
		t.Fatal("NewImageCommand returned nil")
	}
	if cmd.Name() != "image" {
		t.Errorf("Expected name 'image', got %q", cmd.Name())
	}
}

func TestImageParseArgsMissingRef(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 0 }
	defer func() { getEuid = origEuid }()

	cmd := NewImageCommand()
	cmd.StartUI()
	err := cmd.parseArgs([]string{})
	if err == nil {
		t.Fatal("Expected error for missing --ref, got nil")
	}
	if !strings.Contains(err.Error(), "--ref is required") {
		t.Errorf("Unexpected error: %v", err)
	}
}

func TestImageParseArgs(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 0 }
	defer func() { getEuid = origEuid }()

	cmd := NewImageCommand()
	cmd.StartUI()
	if err := cmd.parseArgs([]string{
		"--ref", "myref",
		"--local-ostree",
		"--install-device", "/dev/sda",
		"--verbose",
	}); err != nil {
		t.Fatalf("parseArgs failed: %v", err)
	}

	checks := []struct {
		name string
		got  interface{}
		want interface{}
	}{
		{"ref", cmd.ref, "myref"},
		{"localOstree", cmd.localOstree, true},
		{"wholeDevice", cmd.wholeDevice, "/dev/sda"},
		{"verbose", cmd.verbose, true},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, c.got, c.want)
		}
	}
}

func TestImageParseArgsDefaults(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 0 }
	defer func() { getEuid = origEuid }()

	cmd := NewImageCommand()
	cmd.StartUI()
	if err := cmd.parseArgs([]string{"--ref=foo"}); err != nil {
		t.Fatalf("parseArgs failed: %v", err)
	}

	if cmd.ref != "foo" {
		t.Errorf("Expected ref 'foo', got %q", cmd.ref)
	}
	if cmd.localOstree {
		t.Error("Expected localOstree false")
	}
	if cmd.verbose {
		t.Error("Expected verbose false")
	}
}

func TestImageParseArgsNonRootAllowedForImageFile(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 1000 }
	defer func() { getEuid = origEuid }()

	cmd := NewImageCommand()
	cmd.StartUI()
	if err := cmd.parseArgs([]string{"--ref", "mybranch"}); err != nil {
		t.Fatalf("expected non-root parseArgs for image file to succeed, got: %v", err)
	}
}

func TestImageParseArgsNotRootForDeviceMode(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 1000 }
	defer func() { getEuid = origEuid }()

	cmd := NewImageCommand()
	cmd.StartUI()
	err := cmd.parseArgs([]string{"--ref", "mybranch", "--install-device", "/dev/sda"})
	if err == nil {
		t.Fatal("Expected error for non-root device mode, got nil")
	}
	if !strings.Contains(err.Error(), "must be run as root") {
		t.Errorf("Unexpected error: %v", err)
	}
}

func TestImageParseArgsRejectsUserNSForDeviceMode(t *testing.T) {
	origEuid := getEuid
	origInUserNS := inUserNS
	getEuid = func() int { return 0 }
	inUserNS = func() bool { return true }
	defer func() {
		getEuid = origEuid
		inUserNS = origInUserNS
	}()

	cmd := NewImageCommand()
	cmd.StartUI()
	err := cmd.parseArgs([]string{"--ref", "mybranch", "--install-device", "/dev/sda"})
	if err == nil {
		t.Fatal("Expected error for device mode inside userns, got nil")
	}
	if !strings.Contains(err.Error(), "cannot run inside a user namespace") {
		t.Errorf("Unexpected error: %v", err)
	}
}

func TestImageRunUserNSReexec(t *testing.T) {
	origNeeds := needsUserNS
	origIn := inUserNS
	origReexec := reexecInUserNS
	defer func() {
		needsUserNS = origNeeds
		inUserNS = origIn
		reexecInUserNS = origReexec
	}()

	sentinel := errors.New("reexec invoked")
	needsUserNS = func() bool { return true }
	inUserNS = func() bool { return false }
	reexecInUserNS = func() error { return sentinel }

	qa := &mockImagerEnvVerifier{}
	cmd, err := newTestImageCommand(defaultMockOstree(), imager.DefaultMockImager(), filesystems.DefaultMockFsenc(), defaultImageTestConfig(), []string{"--ref", "matrixos/amd64/dev/bedrock"})
	if err != nil {
		t.Fatalf("newTestImageCommand: %v", err)
	}
	cmd.qa = qa
	if err := cmd.Run(); !errors.Is(err, sentinel) || !qa.rootlessHit {
		t.Fatalf("expected VerifyRootlessSetup + sentinel reexec error, got err=%v rootlessHit=%v", err, qa.rootlessHit)
	}

	inUserNS = func() bool { return true }
	if err := cmd.Run(); err == nil || !strings.Contains(err.Error(), "MATRIXOS_IN_USERNS") {
		t.Fatalf("expected loop guard error, got %v", err)
	}
}

// requireImagerTools skips the test if the host does not have
// the executables that VerifyImageFileEnvironmentSetup checks for.
func requireImagerTools(t *testing.T) {
	t.Helper()
	for _, tool := range []string{
		"chroot", "cryptsetup", "findmnt", "fstrim", "gpg", "mcopy",
		"mkfs.btrfs", "mkfs.ext4", "mkfs.vfat", "openssl", "ostree",
		"partprobe", "qemu-img", "qemu-system-x86_64", "sfdisk",
		"sgdisk", "unshare", "udevadm", "xz", "zstd",
	} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("skipping: required tool %q not found in PATH", tool)
		}
	}
}

func TestImageRunLuksValidationFail(t *testing.T) {
	requireImagerTools(t)

	origEuid := getEuid
	origNeeds := needsUserNS
	getEuid = func() int { return 0 }
	needsUserNS = func() bool { return false }
	defer func() {
		getEuid = origEuid
		needsUserNS = origNeeds
	}()

	ot := defaultMockOstree()
	im := imager.DefaultMockImager()
	fsenc := filesystems.DefaultMockFsenc()
	// Enable encryption in config but omit the encryption key so that
	// the real Fsenc created by runImage fails ValidateLuksVariables.
	cfg := &config.MockConfig{
		Items: map[string][]string{
			"Ostree.Sysroot":          {"/sysroot"},
			"Ostree.FullBranchSuffix": {"full"},
			"matrixOS.OsName":         {"matrixos"},
			"Imager.BootRoot":         {"/boot"},
			"Imager.EfiRoot":          {"/efi"},
		},
		Bools: map[string]bool{
			"Imager.Encryption": true,
		},
	}

	// Use a full branch name (with slashes) to pass IsBranchShortName check.
	cmd, err := newTestImageCommand(ot, im, fsenc, cfg, []string{"--ref", "matrixos/x86_64/dev/mybranch"})
	if err != nil {
		t.Fatalf("newTestImageCommand failed: %v", err)
	}

	err = cmd.Run()
	if err == nil {
		t.Fatal("Expected LUKS validation error, got nil")
	}
	if !strings.Contains(err.Error(), "LUKS validation failed") {
		t.Errorf("Unexpected error: %v", err)
	}
}

// --- validateDevicePaths tests ---

func TestValidateDevicePathsNone(t *testing.T) {
	cmd := NewImageCommand()
	opts, err := cmd.validateDevicePaths()
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if opts.EfiDevice != "" || opts.BootDevice != "" || opts.RootDevice != "" || opts.WholeDevice != "" {
		t.Errorf("Expected all empty, got efi=%q boot=%q root=%q whole=%q",
			opts.EfiDevice, opts.BootDevice, opts.RootDevice, opts.WholeDevice)
	}
}

func TestValidateDevicePathsPartialError(t *testing.T) {
	// Create a temp file to simulate an existing device.
	tmpFile, err := os.CreateTemp("", "dev-path")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	cmd := NewImageCommand()
	cmd.efiDevicePath = tmpFile.Name()
	cmd.bootDevicePath = ""
	cmd.rootDevicePath = ""

	_, err = cmd.validateDevicePaths()
	if err == nil {
		t.Fatal("Expected error for partial device paths, got nil")
	}
	if !strings.Contains(err.Error(), "please specify all") {
		t.Errorf("Unexpected error: %v", err)
	}
}

func TestValidateDevicePathsAllThree(t *testing.T) {
	// Create temp files to simulate existing devices.
	efiFile, _ := os.CreateTemp("", "efi-dev")
	bootFile, _ := os.CreateTemp("", "boot-dev")
	rootFile, _ := os.CreateTemp("", "root-dev")
	defer os.Remove(efiFile.Name())
	defer os.Remove(bootFile.Name())
	defer os.Remove(rootFile.Name())
	efiFile.Close()
	bootFile.Close()
	rootFile.Close()

	cmd := NewImageCommand()
	cmd.efiDevicePath = efiFile.Name()
	cmd.bootDevicePath = bootFile.Name()
	cmd.rootDevicePath = rootFile.Name()

	opts, err := cmd.validateDevicePaths()
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if opts.EfiDevice != efiFile.Name() || opts.BootDevice != bootFile.Name() || opts.RootDevice != rootFile.Name() {
		t.Error("Device paths not returned correctly")
	}
	if opts.WholeDevice != "" {
		t.Errorf("Expected empty whole device, got %q", opts.WholeDevice)
	}
}

func TestValidateDevicePathsWholeAndPartitionsConflict(t *testing.T) {
	efiFile, _ := os.CreateTemp("", "efi-dev")
	bootFile, _ := os.CreateTemp("", "boot-dev")
	rootFile, _ := os.CreateTemp("", "root-dev")
	wholeFile, _ := os.CreateTemp("", "whole-dev")
	defer os.Remove(efiFile.Name())
	defer os.Remove(bootFile.Name())
	defer os.Remove(rootFile.Name())
	defer os.Remove(wholeFile.Name())
	efiFile.Close()
	bootFile.Close()
	rootFile.Close()
	wholeFile.Close()

	cmd := NewImageCommand()
	cmd.efiDevicePath = efiFile.Name()
	cmd.bootDevicePath = bootFile.Name()
	cmd.rootDevicePath = rootFile.Name()
	cmd.wholeDevice = wholeFile.Name()

	_, err := cmd.validateDevicePaths()
	if err == nil {
		t.Fatal("Expected error for conflicting device flags, got nil")
	}
	if !strings.Contains(err.Error(), "not both") {
		t.Errorf("Unexpected error: %v", err)
	}
}

func TestValidateDevicePathsWholeDeviceOnly(t *testing.T) {
	wholeFile, _ := os.CreateTemp("", "whole-dev")
	defer os.Remove(wholeFile.Name())
	wholeFile.Close()

	cmd := NewImageCommand()
	cmd.wholeDevice = wholeFile.Name()

	paths, err := cmd.validateDevicePaths()
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if paths.WholeDevice != wholeFile.Name() {
		t.Errorf("Expected whole=%q, got %q", wholeFile.Name(), paths.WholeDevice)
	}
	if paths.EfiDevice != "" || paths.BootDevice != "" || paths.RootDevice != "" {
		t.Error("Expected partition paths empty for whole-device mode")
	}
}

func TestValidateDevicePathsNonExistentDevice(t *testing.T) {
	cmd := NewImageCommand()
	cmd.efiDevicePath = "/dev/nonexistent-test-xyz-999"

	_, err := cmd.validateDevicePaths()
	if err == nil {
		t.Fatal("Expected error for non-existent device, got nil")
	}
	if !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("Unexpected error: %v", err)
	}
}

// --- initializeOstree tests ---

func TestInitializeOstreeRemote(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 0 }
	defer func() { getEuid = origEuid }()

	mock := &ostree.MockOstree{
		Refs:    []string{"remote:branch1"},
		Remote_: "remote",
	}
	mock.SetRef("mybranch")
	cfg := defaultImageTestConfig()

	cmd, err := newTestImageCommand(
		mock, imager.DefaultMockImager(), filesystems.DefaultMockFsenc(), cfg,
		[]string{"--ref", "matrixos/x86_64/dev/someref"},
	)
	if err != nil {
		t.Fatalf("newTestImageCommand failed: %v", err)
	}

	output, err := runCaptureStdout(func() error {
		return cmd.initializeRemoteOstree()
	})
	if err != nil {
		t.Fatalf("initializeRemoteOstree failed: %v", err)
	}

	plain := stripAnsi(output)
	if !strings.Contains(plain, "Remote refs:") {
		t.Errorf("Expected 'Remote refs:' in output, got:\n%s", plain)
	}
	if !strings.Contains(plain, "Pulling ostree ref remote:mybranch") {
		t.Errorf("Expected pull message in output, got:\n%s", plain)
	}
}

// --- Run() tests ---

func TestImageRunShortNameRefRejected(t *testing.T) {
	origEuid := getEuid
	origNeeds := needsUserNS
	getEuid = func() int { return 0 }
	needsUserNS = func() bool { return false }
	defer func() {
		getEuid = origEuid
		needsUserNS = origNeeds
	}()

	ot := defaultMockOstree()
	cfg := defaultImageTestConfig()

	// Use a branch shortname (no slashes — IsBranchShortName returns true).
	cmd, err := newTestImageCommand(
		ot, imager.DefaultMockImager(), filesystems.DefaultMockFsenc(), cfg,
		[]string{"--ref", "mybranch"},
	)
	if err != nil {
		t.Fatalf("newTestImageCommand failed: %v", err)
	}

	// Short branch names are now rejected with a hard error.
	err = cmd.Run()
	if err == nil {
		t.Fatal("Expected error for branch shortname, got nil")
	}
	if !strings.Contains(err.Error(), "specify a complete branch name") {
		t.Errorf("Expected 'specify a complete branch name' error, got: %v", err)
	}
}

// --- Ref with remote extraction test ---

func TestExtractRemoteFromRefIntegration(t *testing.T) {
	// Verify that ostree.ExtractRemoteFromRef works as expected.
	remote := ostree.ExtractRemoteFromRef("origin:matrixos/x86_64/dev/mybranch")
	if remote != "origin" {
		t.Errorf("Expected 'origin', got %q", remote)
	}

	remote = ostree.ExtractRemoteFromRef("matrixos/x86_64/dev/mybranch")
	if remote != "" {
		t.Errorf("Expected empty, got %q", remote)
	}
}

func TestCleanRemoteFromRefIntegration(t *testing.T) {
	cleaned := ostree.CleanRemoteFromRef("origin:matrixos/x86_64/dev/mybranch")
	if cleaned != "matrixos/x86_64/dev/mybranch" {
		t.Errorf("Expected ref without remote, got %q", cleaned)
	}

	cleaned = ostree.CleanRemoteFromRef("matrixos/x86_64/dev/mybranch")
	if cleaned != "matrixos/x86_64/dev/mybranch" {
		t.Errorf("Expected same ref, got %q", cleaned)
	}
}

// --- detectRemotedAndPlainRefs call-site tests ---

func TestImageDetectRemotedAndPlainRefs_Clean(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 0 }
	defer func() { getEuid = origEuid }()

	ot := &ostree.MockOstree{
		LocalRefs_: []string{
			"matrixos/x86_64/dev/gnome",
			"matrixos/x86_64/dev/cosmic",
		},
	}
	cfg := defaultImageTestConfig()
	cmd, err := newTestImageCommand(ot, imager.DefaultMockImager(), filesystems.DefaultMockFsenc(), cfg,
		[]string{"--ref", "matrixos/x86_64/dev/gnome"})
	if err != nil {
		t.Fatalf("newTestImageCommand failed: %v", err)
	}

	// No duplicates — should pass.
	if err := cmd.detectRemotedAndPlainRefs(cmd.im.PrintError); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestImageDetectRemotedAndPlainRefs_Ambiguous(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 0 }
	defer func() { getEuid = origEuid }()

	ot := &ostree.MockOstree{
		LocalRefs_: []string{
			"origin:matrixos/x86_64/dev/gnome",
			"matrixos/x86_64/dev/gnome",
		},
	}
	cfg := defaultImageTestConfig()
	cmd, err := newTestImageCommand(ot, imager.DefaultMockImager(), filesystems.DefaultMockFsenc(), cfg,
		[]string{"--ref", "matrixos/x86_64/dev/gnome"})
	if err != nil {
		t.Fatalf("newTestImageCommand failed: %v", err)
	}

	err = cmd.detectRemotedAndPlainRefs(cmd.im.PrintError)
	if err == nil {
		t.Fatal("expected error for ambiguous refs, got nil")
	}
	if !strings.Contains(err.Error(), "ambiguous refs detected") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestImageDetectRemotedAndPlainRefs_LocalRefsError(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 0 }
	defer func() { getEuid = origEuid }()

	ot := &ostree.MockOstree{
		LocalRefsErr: fmt.Errorf("localrefs failed"),
	}
	cfg := defaultImageTestConfig()
	cmd, err := newTestImageCommand(ot, imager.DefaultMockImager(), filesystems.DefaultMockFsenc(), cfg,
		[]string{"--ref", "matrixos/x86_64/dev/gnome"})
	if err != nil {
		t.Fatalf("newTestImageCommand failed: %v", err)
	}

	var warnings []string
	errf := func(format string, args ...any) {
		warnings = append(warnings, fmt.Sprintf(format, args...))
	}
	err = cmd.detectRemotedAndPlainRefs(errf)
	if err != nil {
		t.Fatalf("expected no error (LocalRefs failure should be ignored), got: %v", err)
	}
	if len(warnings) == 0 {
		t.Fatal("expected warning message from errf callback")
	}
	combined := strings.Join(warnings, " ")
	if !strings.Contains(combined, "WARNING: failed to list local refs") {
		t.Errorf("expected warning about failed local refs, got: %s", combined)
	}
	if !strings.Contains(combined, "localrefs failed") {
		t.Errorf("expected warning to contain wrapped error, got: %s", combined)
	}
}

func TestImageParseArgsRejectsPositionalArgs(t *testing.T) {
	cmd := NewImageCommand()
	err := cmd.parseArgs([]string{"--ref", "matrixos/amd64/dev/bedrock", "extra"})
	if err == nil {
		t.Fatal("expected error for unexpected positional arguments")
	}
	if !strings.Contains(err.Error(), "unexpected positional arguments") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestApplyCustomDirOverlay(t *testing.T) {
	cfg := defaultImageTestConfig()
	if err := applyCustomDirOverlay(cfg, ""); err != nil {
		t.Fatalf("empty customDir should be no-op, got %v", err)
	}
	if err := applyCustomDirOverlay(cfg, "/nonexistent/matrixos-custom-dir-xyz"); err == nil {
		t.Fatal("expected error for missing custom dir")
	}
	dir := t.TempDir()
	if err := applyCustomDirOverlay(cfg, dir); err != nil {
		t.Fatalf("applyCustomDirOverlay failed: %v", err)
	}
	got, err := cfg.GetItem("Imager.CustomDir")
	if err != nil || got != dir {
		t.Errorf("Imager.CustomDir: got %q (%v), want %q", got, err, dir)
	}
}

func TestImageParseArgsCustomDir(t *testing.T) {
	dir := t.TempDir()
	cmd := NewImageCommand()
	if err := cmd.parseArgs([]string{"--ref", "matrixos/amd64/dev/bedrock", "--custom-dir", dir}); err != nil {
		t.Fatalf("parseArgs failed: %v", err)
	}
	if cmd.customDir != dir {
		t.Errorf("customDir: got %q, want %q", cmd.customDir, dir)
	}
}

func TestFailFastChecks_RejectsInvalidCustomProfile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "profile.conf"), []byte("[Unknown]\nA=1\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cfg := defaultImageTestConfig()
	cfg.Bools = map[string]bool{
		"Imager.CreateQcow2":   false,
		"Imager.Productionize": false,
		"Imager.ImageTests":    false,
	}
	cfg.Items["Imager.CustomDir"] = []string{dir}
	err := failFastChecks(&ostree.MockOstree{}, imager.NewImagerConfig(cfg))
	if err == nil || !strings.Contains(err.Error(), "unknown section") {
		t.Fatalf("expected invalid custom profile error from failFastChecks, got %v", err)
	}
}
