package ostree

import (
	"fmt"
	"matrixos/vector/lib/config"
	"matrixos/vector/lib/runner"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepoOperations(t *testing.T) {
	repoDir := setupTestRepo(t)

	// Test AddRemote
	cfg := &config.MockConfig{
		Items: map[string][]string{
			"Ostree.RepoDir":   {repoDir},
			"Ostree.Remote":    {"origin"},
			"Ostree.RemoteUrl": {"http://example.com"},
		},
		Bools: map[string]bool{
			"Ostree.Gpg": false,
		},
	}
	o, err := NewOstree(NewOstreeOptions{Config: cfg})
	if err != nil {
		t.Fatalf("NewOstree failed: %v", err)
	}

	err = o.AddRemote()
	if err != nil {
		t.Fatalf("AddRemote failed: %v", err)
	}

	// Test LocalRefs (empty)
	refs, err := o.LocalRefs()
	if err != nil {
		t.Fatalf("LocalRefs failed: %v", err)
	}
	if len(refs) != 0 {
		t.Errorf("expected 0 refs, got %d", len(refs))
	}
}

func TestOstreeCommandsMocked(t *testing.T) {
	var lastCmdArgs []string

	cfg := &config.MockConfig{
		Items: map[string][]string{
			"Ostree.RepoDir":                {"/repo"},
			"Ostree.Root":                   {"/"},
			"Ostree.Remote":                 {"origin"},
			"Ostree.KeepObjectsYoungerThan": {"2023-01-01"},
		},
		Bools: map[string]bool{
			"Ostree.Gpg": false,
		},
	}
	o, err := NewOstree(NewOstreeOptions{Config: cfg, Ref: "ref"})
	if err != nil {
		t.Fatalf("NewOstree failed: %v", err)
	}

	o.runner = func(cmd *runner.Cmd) error {
		args, stdout := cmd.Args, cmd.Stdout
		lastCmdArgs = args
		// Mock rev-parse for GenerateStaticDelta
		if len(args) > 0 && args[0] == "rev-parse" {
			stdout.Write([]byte("commit-hash\n"))
		}
		return nil
	}

	// Pull
	if err := o.Pull(); err != nil {
		t.Fatalf("Pull failed: %v", err)
	}
	if lastCmdArgs[1] != "pull" || lastCmdArgs[2] != "origin" || lastCmdArgs[3] != "ref" {
		t.Errorf("Pull args mismatch: %v", lastCmdArgs)
	}

	// Prune
	if err := o.Prune(); err != nil {
		t.Fatalf("Prune failed: %v", err)
	}
	// args: --repo=/repo prune --depth=5 --refs-only --keep-younger-than=... --only-branch=ref
	if lastCmdArgs[1] != "prune" || lastCmdArgs[5] != "--only-branch=ref" {
		t.Errorf("Prune args mismatch: %v", lastCmdArgs)
	}

	// GenerateStaticDelta
	if err := o.GenerateStaticDelta(); err != nil {
		t.Fatalf("GenerateStaticDelta failed: %v", err)
	}
	// First it calls rev-parse, then static-delta generate
	// Since we only capture last, we check static-delta
	if lastCmdArgs[1] != "static-delta" || lastCmdArgs[2] != "generate" {
		t.Errorf("GenerateStaticDelta args mismatch: %v", lastCmdArgs)
	}

	// UpdateSummary
	if err := o.UpdateSummary(); err != nil {
		t.Fatalf("UpdateSummary failed: %v", err)
	}
	if lastCmdArgs[1] != "summary" || lastCmdArgs[2] != "--update" {
		t.Errorf("UpdateSummary args mismatch: %v", lastCmdArgs)
	}

	// Upgrade
	if err := o.Upgrade([]string{"--check"}); err != nil {
		t.Fatalf("Upgrade failed: %v", err)
	}
	if lastCmdArgs[1] != "upgrade" || lastCmdArgs[3] != "--check" {
		t.Errorf("Upgrade args mismatch: %v", lastCmdArgs)
	}
}

func TestMaybeInitializeRemote(t *testing.T) {
	var cmds []string
	repoDir := t.TempDir()
	cfg := &config.MockConfig{
		Items: map[string][]string{
			"Ostree.RepoDir":   {repoDir},
			"Ostree.Remote":    {"origin"},
			"Ostree.RemoteUrl": {"http://url"},
		},
	}
	o, err := NewOstree(NewOstreeOptions{Config: cfg})
	if err != nil {
		t.Fatalf("NewOstree failed: %v", err)
	}

	o.runner = func(cmd *runner.Cmd) error {
		args := cmd.Args
		cmds = append(cmds, strings.Join(args, " "))
		return nil
	}

	if err := o.MaybeInitializeRemote(); err != nil {
		t.Fatalf("MaybeInitializeRemote failed: %v", err)
	}

	// Check for expected commands
	// 1. init (since repoDir is empty)
	// 2. remote add (since list returns empty in mock)
	if len(cmds) < 2 {
		t.Errorf("Expected at least 2 commands, got %d: %v", len(cmds), cmds)
	}
}

func TestAddRemoteToRootfs(t *testing.T) {
	var lastArgs []string
	cfg := &config.MockConfig{
		Items: map[string][]string{
			"Ostree.Remote":    {"origin"},
			"Ostree.RemoteUrl": {"http://url"},
		},
		Bools: map[string]bool{"Ostree.Gpg": false},
	}
	o, err := NewOstree(NewOstreeOptions{Config: cfg})
	if err != nil {
		t.Fatalf("NewOstree failed: %v", err)
	}

	o.runner = func(cmd *runner.Cmd) error {
		args := cmd.Args
		lastArgs = args
		return nil
	}

	sysroot := t.TempDir()
	if err := o.AddRemoteToRootfs(sysroot); err != nil {
		t.Fatalf("AddRemoteToRootfs failed: %v", err)
	}

	// Expected: remote add --sysroot=<sysroot> --force --no-gpg-verify origin http://url
	wantArg := "--sysroot=" + sysroot
	foundSysroot := false
	for _, arg := range lastArgs {
		if arg == wantArg {
			foundSysroot = true
			break
		}
	}
	if !foundSysroot {
		t.Errorf("AddRemoteToRootfs args missing %q: %v", wantArg, lastArgs)
	}
}

func TestPullInvalidRef(t *testing.T) {
	cfg := &config.MockConfig{
		Items: map[string][]string{
			"Ostree.RepoDir": {"/repo"},
		},
	}
	o, err := NewOstree(NewOstreeOptions{Config: cfg})
	if err != nil {
		t.Fatalf("NewOstree failed: %v", err)
	}
	if err := o.Pull(); err == nil {
		t.Error("Pull should fail for empty ref")
	}
}

func TestMaybeInitializeRemoteIdempotency(t *testing.T) {
	var cmds []string
	repoDir := t.TempDir()
	// Create objects dir to simulate existing repo
	os.MkdirAll(filepath.Join(repoDir, "objects"), 0755)

	cfg := &config.MockConfig{
		Items: map[string][]string{
			"Ostree.RepoDir":   {repoDir},
			"Ostree.Remote":    {"origin"},
			"Ostree.RemoteUrl": {"http://url"},
		},
	}
	o, err := NewOstree(NewOstreeOptions{Config: cfg})
	if err != nil {
		t.Fatalf("NewOstree failed: %v", err)
	}

	o.runner = func(cmd *runner.Cmd) error {
		args, stdout := cmd.Args, cmd.Stdout
		cmds = append(cmds, strings.Join(args, " "))
		// Mock ListRemotes output
		// args: --repo=... remote list
		for i, arg := range args {
			if arg == "remote" && i+1 < len(args) && args[i+1] == "list" {
				fmt.Fprintln(stdout, "origin")
				return nil
			}
		}
		return nil
	}

	if err := o.MaybeInitializeRemote(); err != nil {
		t.Fatalf("MaybeInitializeRemote failed: %v", err)
	}

	// Should NOT see "init" or "remote add"
	for _, cmd := range cmds {
		if strings.Contains(cmd, "init") {
			t.Error("Should not have initialized repo")
		}
		if strings.Contains(cmd, "remote add") {
			t.Error("Should not have added remote")
		}
	}
}

func TestAddRemote_Error(t *testing.T) {
	cfg := &config.MockConfig{
		Items: map[string][]string{
			"Ostree.RepoDir": {"/repo"},
			"Ostree.Remote":  {"origin"},
		},
	}
	o, err := NewOstree(NewOstreeOptions{Config: cfg})
	if err != nil {
		t.Fatalf("NewOstree failed: %v", err)
	}

	o.runner = func(cmd *runner.Cmd) error {
		return fmt.Errorf("error")
	}
	if err := o.AddRemote(); err == nil {
		t.Error("AddRemote should fail on error")
	}
}

func TestOstreeWrappers(t *testing.T) {
	cfg := &config.MockConfig{
		Items: map[string][]string{
			"Ostree.RepoDir": {"/repo"},
		},
	}
	o, err := NewOstree(NewOstreeOptions{Config: cfg})
	if err != nil {
		t.Fatalf("NewOstree failed: %v", err)
	}

	o.runner = func(cmd *runner.Cmd) error {
		return nil
	}

	if _, err := o.LocalRefs(); err != nil {
		t.Error(err)
	}
}

func TestMiscWrappers_Errors(t *testing.T) {
	cfg := &config.MockConfig{Items: map[string][]string{"Ostree.RepoDir": {"/repo"}}}
	o, err := NewOstree(NewOstreeOptions{Config: cfg, Ref: "ref"})
	if err != nil {
		t.Fatalf("NewOstree failed: %v", err)
	}

	o.runner = func(cmd *runner.Cmd) error {
		return fmt.Errorf("cmd error")
	}

	if err := o.Pull(); err == nil {
		t.Error("Pull should fail on cmd error")
	}
	if err := o.Prune(); err == nil {
		t.Error("Prune should fail on cmd error")
	}
	if err := o.UpdateSummary(); err == nil {
		t.Error("UpdateSummary should fail on cmd error")
	}
	if err := o.GenerateStaticDelta(); err == nil {
		t.Error("GenerateStaticDelta should fail on cmd error")
	}
	if err := o.Upgrade(nil); err == nil {
		t.Error("Upgrade should fail on cmd error")
	}
}

func TestPruneBranches(t *testing.T) {
	cfg := &config.MockConfig{
		Items: map[string][]string{
			"Ostree.RepoDir":                {"/repo"},
			"Ostree.KeepObjectsYoungerThan": {"1 month ago"},
		},
	}
	o, err := NewOstree(NewOstreeOptions{Config: cfg, Ref: "ref-default"})
	if err != nil {
		t.Fatalf("NewOstree failed: %v", err)
	}

	var gotArgs []string
	var runErr error
	o.runner = func(cmd *runner.Cmd) error {
		gotArgs = append([]string(nil), cmd.Args...)
		return runErr
	}

	t.Run("multiple branches deduplicated preserving order", func(t *testing.T) {
		gotArgs = nil
		if err := o.PruneBranches([]string{"b1-full", "b1", "b1-full", "b2"}); err != nil {
			t.Fatalf("PruneBranches failed: %v", err)
		}
		want := "--repo=/repo prune --depth=5 --refs-only --keep-younger-than=1 month ago --only-branch=b1-full --only-branch=b1 --only-branch=b2"
		if got := strings.Join(gotArgs, " "); got != want {
			t.Fatalf("args = %q, want %q", got, want)
		}
	})

	t.Run("empty slice rejected without running ostree", func(t *testing.T) {
		gotArgs = nil
		if err := o.PruneBranches(nil); err == nil {
			t.Fatal("expected error for empty branches slice")
		}
		if gotArgs != nil {
			t.Fatalf("ostree should not have run, got args: %v", gotArgs)
		}
	})

	t.Run("empty branch element rejected without running ostree", func(t *testing.T) {
		gotArgs = nil
		if err := o.PruneBranches([]string{"b1", ""}); err == nil {
			t.Fatal("expected error for empty branch element")
		}
		if gotArgs != nil {
			t.Fatalf("ostree should not have run, got args: %v", gotArgs)
		}
	})

	t.Run("propagates command error", func(t *testing.T) {
		runErr = fmt.Errorf("prune boom")
		defer func() { runErr = nil }()
		if err := o.PruneBranches([]string{"b1"}); err == nil || !strings.Contains(err.Error(), "prune boom") {
			t.Fatalf("expected prune boom error, got %v", err)
		}
	})
}

func TestRemoteRefs(t *testing.T) {
	origRunCommand := runCommand
	defer func() { runCommand = origRunCommand }()

	t.Run("Success", func(t *testing.T) {
		root := "/myroot"
		cfg := &config.MockConfig{
			Items: map[string][]string{
				"Ostree.RepoDir": {filepath.Join(root, "ostree/repo")},
				"Ostree.Remote":  {"origin"},
			},
		}
		o, err := NewOstree(NewOstreeOptions{Config: cfg})
		if err != nil {
			t.Fatalf("NewOstree failed: %v", err)
		}

		o.runner = func(cmd *runner.Cmd) error {
			stdout := cmd.Stdout
			stdout.Write([]byte("matrixos/amd64/gnome\nmatrixos/amd64/server\nmatrixos/amd64/dev/gnome\n"))
			return nil
		}

		refs, err := o.RemoteRefs()
		if err != nil {
			t.Fatalf("RemoteRefs failed: %v", err)
		}
		if len(refs) != 3 {
			t.Fatalf("expected 3 refs, got %d", len(refs))
		}
		if refs[0] != "matrixos/amd64/gnome" {
			t.Errorf("refs[0] = %q, want %q", refs[0], "matrixos/amd64/gnome")
		}
		if refs[1] != "matrixos/amd64/server" {
			t.Errorf("refs[1] = %q, want %q", refs[1], "matrixos/amd64/server")
		}
		if refs[2] != "matrixos/amd64/dev/gnome" {
			t.Errorf("refs[2] = %q, want %q", refs[2], "matrixos/amd64/dev/gnome")
		}
	})

	t.Run("VerifiesRepoPathAndRemote", func(t *testing.T) {
		var capturedArgs []string
		runCommand = func(cmd *runner.Cmd) error {
			args, name, stdout := cmd.Args, cmd.Name, cmd.Stdout
			capturedArgs = append([]string{name}, args...)
			stdout.Write([]byte("ref1\n"))
			return nil
		}

		root := "/custom/root"
		cfg := &config.MockConfig{
			Items: map[string][]string{
				"Ostree.RepoDir": {filepath.Join(root, "ostree/repo")},
				"Ostree.Remote":  {"myremote"},
			},
		}
		o, err := NewOstree(NewOstreeOptions{Config: cfg})
		if err != nil {
			t.Fatalf("NewOstree failed: %v", err)
		}

		_, err = o.RemoteRefs()
		if err != nil {
			t.Fatalf("RemoteRefs failed: %v", err)
		}

		expectedRepoArg := "--repo=/custom/root/ostree/repo"
		foundRepo := false
		foundRemote := false
		for _, arg := range capturedArgs {
			if arg == expectedRepoArg {
				foundRepo = true
			}
			if arg == "myremote" {
				foundRemote = true
			}
		}
		if !foundRepo {
			t.Errorf("expected repo arg %q in command args %v", expectedRepoArg, capturedArgs)
		}
		if !foundRemote {
			t.Errorf("expected remote %q in command args %v", "myremote", capturedArgs)
		}
	})

	t.Run("EmptyRepoDir", func(t *testing.T) {
		cfg := &config.MockConfig{
			Items: map[string][]string{
				"Ostree.Remote": {"origin"},
			},
		}
		o, err := NewOstree(NewOstreeOptions{Config: cfg})
		if err != nil {
			t.Fatalf("NewOstree failed: %v", err)
		}

		_, err = o.RemoteRefs()
		if err == nil {
			t.Error("expected error for empty repoDir, got nil")
		}
	})

	t.Run("EmptyRemote", func(t *testing.T) {
		root := "/custom/root"
		cfg := &config.MockConfig{
			Items: map[string][]string{
				"Ostree.RepoDir": {filepath.Join(root, "ostree/repo")},
			},
		}
		o, err := NewOstree(NewOstreeOptions{Config: cfg})
		if err != nil {
			t.Fatalf("NewOstree failed: %v", err)
		}

		_, err = o.RemoteRefs()
		if err == nil {
			t.Error("expected error for empty remote, got nil")
		}
	})

	t.Run("NoRefs", func(t *testing.T) {
		runCommand = func(cmd *runner.Cmd) error {
			return nil
		}

		root := t.TempDir()
		cfg := &config.MockConfig{
			Items: map[string][]string{
				"Ostree.RepoDir": {filepath.Join(root, "ostree/repo")},
				"Ostree.Remote":  {"origin"},
			},
		}
		o, err := NewOstree(NewOstreeOptions{Config: cfg})
		if err != nil {
			t.Fatalf("NewOstree failed: %v", err)
		}

		refs, err := o.RemoteRefs()
		if err != nil {
			t.Fatalf("RemoteRefs failed: %v", err)
		}
		if len(refs) != 0 {
			t.Errorf("expected 0 refs, got %d", len(refs))
		}
	})

	t.Run("CommandError", func(t *testing.T) {
		runCommand = func(cmd *runner.Cmd) error {
			return fmt.Errorf("remote refs failed")
		}

		root := t.TempDir()
		cfg := &config.MockConfig{
			Items: map[string][]string{
				"Ostree.RepoDir": {filepath.Join(root, "ostree/repo")},
				"Ostree.Remote":  {"origin"},
			},
		}
		o, err := NewOstree(NewOstreeOptions{Config: cfg})
		if err != nil {
			t.Fatalf("NewOstree failed: %v", err)
		}

		_, err = o.RemoteRefs()
		if err == nil {
			t.Error("expected error when ostree command fails, got nil")
		}
	})
}

func TestLocalRefs(t *testing.T) {
	cfg := &config.MockConfig{
		Items: map[string][]string{
			"Ostree.RepoDir": {"/repo"},
		},
	}
	o, err := NewOstree(NewOstreeOptions{Config: cfg})
	if err != nil {
		t.Fatalf("NewOstree failed: %v", err)
	}

	o.runner = func(cmd *runner.Cmd) error {
		stdout := cmd.Stdout
		stdout.Write([]byte("ref1\nostree-metadata\nref2\n"))
		return nil
	}

	refs, err := o.LocalRefs()
	if err != nil {
		t.Fatalf("LocalRefs failed: %v", err)
	}

	for _, ref := range refs {
		if ref == "ostree-metadata" {
			t.Errorf("LocalRefs() should not return 'ostree-metadata'")
		}
	}

	if len(refs) != 2 {
		t.Errorf("expected 2 refs, got %d", len(refs))
	}

	if refs[0] != "ref1" {
		t.Errorf("refs[0] = %q, want %q", refs[0], "ref1")
	}
	if refs[1] != "ref2" {
		t.Errorf("refs[1] = %q, want %q", refs[1], "ref2")
	}
}

func TestApplyArchiveZlibLevel(t *testing.T) {
	t.Run("unset or empty is a no-op", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			items map[string][]string
		}{
			{"missing key", map[string][]string{"Ostree.RepoDir": {"/repo"}}},
			{"empty value", map[string][]string{"Ostree.RepoDir": {"/repo"}, "Ostree.ArchiveZlibLevel": {""}}},
			{"whitespace value", map[string][]string{"Ostree.RepoDir": {"/repo"}, "Ostree.ArchiveZlibLevel": {"   "}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				o, err := NewOstree(NewOstreeOptions{Config: &config.MockConfig{Items: tc.items}})
				if err != nil {
					t.Fatalf("NewOstree: %v", err)
				}
				called := false
				o.runner = func(cmd *runner.Cmd) error {
					called = true
					return nil
				}
				if err := o.ApplyArchiveZlibLevel(); err != nil {
					t.Fatalf("ApplyArchiveZlibLevel: %v", err)
				}
				if called {
					t.Fatal("expected no ostree call when Ostree.ArchiveZlibLevel is unset/empty")
				}
			})
		}
	})

	t.Run("valid levels configure ostree repo", func(t *testing.T) {
		for _, lvl := range []string{"1", "3", "9"} {
			cfg := &config.MockConfig{Items: map[string][]string{
				"Ostree.RepoDir":          {"/repo"},
				"Ostree.ArchiveZlibLevel": {lvl},
			}}
			o, err := NewOstree(NewOstreeOptions{Config: cfg})
			if err != nil {
				t.Fatalf("NewOstree: %v", err)
			}
			var gotArgs []string
			o.runner = func(cmd *runner.Cmd) error {
				gotArgs = append([]string(nil), cmd.Args...)
				return nil
			}
			if err := o.ApplyArchiveZlibLevel(); err != nil {
				t.Fatalf("ApplyArchiveZlibLevel(%s): %v", lvl, err)
			}
			want := "--repo=/repo config set archive.zlib-level " + lvl
			if got := strings.Join(gotArgs, " "); got != want {
				t.Fatalf("args = %q, want %q", got, want)
			}
		}
	})

	t.Run("invalid levels fail without invoking ostree", func(t *testing.T) {
		for _, bad := range []string{"0", "10", "-1", "abc"} {
			cfg := &config.MockConfig{Items: map[string][]string{
				"Ostree.RepoDir":          {"/repo"},
				"Ostree.ArchiveZlibLevel": {bad},
			}}
			o, err := NewOstree(NewOstreeOptions{Config: cfg})
			if err != nil {
				t.Fatalf("NewOstree: %v", err)
			}
			called := false
			o.runner = func(cmd *runner.Cmd) error {
				called = true
				return nil
			}
			if err := o.ApplyArchiveZlibLevel(); err == nil {
				t.Fatalf("expected error for invalid level %q", bad)
			}
			if called {
				t.Fatalf("ostree should not run for invalid level %q", bad)
			}
		}
	})

	t.Run("propagates command error", func(t *testing.T) {
		cfg := &config.MockConfig{Items: map[string][]string{
			"Ostree.RepoDir":          {"/repo"},
			"Ostree.ArchiveZlibLevel": {"3"},
		}}
		o, err := NewOstree(NewOstreeOptions{Config: cfg})
		if err != nil {
			t.Fatalf("NewOstree: %v", err)
		}
		o.runner = func(cmd *runner.Cmd) error {
			return fmt.Errorf("config boom")
		}
		if err := o.ApplyArchiveZlibLevel(); err == nil || !strings.Contains(err.Error(), "config boom") {
			t.Fatalf("expected config boom error, got %v", err)
		}
	})
}

func TestInitRepo_Integration(t *testing.T) {
	checkOstreeAvailable(t)

	t.Run("without ArchiveZlibLevel leaves zlib-level unset", func(t *testing.T) {
		dir := t.TempDir()
		cfg := &config.MockConfig{
			Items: map[string][]string{
				"Ostree.RepoDir": {dir},
			},
		}
		o, err := NewOstree(NewOstreeOptions{Config: cfg})
		if err != nil {
			t.Fatalf("NewOstree failed: %v", err)
		}

		if err := o.InitRepo(); err != nil {
			t.Fatalf("InitRepo failed: %v", err)
		}

		data, err := os.ReadFile(filepath.Join(dir, "config"))
		if err != nil {
			t.Fatalf("reading ostree config: %v", err)
		}
		if !strings.Contains(string(data), "lock-timeout-secs=-1") {
			t.Errorf("expected lock-timeout-secs=-1 in repo config, got:\n%s", data)
		}
		if strings.Contains(string(data), "zlib-level") {
			t.Errorf("did not expect zlib-level in repo config when unset, got:\n%s", data)
		}
	})

	t.Run("with ArchiveZlibLevel writes zlib-level", func(t *testing.T) {
		dir := t.TempDir()
		cfg := &config.MockConfig{
			Items: map[string][]string{
				"Ostree.RepoDir":          {dir},
				"Ostree.ArchiveZlibLevel": {"3"},
			},
		}
		o, err := NewOstree(NewOstreeOptions{Config: cfg})
		if err != nil {
			t.Fatalf("NewOstree failed: %v", err)
		}

		if err := o.InitRepo(); err != nil {
			t.Fatalf("InitRepo failed: %v", err)
		}

		data, err := os.ReadFile(filepath.Join(dir, "config"))
		if err != nil {
			t.Fatalf("reading ostree config: %v", err)
		}
		if !strings.Contains(string(data), "lock-timeout-secs=-1") {
			t.Errorf("expected lock-timeout-secs=-1 in repo config, got:\n%s", data)
		}
		if !strings.Contains(string(data), "zlib-level=3") {
			t.Errorf("expected zlib-level=3 in repo config, got:\n%s", data)
		}
	})
}
