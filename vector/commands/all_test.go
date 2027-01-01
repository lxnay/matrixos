package commands

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"matrixos/vector/lib/config"
	"matrixos/vector/lib/filesystems"
	"matrixos/vector/lib/worker"
)

func TestAllCommandName(t *testing.T) {
	cmd := NewAllCommand()
	if got := cmd.Name(); got != "all" {
		t.Errorf("Name() = %q, want %q", got, "all")
	}
}

func TestNewAllCommand(t *testing.T) {
	cmd := NewAllCommand()
	if cmd == nil {
		t.Fatal("NewAllCommand returned nil")
	}
}

func TestAllParseArgsNonRootAllowed(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 1000 }
	defer func() { getEuid = origEuid }()

	cmd := NewAllCommand()
	if err := cmd.parseArgs([]string{}); err != nil {
		t.Fatalf("expected non-root parseArgs to succeed, got: %v", err)
	}
}

func TestAllSubprocessDispatch(t *testing.T) {
	origNeeds := needsUserNS
	origSelf := selfExecutable
	defer func() {
		needsUserNS = origNeeds
		selfExecutable = origSelf
	}()
	selfExecutable = func() (string, error) { return "/opt/vector", nil }

	for _, tc := range []struct {
		name     string
		needUser bool
	}{
		{"Root", false},
		{"Rootless", true},
	} {
		t.Run(tc.name+"/BuildReleasesUsesSubprocessAndReadsFile", func(t *testing.T) {
			needsUserNS = func() bool { return tc.needUser }
			var gotExe string
			var gotArgs []string
			var gotFile string
			cmd := NewAllCommand()
			cmd.onBuildServer = true
			cmd.subprocessFn = func(exe string, args []string) error {
				gotExe = exe
				gotArgs = args
				for _, a := range args {
					if p, ok := strings.CutPrefix(a, "--built-releases-file="); ok {
						gotFile = p
						return os.WriteFile(p, []byte("origin:matrixos/amd64/dev/bedrock\n\n"), 0o644)
					}
				}
				return nil
			}

			releases, done, err := cmd.buildReleases([]string{"00-bedrock"})
			if err != nil || done {
				t.Fatalf("buildReleases: releases=%v done=%v err=%v", releases, done, err)
			}
			if gotFile != "" {
				if _, serr := os.Stat(gotFile); !errors.Is(serr, os.ErrNotExist) {
					t.Errorf("expected temp built-releases file %s removed, stat err=%v", gotFile, serr)
				}
			}
			if gotExe != "/opt/vector" || len(gotArgs) < 3 || gotArgs[0] != "build" || gotArgs[1] != "releases" {
				t.Fatalf("unexpected subprocess command: exe=%q args=%v", gotExe, gotArgs)
			}
			if len(releases) != 1 || releases[0] != "matrixos/amd64/dev/bedrock" {
				t.Errorf("releases = %v, want [matrixos/amd64/dev/bedrock]", releases)
			}
		})

		t.Run(tc.name+"/BuildImagesUsesSubprocess", func(t *testing.T) {
			needsUserNS = func() bool { return tc.needUser }
			var gotExe string
			var gotArgs []string
			cmd := NewAllCommand()
			cmd.subprocessFn = func(exe string, args []string) error {
				gotExe = exe
				gotArgs = args
				return nil
			}

			built, err := cmd.buildImages([]string{"matrixos/amd64/dev/bedrock"})
			if err != nil || !built {
				t.Fatalf("buildImages: built=%v err=%v", built, err)
			}
			if gotExe != "/opt/vector" || len(gotArgs) < 3 || gotArgs[0] != "build" || gotArgs[1] != "images" {
				t.Fatalf("unexpected subprocess command: exe=%q args=%v", gotExe, gotArgs)
			}
		})
	}

	t.Run("RunGuardedSubprocessPropagatesExitCode", func(t *testing.T) {
		cmd := NewAllCommand()
		cmd.StartUI()
		cmd.SetupPrinters("test")
		if err := cmd.runGuardedSubprocess("sh", []string{"-c", "exit 7"}); err == nil {
			t.Fatal("expected non-zero exit error")
		}
		if err := cmd.runGuardedSubprocess("sh", []string{"-c", "exit 0"}); err != nil {
			t.Fatalf("expected nil on exit 0, got: %v", err)
		}
	})
}

func TestAllParseArgsDefaults(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 0 }
	defer func() { getEuid = origEuid }()

	cmd := NewAllCommand()
	err := cmd.parseArgs([]string{})
	if err != nil {
		t.Fatalf("parseArgs returned error: %v", err)
	}

	if cmd.buildName != "matrixOS weekly" {
		t.Errorf("buildName = %q, want %q", cmd.buildName, "matrixOS weekly")
	}
	if cmd.buildID != "weekly" {
		t.Errorf("buildID = %q, want %q", cmd.buildID, "weekly")
	}
	if cmd.forceRelease {
		t.Error("forceRelease should default to false")
	}
	if cmd.onlyImages {
		t.Error("onlyImages should default to false")
	}
	if cmd.forceImages {
		t.Error("forceImages should default to false")
	}
	if cmd.skipImages {
		t.Error("skipImages should default to false")
	}
	if cmd.onBuildServer {
		t.Error("onBuildServer should default to false")
	}
	if cmd.resumeSeeders {
		t.Error("resumeSeeders should default to false")
	}
	if cmd.disableJanitor {
		t.Error("disableJanitor should default to false")
	}
	if cmd.disableMail {
		t.Error("disableMail should default to false")
	}
	if cmd.cdnPusher != "" {
		t.Errorf("cdnPusher = %q, want empty", cmd.cdnPusher)
	}
	if cmd.mailUser != "root" {
		t.Errorf("mailUser = %q, want %q", cmd.mailUser, "root")
	}
}

func TestAllParseArgsAllFlags(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 0 }
	defer func() { getEuid = origEuid }()

	tmp := t.TempDir()
	pusher := filepath.Join(tmp, "push.sh")
	if err := os.WriteFile(pusher, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	cmd := NewAllCommand()
	err := cmd.parseArgs([]string{
		"--force-release",
		"--only-images",
		"--force-images",
		"--skip-images",
		"--on-build-server",
		"--resume",
		"--build-name", "my build",
		"--build-id", "nightly",
		"--skip-seeders", "00-bedrock",
		"--only-seeders", "10-server",
		"--disable-janitor",
		"--disable-send-mail",
		"--mail-user", "ops@example.com",
		"--cdn-pusher", pusher,
		"--verbose",
	})
	if err != nil {
		t.Fatalf("parseArgs returned error: %v", err)
	}

	if !cmd.forceRelease {
		t.Error("forceRelease should be true")
	}
	if !cmd.onlyImages {
		t.Error("onlyImages should be true")
	}
	if !cmd.forceImages {
		t.Error("forceImages should be true")
	}
	if !cmd.skipImages {
		t.Error("skipImages should be true")
	}
	if !cmd.onBuildServer {
		t.Error("onBuildServer should be true")
	}
	if !cmd.resumeSeeders {
		t.Error("resumeSeeders should be true")
	}
	if cmd.buildName != "my build" {
		t.Errorf("buildName = %q, want %q", cmd.buildName, "my build")
	}
	if cmd.buildID != "nightly" {
		t.Errorf("buildID = %q, want %q", cmd.buildID, "nightly")
	}
	if cmd.skipSeedersRaw != "00-bedrock" {
		t.Errorf("skipSeedersRaw = %q, want %q", cmd.skipSeedersRaw, "00-bedrock")
	}
	if cmd.onlySeedersRaw != "10-server" {
		t.Errorf("onlySeedersRaw = %q, want %q", cmd.onlySeedersRaw, "10-server")
	}
	if !cmd.disableJanitor {
		t.Error("disableJanitor should be true")
	}
	if !cmd.disableMail {
		t.Error("disableMail should be true")
	}
	if cmd.cdnPusher != pusher {
		t.Errorf("cdnPusher = %q, want %q", cmd.cdnPusher, pusher)
	}
	if cmd.mailUser != "ops@example.com" {
		t.Errorf("mailUser = %q, want %q",
			cmd.mailUser, "ops@example.com")
	}
	if !cmd.verbose {
		t.Error("verbose should be true")
	}
}

func TestAllParseArgsEmptyBuildID(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 0 }
	defer func() { getEuid = origEuid }()

	cmd := NewAllCommand()
	err := cmd.parseArgs([]string{"--build-id", ""})
	if err == nil {
		t.Fatal("expected error for empty build ID")
	}
	if !strings.Contains(err.Error(), "build ID cannot be empty") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestAllSeederFilterArgs(t *testing.T) {
	cmd := &AllCommand{}

	// No filters.
	if args := cmd.seederFilterArgs(); len(args) != 0 {
		t.Errorf("expected empty args, got %v", args)
	}

	// Skip only.
	cmd.skipSeedersRaw = "a,b"
	args := cmd.seederFilterArgs()
	if len(args) != 1 || args[0] != "--skip-seeders=a,b" {
		t.Errorf("unexpected args: %v", args)
	}

	// Both.
	cmd.onlySeedersRaw = "c"
	args = cmd.seederFilterArgs()
	if len(args) != 2 {
		t.Fatalf("expected 2 args, got %d", len(args))
	}
	if args[0] != "--skip-seeders=a,b" {
		t.Errorf("args[0] = %q, want %q", args[0], "--skip-seeders=a,b")
	}
	if args[1] != "--only-seeders=c" {
		t.Errorf("args[1] = %q, want %q", args[1], "--only-seeders=c")
	}
}

func TestAllCDNPusherNotExecutable(t *testing.T) {
	tmp := t.TempDir()
	pusher := filepath.Join(tmp, "pusher.sh")
	if err := os.WriteFile(pusher, []byte("#!/bin/sh\n"), 0644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	cmd := &AllCommand{cdnPusher: pusher}
	cmd.StartUI()
	cmd.SetupPrinters("test")

	err := cmd.runCDNPusher(nil, false)
	if err == nil {
		t.Fatal("expected error for non-executable CDN pusher")
	}
	if !strings.Contains(err.Error(), "not executable") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestAllCDNPusherMissing(t *testing.T) {
	cmd := &AllCommand{cdnPusher: "/nonexistent/pusher"}
	cmd.StartUI()
	cmd.SetupPrinters("test")

	err := cmd.runCDNPusher(nil, false)
	if err == nil {
		t.Fatal("expected error for missing CDN pusher")
	}
	if !strings.Contains(err.Error(), "file not found") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestAllCDNPusherEmpty(t *testing.T) {
	cmd := NewAllCommand()
	cmd.StartUI()
	cmd.SetupPrinters("test")

	err := cmd.runCDNPusher(nil, false)
	if err != nil {
		t.Errorf("expected nil error for empty CDN pusher, got: %v", err)
	}
}

func TestAcquireFileLock(t *testing.T) {
	tmp := t.TempDir()
	lockPath := filepath.Join(tmp, "test.lock")

	unlock, err := filesystems.AcquireFileLock(lockPath, 5*time.Second)
	if err != nil {
		t.Fatalf("AcquireFileLock: %v", err)
	}
	defer unlock()

	// Lock file should exist.
	if _, err := os.Stat(lockPath); err != nil {
		t.Errorf("lock file should exist: %v", err)
	}
}

// TestGlobalLogWriterSubCommands verifies that when SetGlobalLogWriter
// is active, sub-commands that create their own UI + styledWriter
// instances (via StartUI / SetupPrinters) automatically tee output to
// the shared log — reproducing the real AllCommand pipeline where
// seeds, releases, images and janitor each embed their own UI.
func TestGlobalLogWriterSubCommands(t *testing.T) {
	var logBuf bytes.Buffer
	SetGlobalLogWriter(&logBuf)
	defer ClearGlobalLogWriter()

	// --- Parent: AllCommand ---
	parent := NewAllCommand()
	parent.StartUI()
	parent.SetupPrinters("build:all")
	parent.Printf("parent: starting pipeline\n")

	// --- Sub-command 1: SeedsCommand ---
	seeds := NewSeedsCommand()
	seeds.StartUI()
	seeds.SetupPrinters("seeds:main")
	seeds.Printf("seeds: building bedrock\n")
	seeds.PrintErrf("seeds: warning chroot\n")
	seeds.FlushPrinters()

	// --- Sub-command 2: ReleasesCommand ---
	releases := NewReleasesCommand()
	releases.StartUI()
	releases.SetupPrinters("releases:main")
	releases.Printf("releases: committing ostree\n")
	releases.FlushPrinters()

	// --- Sub-command 3: ImagesCommand ---
	images := NewImagesCommand()
	images.StartUI()
	images.SetupPrinters("images:all")
	images.Printf("images: building gnome image\n")
	images.FlushPrinters()

	// --- Sub-command 4: JanitorCommand ---
	janitor := NewJanitorCommand()
	janitor.StartUI()
	janitor.SetupPrinters("janitor")
	janitor.Printf("janitor: cleaning old artifacts\n")
	janitor.FlushPrinters()

	// --- Back to parent ---
	parent.Printf("parent: pipeline done\n")
	parent.FlushPrinters()

	logStr := logBuf.String()
	for _, want := range []string{
		"parent: starting pipeline",
		"seeds: building bedrock",
		"seeds: warning chroot",
		"releases: committing ostree",
		"images: building gnome image",
		"janitor: cleaning old artifacts",
		"parent: pipeline done",
	} {
		if !strings.Contains(logStr, want) {
			t.Errorf("log missing %q\nlog contents:\n%s",
				want, logStr)
		}
	}
	if strings.Contains(logStr, "\033[") {
		t.Error("log should be ANSI-stripped")
	}
}

// TestGlobalLogWriterSubCommandsCleared verifies that after
// ClearGlobalLogWriter is called, new sub-commands no longer
// tee to the log.
func TestGlobalLogWriterSubCommandsCleared(t *testing.T) {
	var logBuf bytes.Buffer
	SetGlobalLogWriter(&logBuf)

	cmd := NewSeedsCommand()
	cmd.StartUI()
	cmd.SetupPrinters("seeds:main")
	cmd.Printf("before clear\n")
	cmd.FlushPrinters()

	ClearGlobalLogWriter()

	cmd2 := NewReleasesCommand()
	cmd2.StartUI()
	cmd2.SetupPrinters("releases:main")
	cmd2.Printf("after clear\n")
	cmd2.FlushPrinters()

	logStr := logBuf.String()
	if !strings.Contains(logStr, "before clear") {
		t.Errorf("log should contain pre-clear output, got %q",
			logStr)
	}
	if strings.Contains(logStr, "after clear") {
		t.Errorf("log should NOT contain post-clear output, got %q",
			logStr)
	}
}

func TestAllCommandWritesFinalErrorTailToLogFile(t *testing.T) {
	tmp := t.TempDir()
	logsDir := filepath.Join(tmp, "logs")
	locksDir := filepath.Join(tmp, "locks")
	cfg := &config.MockConfig{
		Items: map[string][]string{
			"matrixOS.LogsDir":  {logsDir},
			"matrixOS.LocksDir": {locksDir},
		},
	}

	cmd := NewAllCommand()
	cmd.cfg = cfg
	cmd.buildID = "test"
	cmd.disableMail = true
	cmd.onlyImages = true
	cmd.forceImages = true
	cmd.subprocessFn = func(_ string, _ []string) error {
		tb := worker.NewTailBuffer(4)
		_, _ = tb.Write([]byte("build line 1\nbuild line 2\n"))
		return tb.WrapError("images:test-ref", errors.New("boom"))
	}
	cmd.StartUI()

	err := cmd.run()
	if err == nil {
		t.Fatal("expected error from failing pipeline")
	}

	data, readErr := os.ReadFile(cmd.logFile)
	if readErr != nil {
		t.Fatalf("ReadFile(%s): %v", cmd.logFile, readErr)
	}
	logStr := string(data)
	for _, want := range []string{
		"Error: boom",
		"--- last 2 lines of images:test-ref ---",
		"build line 1",
		"build line 2",
		"--- end of images:test-ref ---",
	} {
		if !strings.Contains(logStr, want) {
			t.Errorf("log file missing %q:\n%s", want, logStr)
		}
	}
}

func TestAllParseArgsRejectsPositionalArgs(t *testing.T) {
	cmd := NewAllCommand()
	err := cmd.parseArgs([]string{"all", "--only-seeders=00-bedrock"})
	if err == nil {
		t.Fatal("expected error for unexpected positional arguments")
	}
	if !strings.Contains(err.Error(), "unexpected positional arguments") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestAllParseArgsForceSeedsFlag(t *testing.T) {
	cmd := NewAllCommand()
	if err := cmd.parseArgs([]string{"--force-seeds", "--only-seeders=22-kde"}); err != nil {
		t.Fatalf("parseArgs(--force-seeds): %v", err)
	}
	if !cmd.forceSeeds {
		t.Fatal("expected forceSeeds=true")
	}
	cmd2 := NewAllCommand()
	err := cmd2.parseArgs([]string{"--force-seeds", "--resume"})
	if err == nil || !strings.Contains(err.Error(), "cannot be used together") {
		t.Fatalf("expected mutual exclusion error for --force-seeds --resume, got: %v", err)
	}
}

func TestAllBuildSeedsForwardsForceFlag(t *testing.T) {
	cmd := NewAllCommand()
	cmd.forceSeeds = true
	cmd.resumeSeeders = true // triggers SeedsCommand.parseArgs error proving --force was forwarded alongside --resume
	cmd.StartUI()
	_, _, err := cmd.buildSeeds()
	if err == nil || !strings.Contains(err.Error(), "--force and --resume cannot be used together") {
		t.Fatalf("expected forwarded --force to trigger SeedsCommand mutual-exclusion error, got: %v", err)
	}
}

func TestAllVariantFilterFlagsForwardedToReleases(t *testing.T) {
	origSelf := selfExecutable
	defer func() { selfExecutable = origSelf }()
	selfExecutable = func() (string, error) { return "/opt/vector", nil }

	cmd := NewAllCommand()
	if err := cmd.parseArgs([]string{"--only-variants=gnome-htpc", "--skip-variants=server-nas"}); err != nil {
		t.Fatalf("parseArgs failed: %v", err)
	}

	var gotArgs []string
	cmd.subprocessFn = func(exe string, args []string) error {
		gotArgs = args
		return nil
	}
	if _, done, err := cmd.buildReleases([]string{"20-gnome"}); err != nil || done {
		t.Fatalf("buildReleases: done=%v err=%v", done, err)
	}
	joined := strings.Join(gotArgs, " ")
	for _, want := range []string{"--only-variants=gnome-htpc", "--skip-variants=server-nas"} {
		if !strings.Contains(joined, want) {
			t.Errorf("build releases args missing %q: %v", want, gotArgs)
		}
	}
}

func TestAllForceFlag(t *testing.T) {
	cmd := NewAllCommand()
	if err := cmd.parseArgs([]string{"--force"}); err != nil {
		t.Fatalf("parseArgs(--force) failed: %v", err)
	}
	if !cmd.forceAll || !cmd.forceSeeds || !cmd.forceRelease || !cmd.forceImages {
		t.Fatalf("expected --force to set all force flags, got forceAll=%v seeds=%v release=%v images=%v",
			cmd.forceAll, cmd.forceSeeds, cmd.forceRelease, cmd.forceImages)
	}

	cmd2 := NewAllCommand()
	err := cmd2.parseArgs([]string{"--force", "--resume"})
	if err == nil || !strings.Contains(err.Error(), "--force and --resume cannot be used together") {
		t.Fatalf("expected --force + --resume error, got: %v", err)
	}
}
