package ostree

import (
	"fmt"
	"matrixos/vector/lib/config"
	"matrixos/vector/lib/runner"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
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

func TestGenerateStaticDelta_Args(t *testing.T) {
	cfg := &config.MockConfig{
		Items: map[string][]string{
			"Ostree.RepoDir": {"/repo"},
		},
	}

	t.Run("with parent commit emits chunked non-inline delta", func(t *testing.T) {
		o, err := NewOstree(NewOstreeOptions{Config: cfg, Ref: "matrixos/amd64/dev/test"})
		if err != nil {
			t.Fatalf("NewOstree: %v", err)
		}
		var deltaArgs []string
		o.runner = func(cmd *runner.Cmd) error {
			switch {
			case len(cmd.Args) >= 3 && cmd.Args[0] == "rev-parse" && cmd.Args[2] == "matrixos/amd64/dev/test":
				fmt.Fprintln(cmd.Stdout, "newrev123")
			case len(cmd.Args) >= 3 && cmd.Args[0] == "rev-parse" && cmd.Args[2] == "matrixos/amd64/dev/test^":
				fmt.Fprintln(cmd.Stdout, "oldrev456")
			case slices.Contains(cmd.Args, "static-delta") && slices.Contains(cmd.Args, "generate"):
				deltaArgs = append([]string(nil), cmd.Args...)
			}
			return nil
		}
		if err := o.GenerateStaticDelta(); err != nil {
			t.Fatalf("GenerateStaticDelta: %v", err)
		}
		for _, want := range []string{
			"--if-not-exists",
			"--to=newrev123",
			"--from=oldrev456",
			"--min-fallback-size=0",
			"--disable-bsdiff",
			"--max-chunk-size=64",
		} {
			if !slices.Contains(deltaArgs, want) {
				t.Errorf("missing %q in delta args: %v", want, deltaArgs)
			}
		}
		if slices.Contains(deltaArgs, "--inline") {
			t.Errorf("unexpected --inline in delta args: %v", deltaArgs)
		}
	})

	t.Run("without parent commit skips static delta generation quietly", func(t *testing.T) {
		o, err := NewOstree(NewOstreeOptions{Config: cfg, Ref: "matrixos/amd64/dev/test"})
		if err != nil {
			t.Fatalf("NewOstree: %v", err)
		}
		var stderr strings.Builder
		o.SetStderr(&stderr)
		var deltaCalled bool
		o.runner = func(cmd *runner.Cmd) error {
			switch {
			case len(cmd.Args) >= 3 && cmd.Args[0] == "rev-parse" && cmd.Args[2] == "matrixos/amd64/dev/test":
				fmt.Fprintln(cmd.Stdout, "newrev123")
			case len(cmd.Args) >= 3 && cmd.Args[0] == "rev-parse" && cmd.Args[2] == "matrixos/amd64/dev/test^":
				fmt.Fprintln(cmd.Stderr, "error: Commit newrev123 has no parent")
				return fmt.Errorf("exit status 1")
			case slices.Contains(cmd.Args, "static-delta") && slices.Contains(cmd.Args, "generate"):
				deltaCalled = true
			}
			return nil
		}
		if err := o.GenerateStaticDelta(); err != nil {
			t.Fatalf("GenerateStaticDelta: %v", err)
		}
		if deltaCalled {
			t.Errorf("expected static-delta generate to be skipped for first-ever branch commit")
		}
		if stderr.Len() != 0 {
			t.Errorf("expected empty stderr for parentless branch, got %q", stderr.String())
		}
	})

	t.Run("parent rev-parse real error propagates instead of masking as no parent", func(t *testing.T) {
		o, err := NewOstree(NewOstreeOptions{Config: cfg, Ref: "matrixos/amd64/dev/test"})
		if err != nil {
			t.Fatalf("NewOstree: %v", err)
		}
		var stderr strings.Builder
		o.SetStderr(&stderr)
		o.runner = func(cmd *runner.Cmd) error {
			switch {
			case len(cmd.Args) >= 3 && cmd.Args[0] == "rev-parse" && cmd.Args[2] == "matrixos/amd64/dev/test":
				fmt.Fprintln(cmd.Stdout, "newrev123")
			case len(cmd.Args) >= 3 && cmd.Args[0] == "rev-parse" && cmd.Args[2] == "matrixos/amd64/dev/test^":
				fmt.Fprintln(cmd.Stderr, "error: Permission denied")
				return fmt.Errorf("exit status 1")
			}
			return nil
		}
		if err := o.GenerateStaticDelta(); err == nil {
			t.Fatal("expected real rev-parse error to propagate")
		}
		if !strings.Contains(stderr.String(), "Permission denied") {
			t.Errorf("expected stderr to preserve error, got %q", stderr.String())
		}
	})

	t.Run("with missing parent object warns and skips static delta generation", func(t *testing.T) {
		o, err := NewOstree(NewOstreeOptions{Config: cfg, Ref: "matrixos/amd64/dev/test"})
		if err != nil {
			t.Fatalf("NewOstree: %v", err)
		}
		var stderr strings.Builder
		o.SetStderr(&stderr)
		var deltaCalled bool
		o.runner = func(cmd *runner.Cmd) error {
			switch {
			case len(cmd.Args) >= 3 && cmd.Args[0] == "rev-parse" && cmd.Args[2] == "matrixos/amd64/dev/test":
				fmt.Fprintln(cmd.Stdout, "newrev123")
			case len(cmd.Args) >= 3 && cmd.Args[0] == "rev-parse" && cmd.Args[2] == "matrixos/amd64/dev/test^":
				fmt.Fprintln(cmd.Stdout, "oldrev456")
			case len(cmd.Args) >= 1 && cmd.Args[0] == "show":
				return fmt.Errorf("missing object")
			case slices.Contains(cmd.Args, "static-delta") && slices.Contains(cmd.Args, "generate"):
				deltaCalled = true
			}
			return nil
		}
		if err := o.GenerateStaticDelta(); err != nil {
			t.Fatalf("GenerateStaticDelta: %v", err)
		}
		if deltaCalled {
			t.Errorf("expected static-delta generate to be skipped when parent object is missing")
		}
		if !strings.Contains(stderr.String(), "WARNING:") {
			t.Errorf("expected WARNING on stderr, got %q", stderr.String())
		}
	})
}

func TestGenerateStaticDelta_SuppressesRollsumDebugStderr(t *testing.T) {
	const sampleStderr = "modified: 11565\n" +
		"new reachable: metadata=10 content regular=11565 symlink=2\n" +
		"rollsum for aaa -> bbb; crcs=1 bufs=1 total=2 matchsize=3\n" +
		"rollsum for 54/11565 modified\n" +
		"part 0 n:100 compressed:1024 uncompressed:4096\n" +
		"uncompressed=4096 compressed=1024 loose=0\n" +
		"rollsum=54 objects, 12345 bytes\n" +
		"bsdiff=0 objects\n"

	mockDelta := func(deltaStderr string, deltaErr error) runner.Func {
		return func(cmd *runner.Cmd) error {
			switch {
			case len(cmd.Args) >= 3 && cmd.Args[0] == "rev-parse" && cmd.Args[2] == "matrixos/amd64/dev/test":
				fmt.Fprintln(cmd.Stdout, "newrev123")
			case len(cmd.Args) >= 3 && cmd.Args[0] == "rev-parse" && cmd.Args[2] == "matrixos/amd64/dev/test^":
				fmt.Fprintln(cmd.Stdout, "oldrev456")
			case slices.Contains(cmd.Args, "static-delta") && slices.Contains(cmd.Args, "generate"):
				if cmd.Stderr != nil {
					fmt.Fprint(cmd.Stderr, deltaStderr)
				}
				return deltaErr
			}
			return nil
		}
	}

	newObj := func(verbose bool) (*Ostree, *strings.Builder, *strings.Builder) {
		cfg := &config.MockConfig{
			Items: map[string][]string{
				"Ostree.RepoDir": {"/repo"},
			},
		}
		o, err := NewOstree(NewOstreeOptions{
			Config:  cfg,
			Ref:     "matrixos/amd64/dev/test",
			Verbose: verbose,
		})
		if err != nil {
			t.Fatal(err)
		}
		var stdout, stderr strings.Builder
		o.SetStdout(&stdout)
		o.SetStderr(&stderr)
		return o, &stdout, &stderr
	}

	t.Run("NonVerboseSuccessFiltersSpam", func(t *testing.T) {
		o, stdout, stderr := newObj(false)
		o.runner = mockDelta(sampleStderr, nil)
		if err := o.GenerateStaticDelta(); err != nil {
			t.Fatalf("GenerateStaticDelta: %v", err)
		}
		if stderr.Len() != 0 {
			t.Errorf("expected empty stderr, got %q", stderr.String())
		}
		out := stdout.String()
		for _, noise := range []string{"rollsum for ", "modified: ", "new reachable:", "part 0 "} {
			if strings.Contains(out, noise) {
				t.Errorf("stdout leaked debug line %q:\n%s", noise, out)
			}
		}
		for _, summary := range []string{"uncompressed=4096 compressed=1024 loose=0", "rollsum=54 objects, 12345 bytes", "bsdiff=0 objects"} {
			if !strings.Contains(out, summary) {
				t.Errorf("stdout missing summary line %q:\n%s", summary, out)
			}
		}
	})

	t.Run("NonVerboseFailureDumpsFullStderr", func(t *testing.T) {
		o, _, stderr := newObj(false)
		o.runner = mockDelta(sampleStderr+"fatal: disk full\n", fmt.Errorf("exit 1"))
		if err := o.GenerateStaticDelta(); err == nil {
			t.Fatal("expected error from GenerateStaticDelta")
		}
		if !strings.Contains(stderr.String(), "fatal: disk full") || !strings.Contains(stderr.String(), "rollsum for ") {
			t.Errorf("expected full stderr on failure, got %q", stderr.String())
		}
	})

	t.Run("VerboseStreamsStderrDirectly", func(t *testing.T) {
		o, stdout, stderr := newObj(true)
		o.runner = mockDelta(sampleStderr, nil)
		if err := o.GenerateStaticDelta(); err != nil {
			t.Fatalf("GenerateStaticDelta: %v", err)
		}
		if !strings.Contains(stderr.String(), "rollsum for aaa -> bbb") {
			t.Errorf("expected raw stderr in verbose mode, got %q", stderr.String())
		}
		if strings.Contains(stdout.String(), "uncompressed=4096") {
			t.Errorf("verbose mode should not duplicate summary on stdout: %q", stdout.String())
		}
	})
}

func TestGenerateStaticDelta_ChunkedHTTPPull_Integration(t *testing.T) {
	checkOstreeAvailable(t)

	const ref = "matrixos/amd64/dev/test"
	serverRepo := filepath.Join(t.TempDir(), "server-repo")
	clientRepo := filepath.Join(t.TempDir(), "client-repo")
	treeDir := t.TempDir()

	srvCfg := &config.MockConfig{
		Items: map[string][]string{"Ostree.RepoDir": {serverRepo}},
		Bools: map[string]bool{"Ostree.Gpg": false},
	}
	srvOt, err := NewOstree(NewOstreeOptions{Config: srvCfg, Ref: ref})
	if err != nil {
		t.Fatalf("NewOstree server: %v", err)
	}
	if err := srvOt.InitRepo(); err != nil {
		t.Fatalf("InitRepo server: %v", err)
	}

	writeFile := func(rel, content string) {
		t.Helper()
		full := filepath.Join(treeDir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tmpDir := t.TempDir()
	runOstree := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("ostree", args...)
		// Talk directly to the in-process httptest loopback server even when
		// http_proxy is configured in the environment, and keep ostree temp
		// files inside t.TempDir() (handles read-only /var/tmp sandboxes).
		env := os.Environ()
		for _, k := range []string{"http_proxy", "HTTP_PROXY", "https_proxy", "HTTPS_PROXY", "all_proxy", "ALL_PROXY", "TMPDIR"} {
			env = config.FilterEnvKey(env, k)
		}
		cmd.Env = append(env, "TMPDIR="+tmpDir)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("ostree %s failed: %v\n%s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}

	// Commit v1 (no parent) and publish summary.
	writeFile("usr/share/doc/a.txt", "unchanged-v1")
	writeFile("usr/share/doc/b.txt", "payload-v1")
	if err := srvOt.Commit(CommitOptions{Subject: "v1", ImageDir: treeDir}); err != nil {
		t.Fatalf("Commit v1: %v", err)
	}
	v1 := runOstree("rev-parse", "--repo="+serverRepo, ref)
	// First commit on branch has no parent: GenerateStaticDelta must skip cleanly without creating --empty deltas.
	if err := srvOt.GenerateStaticDelta(); err != nil {
		t.Fatalf("GenerateStaticDelta (v1, no parent): %v", err)
	}
	if list := runOstree("--repo="+serverRepo, "static-delta", "list"); list != "" && list != "(No static deltas)" {
		t.Fatalf("expected no static delta for first-ever branch commit v1, got %q", list)
	}
	if err := srvOt.UpdateSummary(); err != nil {
		t.Fatalf("UpdateSummary v1: %v", err)
	}

	srv := httptest.NewServer(http.FileServer(http.Dir(serverRepo)))
	defer srv.Close()

	// Initialize client repo in bare-user-only mode (rootless; ostree cannot
	// apply static deltas into an archive-mode repo).
	runOstree("init", "--repo="+clientRepo, "--mode=bare-user-only")
	runOstree("remote", "add", "--repo="+clientRepo, "--no-gpg-verify", "origin", srv.URL)
	runOstree("pull", "--repo="+clientRepo, "origin", ref)

	// Commit v2 without explicit Parent so ostree chains v2 -> v1.
	writeFile("usr/share/doc/b.txt", "payload-v2-updated")
	writeFile("usr/share/doc/c.txt", "new-in-v2")
	if err := srvOt.Commit(CommitOptions{Subject: "v2", ImageDir: treeDir}); err != nil {
		t.Fatalf("Commit v2: %v", err)
	}
	v2 := runOstree("rev-parse", "--repo="+serverRepo, ref)
	if parent := runOstree("rev-parse", "--repo="+serverRepo, ref+"^"); parent != v1 {
		t.Fatalf("ref^ = %s, want v1 %s", parent, v1)
	}

	// Generate static delta twice to verify --if-not-exists idempotency.
	if err := srvOt.GenerateStaticDelta(); err != nil {
		t.Fatalf("GenerateStaticDelta (1): %v", err)
	}
	if err := srvOt.GenerateStaticDelta(); err != nil {
		t.Fatalf("GenerateStaticDelta (2, idempotent): %v", err)
	}
	if err := srvOt.UpdateSummary(); err != nil {
		t.Fatalf("UpdateSummary v2: %v", err)
	}

	deltaList := runOstree("--repo="+serverRepo, "static-delta", "list")
	if !strings.Contains(deltaList, v1+"-"+v2) {
		t.Fatalf("static-delta list = %q, want entry containing %s-%s", deltaList, v1, v2)
	}

	// Confirm delta is chunked (superblock + part "0") rather than inlined.
	var foundSuperblock, foundPart0 bool
	if err := filepath.WalkDir(filepath.Join(serverRepo, "deltas"), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if d.Name() == "superblock" {
			foundSuperblock = true
			if _, serr := os.Stat(filepath.Join(filepath.Dir(p), "0")); serr == nil {
				foundPart0 = true
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("walking deltas dir: %v", err)
	}
	if !foundSuperblock || !foundPart0 {
		t.Fatalf("expected chunked delta files (superblock=%v, part0=%v)", foundSuperblock, foundPart0)
	}

	// Pull v2 strictly via static delta over HTTP.
	runOstree("pull", "--repo="+clientRepo, "--require-static-deltas", "origin", ref)
	if got := runOstree("rev-parse", "--repo="+clientRepo, "origin:"+ref); got != v2 {
		t.Fatalf("client commit = %s, want v2 %s", got, v2)
	}
	if got := runOstree("cat", "--repo="+clientRepo, "origin:"+ref, "/usr/share/doc/b.txt"); got != "payload-v2-updated" {
		t.Fatalf("b.txt = %q, want %q", got, "payload-v2-updated")
	}
	if got := runOstree("cat", "--repo="+clientRepo, "origin:"+ref, "/usr/share/doc/c.txt"); got != "new-in-v2" {
		t.Fatalf("c.txt = %q, want %q", got, "new-in-v2")
	}
}

func TestGenerateStaticDelta_ConcurrentWithCommit_Integration(t *testing.T) {
	checkOstreeAvailable(t)
	t.Setenv("TMPDIR", t.TempDir())

	const refA = "matrixos/amd64/dev/branch-a"
	const refB = "matrixos/amd64/dev/branch-b"
	const refC = "matrixos/amd64/dev/branch-c"
	serverRepo := filepath.Join(t.TempDir(), "server-repo")
	treeA := t.TempDir()
	treeB := t.TempDir()
	treeC := t.TempDir()
	for _, d := range []string{treeA, treeB, treeC} {
		if err := os.MkdirAll(filepath.Join(d, "usr/share"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(treeA, "usr/share/a.txt"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(treeB, "usr/share/b.txt"), []byte("b1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(treeC, "usr/share/c.txt"), []byte("c1"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := &config.MockConfig{
		Items: map[string][]string{"Ostree.RepoDir": {serverRepo}},
		Bools: map[string]bool{"Ostree.Gpg": false},
	}
	otA, err := NewOstree(NewOstreeOptions{Config: cfg, Ref: refA})
	if err != nil {
		t.Fatalf("NewOstree A: %v", err)
	}
	otB, err := NewOstree(NewOstreeOptions{Config: cfg, Ref: refB})
	if err != nil {
		t.Fatalf("NewOstree B: %v", err)
	}
	otC, err := NewOstree(NewOstreeOptions{Config: cfg, Ref: refC})
	if err != nil {
		t.Fatalf("NewOstree C: %v", err)
	}
	if err := otA.InitRepo(); err != nil {
		t.Fatalf("InitRepo: %v", err)
	}
	if err := otA.Commit(CommitOptions{Subject: "a1", ImageDir: treeA}); err != nil {
		t.Fatalf("Commit a1: %v", err)
	}
	if err := os.WriteFile(filepath.Join(treeA, "usr/share/a.txt"), []byte("v2-updated"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := otA.Commit(CommitOptions{Subject: "a2", ImageDir: treeA}); err != nil {
		t.Fatalf("Commit a2: %v", err)
	}
	if err := otC.Commit(CommitOptions{Subject: "c1", ImageDir: treeC}); err != nil {
		t.Fatalf("Commit c1: %v", err)
	}
	if err := os.WriteFile(filepath.Join(treeC, "usr/share/c.txt"), []byte("c2-updated"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := otC.Commit(CommitOptions{Subject: "c2", ImageDir: treeC}); err != nil {
		t.Fatalf("Commit c2: %v", err)
	}

	errCh := make(chan error, 3)
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		errCh <- otA.GenerateStaticDelta()
	}()
	go func() {
		defer wg.Done()
		errCh <- otC.GenerateStaticDelta()
	}()
	go func() {
		defer wg.Done()
		unlock := LockRepo(serverRepo)
		defer unlock()
		errCh <- otB.Commit(CommitOptions{Subject: "b1", ImageDir: treeB})
	}()
	wg.Wait()
	close(errCh)
	for err := range errCh {
		if err != nil {
			t.Fatalf("concurrent delta/commit failed: %v", err)
		}
	}
	if err := otA.UpdateSummary(); err != nil {
		t.Fatalf("UpdateSummary: %v", err)
	}
	if _, err := otB.LastCommit(); err != nil {
		t.Fatalf("branch B commit missing: %v", err)
	}
	out, err := exec.Command("ostree", "--repo="+serverRepo, "static-delta", "list").CombinedOutput()
	if err != nil {
		t.Fatalf("static-delta list failed: %v\n%s", err, out)
	}
	list := string(out)
	for _, pair := range []struct {
		ot   *Ostree
		name string
	}{{otA, "A"}, {otC, "C"}} {
		parent, err := pair.ot.parentCommitFromRepo(serverRepo, pair.ot.ref)
		if err != nil || parent == "" {
			t.Fatalf("branch %s parent = %q (%v)", pair.name, parent, err)
		}
		head, err := pair.ot.LastCommit()
		if err != nil {
			t.Fatalf("branch %s head: %v", pair.name, err)
		}
		if !strings.Contains(list, parent+"-"+head) {
			t.Errorf("static-delta list missing %s-%s for branch %s:\n%s", parent, head, pair.name, list)
		}
	}
}
