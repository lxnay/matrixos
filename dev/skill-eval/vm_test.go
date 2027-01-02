package main

import (
	"archive/tar"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func initTestGitRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-q")
	runGit("config", "user.name", "test")
	runGit("config", "user.email", "test@local")
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# Skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("private/\nout/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "SKILL.md", ".gitignore")
	runGit("commit", "-q", "-m", "init")

	// Create gitignored secrets and build artifacts that must NEVER enter the microVM.
	if err := os.MkdirAll(filepath.Join(dir, "private"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "private", "signing.key"), []byte("TOP-SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "out"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "out", "big.img"), []byte("artifact"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestMicroVMExecutor_TrackedSnapshotIsolationAndCleanup(t *testing.T) {
	assetsDir := t.TempDir()
	for _, f := range []string{"vmlinuz", "initrd.img", "rootfs.squashfs"} {
		if err := os.WriteFile(filepath.Join(assetsDir, f), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	repoDir := initTestGitRepo(t)
	t.Setenv("TEST_API_SECRET", "s3cr'et-value")

	ex, err := NewMicroVMExecutor(MicroVMConfig{
		RepoDir:      repoDir,
		AssetsDir:    assetsDir,
		PerformerCmd: "fake-agent",
		ForwardEnv:   []string{"TEST_API_SECRET"},
		AllowHosts:   []string{"generativelanguage.googleapis.com"},
		KVMMode:      "false",
	})
	if err != nil {
		t.Fatalf("NewMicroVMExecutor: %v", err)
	}

	var capturedArgs []string
	var inDir, outDir string
	ex.runQemuFn = func(ctx context.Context, bin string, args []string) ([]byte, error) {
		capturedArgs = append([]string(nil), args...)
		for _, a := range args {
			if strings.Contains(a, "mount_tag=jobin") {
				for part := range strings.SplitSeq(a, ",") {
					if p, ok := strings.CutPrefix(part, "path="); ok {
						inDir = p
					}
				}
			}
			if strings.Contains(a, "mount_tag=jobout") {
				for part := range strings.SplitSeq(a, ",") {
					if p, ok := strings.CutPrefix(part, "path="); ok {
						outDir = p
					}
				}
			}
		}
		if inDir == "" || outDir == "" {
			t.Fatalf("missing jobin/jobout in qemu args: %v", args)
		}

		// Verify repo.tar contains SKILL.md and NEVER contains private/ or out/.
		f, err := os.Open(filepath.Join(inDir, "repo.tar"))
		if err != nil {
			t.Fatalf("open repo.tar: %v", err)
		}
		tr := tar.NewReader(f)
		var sawSkill bool
		for {
			hdr, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatalf("tar.Next: %v", err)
			}
			if hdr.Name == "SKILL.md" {
				sawSkill = true
			}
			if strings.HasPrefix(hdr.Name, "private") || strings.HasPrefix(hdr.Name, "out") {
				t.Errorf("forbidden gitignored path leaked into repo.tar: %s", hdr.Name)
			}
		}
		_ = f.Close()
		if !sawSkill {
			t.Error("repo.tar missing tracked SKILL.md")
		}

		info, err := os.Stat(filepath.Join(inDir, "env.sh"))
		if err != nil {
			t.Fatalf("stat env.sh: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Errorf("env.sh mode = %o, want 0600", info.Mode().Perm())
		}
		envData, _ := os.ReadFile(filepath.Join(inDir, "env.sh"))
		if !strings.Contains(string(envData), `export TEST_API_SECRET='s3cr'\''et-value'`) {
			t.Errorf("env.sh missing properly quoted secret:\n%s", envData)
		}

		// Simulate read-only subdir created inside outDir by guest (must still clean up).
		roSub := filepath.Join(outDir, "ro-sub")
		_ = os.MkdirAll(roSub, 0o700)
		_ = os.WriteFile(filepath.Join(roSub, "x"), []byte("x"), 0o600)
		_ = os.Chmod(roSub, 0o500)

		_ = os.WriteFile(filepath.Join(outDir, "exit_code"), []byte("0\n"), 0o600)
		_ = os.WriteFile(filepath.Join(outDir, "transcript.log"), []byte("agent completed task\n"), 0o600)
		_ = os.WriteFile(filepath.Join(outDir, "git_status.txt"), []byte("?? demo.txt\n"), 0o600)
		_ = os.WriteFile(filepath.Join(outDir, "diff.patch"), []byte("+demo\n"), 0o600)
		_ = os.WriteFile(filepath.Join(outDir, "checks.json"), []byte(`[{"name":"demo","passed":true,"exit_code":0}]`), 0o600)
		return []byte("boot ok"), nil
	}

	out, err := ex.RunCase(context.Background(), EvalCase{
		ID:     "test-case",
		Skill:  "SKILL.md",
		Prompt: "do work",
		Checks: []CheckSpec{{Name: "demo", Cmd: "true"}},
		Rubric: []string{"works"},
	})
	if err != nil {
		t.Fatalf("RunCase: %v", err)
	}

	joined := strings.Join(capturedArgs, " ")
	if strings.Contains(joined, "s3cr") {
		t.Errorf("secret leaked onto QEMU argv: %s", joined)
	}
	if !strings.Contains(joined, "mount_tag=jobin,security_model=none,readonly=on") {
		t.Errorf("jobin virtfs must be readonly=on: %s", joined)
	}
	if strings.Contains(joined, repoDir) {
		t.Errorf("raw host repoDir must never be mounted into QEMU: %s", joined)
	}
	if !strings.Contains(joined, "user,id=net0,restrict=on,guestfwd=tcp:10.0.2.100:3128-tcp:127.0.0.1:") {
		t.Errorf("netdev must enforce restrict=on with guestfwd proxy: %s", joined)
	}
	jobDir := filepath.Dir(inDir)
	if _, statErr := os.Stat(jobDir); !os.IsNotExist(statErr) {
		t.Errorf("expected ephemeral jobDir %s removed even with 0500 guest subdir", jobDir)
	}
	if out.ExitCode != 0 || len(out.Checks) != 1 || !out.Checks[0].Passed {
		t.Fatalf("unexpected ExecutionOutput: %+v", out)
	}
}

func TestMicroVMExecutor_ValidationAndMissingChecksFailClosed(t *testing.T) {
	if _, err := NewMicroVMExecutor(MicroVMConfig{
		RepoDir: ".", AssetsDir: ".", PerformerCmd: "true", ForwardEnv: []string{"BAD;ID"},
	}); err == nil {
		t.Fatal("expected error for invalid env var name")
	}
	if _, err := NewMicroVMExecutor(MicroVMConfig{
		RepoDir: ".", AssetsDir: ".", PerformerCmd: "true",
		UnrestrictedNet: true, AllowHosts: []string{"api.example.com"},
	}); err == nil {
		t.Fatal("expected error combining --unrestricted-net and --allow-host")
	}
	if got := escapeQemuOpt("/tmp/a,b/c"); got != "/tmp/a,,b/c" {
		t.Errorf("escapeQemuOpt = %q, want /tmp/a,,b/c", got)
	}

	// Missing checks.json when checks were expected must fail closed.
	outDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(outDir, "exit_code"), []byte("0\n"), 0o600)
	if _, err := readJobOutput(outDir, []CheckSpec{{Name: "must-run", Cmd: "true"}}, 0); err == nil {
		t.Fatal("expected error when checks.json is missing for expected checks")
	}
}
