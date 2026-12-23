package runner

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// ---------------------------------------------------------------------------
// Run / Output – real execution with a trivial command
// ---------------------------------------------------------------------------

func TestRun_Echo(t *testing.T) {
	var stdout, stderr bytes.Buffer
	err := Run(&Cmd{Name: "echo", Args: []string{"hello"}, Stdout: &stdout, Stderr: &stderr})
	if err != nil {
		t.Fatalf("Run(echo hello): unexpected error: %v", err)
	}
	if got := strings.TrimSpace(stdout.String()); got != "hello" {
		t.Errorf("stdout = %q, want %q", got, "hello")
	}
}

func TestRun_Failure(t *testing.T) {
	err := Run(&Cmd{Name: "false", Stdout: io.Discard, Stderr: io.Discard})
	if err == nil {
		t.Fatal("Run(false): expected error, got nil")
	}
}

func TestOutput_Echo(t *testing.T) {
	out, err := Output(&Cmd{Name: "echo", Args: []string{"world"}})
	if err != nil {
		t.Fatalf("Output(echo world): unexpected error: %v", err)
	}
	if got := strings.TrimSpace(string(out)); got != "world" {
		t.Errorf("output = %q, want %q", got, "world")
	}
}

func TestRun_WithDir(t *testing.T) {
	var stdout bytes.Buffer
	cmd := &Cmd{Name: "pwd", Stdout: &stdout, Stderr: io.Discard}
	cmd.Dir = "/tmp"
	if err := Run(cmd); err != nil {
		t.Fatalf("Run(pwd): unexpected error: %v", err)
	}
	got := strings.TrimSpace(stdout.String())
	// /tmp may be a symlink (e.g. /private/tmp on macOS, /sysroot/tmp on
	// ostree-based systems), so resolve it before comparing.
	want, err := filepath.EvalSymlinks("/tmp")
	if err != nil {
		want = "/tmp"
	}
	if got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
}

func TestRun_WithEnv(t *testing.T) {
	var stdout bytes.Buffer
	cmd := &Cmd{Name: "env", Stdout: &stdout, Stderr: io.Discard}
	cmd.Env = []string{"MY_TEST_VAR=hello_runner"}
	if err := Run(cmd); err != nil {
		t.Fatalf("Run(env): unexpected error: %v", err)
	}
	if !strings.Contains(stdout.String(), "MY_TEST_VAR=hello_runner") {
		t.Errorf("env output should contain MY_TEST_VAR, got: %s",
			stdout.String())
	}
}

func TestOutput_WithEnv(t *testing.T) {
	cmd := &Cmd{
		Name: "env",
		Env:  []string{"MY_OUTPUT_VAR=from_output"},
	}
	out, err := Output(cmd)
	if err != nil {
		t.Fatalf("Output(env): unexpected error: %v", err)
	}
	if !strings.Contains(string(out), "MY_OUTPUT_VAR=from_output") {
		t.Errorf("env output should contain MY_OUTPUT_VAR, got: %s", string(out))
	}
}

func TestChrootRun_PassesEnv(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 0 }
	defer func() { getEuid = origEuid }()

	origRun := Run
	defer func() { Run = origRun }()

	var capturedEnv []string
	Run = func(c *Cmd) error {
		capturedEnv = c.Env
		return nil
	}

	env := []string{"CHROOT_VAR=run_env"}
	err := ChrootRun(&ChrootCmd{
		Cmd: Cmd{
			Name:   "/bin/sh",
			Env:    env,
			Stdout: io.Discard,
			Stderr: io.Discard,
		},
		ChrootDir: "/mnt",
	})
	if err != nil {
		t.Fatalf("ChrootRun: unexpected error: %v", err)
	}
	if len(capturedEnv) != 1 || capturedEnv[0] != "CHROOT_VAR=run_env" {
		t.Errorf("env not passed through ChrootRun: got %v", capturedEnv)
	}
}

func TestChrootOutput_PassesEnv(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 0 }
	defer func() { getEuid = origEuid }()

	origOutput := Output
	defer func() { Output = origOutput }()

	var capturedEnv []string
	Output = func(c *Cmd) ([]byte, error) {
		capturedEnv = c.Env
		return nil, nil
	}

	env := []string{"CHROOT_VAR=output_env"}
	_, err := ChrootOutput(&ChrootCmd{
		Cmd:       Cmd{Name: "/bin/sh", Env: env},
		ChrootDir: "/mnt",
	})
	if err != nil {
		t.Fatalf("ChrootOutput: unexpected error: %v", err)
	}
	if len(capturedEnv) != 1 || capturedEnv[0] != "CHROOT_VAR=output_env" {
		t.Errorf("env not passed through ChrootOutput: got %v", capturedEnv)
	}
}

// ---------------------------------------------------------------------------
// chrootArgs
// ---------------------------------------------------------------------------

func TestChrootArgs_Valid(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 0 }
	defer func() { getEuid = origEuid }()

	c := &ChrootCmd{
		Cmd:       Cmd{Name: "/bin/bash", Args: []string{"-c", "ls"}},
		ChrootDir: "/mnt/root",
	}
	args, err := chrootArgs(c)
	if err != nil {
		t.Fatalf("chrootArgs: unexpected error: %v", err)
	}

	expected := []string{
		"--pid", "--fork", "--kill-child",
		"--mount", "--uts", "--ipc",
		"--mount-proc=/mnt/root/proc",
		"chroot", "/mnt/root", "/bin/bash",
		"-c", "ls",
	}
	if len(args) != len(expected) {
		t.Fatalf("len(args) = %d, want %d", len(args), len(expected))
	}
	for i := range expected {
		if args[i] != expected[i] {
			t.Errorf("args[%d] = %q, want %q", i, args[i], expected[i])
		}
	}
}

func TestChrootArgs_WithDir(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 0 }
	defer func() { getEuid = origEuid }()

	c := &ChrootCmd{
		Cmd:       Cmd{Name: "/bin/bash", Args: []string{"-c", "ls"}, Dir: "/work"},
		ChrootDir: "/mnt/root",
	}
	args, err := chrootArgs(c)
	if err != nil {
		t.Fatalf("chrootArgs: unexpected error: %v", err)
	}

	expected := []string{
		"--pid", "--fork", "--kill-child",
		"--mount", "--uts", "--ipc",
		"--mount-proc=/mnt/root/proc",
		"--wd", "/work",
		"chroot", "/mnt/root", "/bin/bash",
		"-c", "ls",
	}
	if len(args) != len(expected) {
		t.Fatalf("len(args) = %d, want %d\nargs: %v", len(args), len(expected), args)
	}
	for i := range expected {
		if args[i] != expected[i] {
			t.Errorf("args[%d] = %q, want %q", i, args[i], expected[i])
		}
	}
}

func TestChrootArgs_WithoutDir(t *testing.T) {
	c := &ChrootCmd{
		Cmd:       Cmd{Name: "/bin/bash", Args: []string{"-c", "ls"}},
		ChrootDir: "/mnt/root",
	}
	args, err := chrootArgs(c)
	if err != nil {
		t.Fatalf("chrootArgs: unexpected error: %v", err)
	}
	for _, a := range args {
		if a == "--wd" {
			t.Fatal("--wd should not be present when Dir is empty")
		}
	}
}

func TestChrootArgs_CustomChrootExec(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 0 }
	defer func() { getEuid = origEuid }()

	c := &ChrootCmd{
		Cmd:        Cmd{Name: "/bin/bash", Args: []string{"-c", "ls"}},
		ChrootExec: "/usr/local/bin/my-chroot",
		ChrootDir:  "/mnt/root",
	}
	args, err := chrootArgs(c)
	if err != nil {
		t.Fatalf("chrootArgs: unexpected error: %v", err)
	}

	expected := []string{
		"--pid", "--fork", "--kill-child",
		"--mount", "--uts", "--ipc",
		"--mount-proc=/mnt/root/proc",
		"/usr/local/bin/my-chroot", "/mnt/root", "/bin/bash",
		"-c", "ls",
	}
	if len(args) != len(expected) {
		t.Fatalf("len(args) = %d, want %d\nargs: %v", len(args), len(expected), args)
	}
	for i := range expected {
		if args[i] != expected[i] {
			t.Errorf("args[%d] = %q, want %q", i, args[i], expected[i])
		}
	}
}

func TestChrootArgs_CustomChrootExecWithDir(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 0 }
	defer func() { getEuid = origEuid }()

	c := &ChrootCmd{
		Cmd:        Cmd{Name: "/bin/bash", Args: []string{"-c", "ls"}, Dir: "/work"},
		ChrootExec: "/opt/chroot-init",
		ChrootDir:  "/mnt/root",
	}
	args, err := chrootArgs(c)
	if err != nil {
		t.Fatalf("chrootArgs: unexpected error: %v", err)
	}

	expected := []string{
		"--pid", "--fork", "--kill-child",
		"--mount", "--uts", "--ipc",
		"--mount-proc=/mnt/root/proc",
		"--wd", "/work",
		"/opt/chroot-init", "/mnt/root", "/bin/bash",
		"-c", "ls",
	}
	if len(args) != len(expected) {
		t.Fatalf("len(args) = %d, want %d\nargs: %v", len(args), len(expected), args)
	}
	for i := range expected {
		if args[i] != expected[i] {
			t.Errorf("args[%d] = %q, want %q", i, args[i], expected[i])
		}
	}
}

func TestChrootArgs_NoExtraArgs(t *testing.T) {
	c := &ChrootCmd{
		Cmd:       Cmd{Name: "/bin/sh"},
		ChrootDir: "/chroot",
	}
	args, err := chrootArgs(c)
	if err != nil {
		t.Fatalf("chrootArgs: unexpected error: %v", err)
	}
	if args[len(args)-1] != "/bin/sh" {
		t.Errorf("last arg = %q, want %q", args[len(args)-1], "/bin/sh")
	}
}

func TestChrootArgs_EmptyDir(t *testing.T) {
	_, err := chrootArgs(&ChrootCmd{Cmd: Cmd{Name: "/bin/sh"}})
	if err == nil {
		t.Fatal("expected error for empty chrootDir")
	}
}

func TestChrootArgs_EmptyExec(t *testing.T) {
	_, err := chrootArgs(&ChrootCmd{ChrootDir: "/mnt"})
	if err == nil {
		t.Fatal("expected error for empty chrootExec")
	}
}

// ---------------------------------------------------------------------------
// ChrootRun / ChrootOutput – with mocked Run/Output
// ---------------------------------------------------------------------------

func TestChrootRun_DelegatesToRun(t *testing.T) {
	origRun := Run
	defer func() { Run = origRun }()

	var captured struct {
		name string
		args []string
	}
	Run = func(c *Cmd) error {
		captured.name = c.Name
		captured.args = c.Args
		return nil
	}

	err := ChrootRun(&ChrootCmd{
		Cmd: Cmd{
			Name:   "/bin/bash",
			Args:   []string{"-c", "ls"},
			Stdout: io.Discard,
			Stderr: io.Discard,
		},
		ChrootDir: "/mnt",
	})
	if err != nil {
		t.Fatalf("ChrootRun: unexpected error: %v", err)
	}
	if captured.name != "unshare" {
		t.Errorf("command = %q, want %q", captured.name, "unshare")
	}
	if captured.args[len(captured.args)-1] != "ls" {
		t.Errorf("last arg = %q, want %q", captured.args[len(captured.args)-1], "ls")
	}
}

func TestChrootRun_CustomChrootExec(t *testing.T) {
	origRun := Run
	defer func() { Run = origRun }()

	var captured struct {
		name string
		args []string
	}
	Run = func(c *Cmd) error {
		captured.name = c.Name
		captured.args = c.Args
		return nil
	}

	err := ChrootRun(&ChrootCmd{
		Cmd: Cmd{
			Name:   "/bin/bash",
			Args:   []string{"-c", "ls"},
			Stdout: io.Discard,
			Stderr: io.Discard,
		},
		ChrootExec: "/custom/chroot-exec",
		ChrootDir:  "/mnt",
	})
	if err != nil {
		t.Fatalf("ChrootRun: unexpected error: %v", err)
	}
	if captured.name != "unshare" {
		t.Errorf("command = %q, want %q", captured.name, "unshare")
	}
	// Verify custom ChrootExec appears in args instead of default "chroot"
	found := false
	for _, a := range captured.args {
		if a == "/custom/chroot-exec" {
			found = true
		}
		if a == "chroot" {
			t.Error("default 'chroot' should not appear when ChrootExec is set")
		}
	}
	if !found {
		t.Errorf("custom ChrootExec not found in args: %v", captured.args)
	}
}

func TestChrootOutput_CustomChrootExec(t *testing.T) {
	origOutput := Output
	defer func() { Output = origOutput }()

	var capturedArgs []string
	Output = func(c *Cmd) ([]byte, error) {
		capturedArgs = c.Args
		return []byte("ok"), nil
	}

	out, err := ChrootOutput(&ChrootCmd{
		Cmd:        Cmd{Name: "/bin/echo"},
		ChrootExec: "/custom/chroot-exec",
		ChrootDir:  "/mnt",
	})
	if err != nil {
		t.Fatalf("ChrootOutput: unexpected error: %v", err)
	}
	if string(out) != "ok" {
		t.Errorf("output = %q, want %q", string(out), "ok")
	}
	// Verify custom ChrootExec appears in args instead of default "chroot"
	found := false
	for _, a := range capturedArgs {
		if a == "/custom/chroot-exec" {
			found = true
		}
		if a == "chroot" {
			t.Error("default 'chroot' should not appear when ChrootExec is set")
		}
	}
	if !found {
		t.Errorf("custom ChrootExec not found in args: %v", capturedArgs)
	}
}

func TestChrootRun_ErrorOnEmptyDir(t *testing.T) {
	err := ChrootRun(&ChrootCmd{
		Cmd: Cmd{Name: "/bin/bash", Stdout: io.Discard, Stderr: io.Discard},
	})
	if err == nil {
		t.Fatal("expected error for empty chrootDir")
	}
}

func TestChrootOutput_DelegatesToOutput(t *testing.T) {
	origOutput := Output
	defer func() { Output = origOutput }()

	Output = func(c *Cmd) ([]byte, error) {
		return []byte("mocked"), nil
	}

	out, err := ChrootOutput(&ChrootCmd{
		Cmd:       Cmd{Name: "/bin/echo"},
		ChrootDir: "/mnt",
	})
	if err != nil {
		t.Fatalf("ChrootOutput: unexpected error: %v", err)
	}
	if string(out) != "mocked" {
		t.Errorf("output = %q, want %q", string(out), "mocked")
	}
}

func TestChrootOutput_ErrorOnEmptyName(t *testing.T) {
	_, err := ChrootOutput(&ChrootCmd{ChrootDir: "/mnt"})
	if err == nil {
		t.Fatal("expected error for empty Name")
	}
}

// ---------------------------------------------------------------------------
// MockRunner basics
// ---------------------------------------------------------------------------

func TestMockRunner_Success(t *testing.T) {
	mr := NewMockRunner()
	err := mr.Run(&Cmd{Name: "cmd", Args: []string{"a", "b"}, Stdout: io.Discard, Stderr: io.Discard})
	if err != nil {
		t.Fatalf("MockRunner.Run: unexpected error: %v", err)
	}
	if len(mr.Calls) != 1 {
		t.Fatalf("len(Calls) = %d, want 1", len(mr.Calls))
	}
	if mr.Calls[0].Name != "cmd" {
		t.Errorf("Calls[0].Name = %q, want %q", mr.Calls[0].Name, "cmd")
	}
}

func TestMockRunner_FailOnCall(t *testing.T) {
	testErr := errors.New("boom")
	mr := NewMockRunnerFailOnCall(1, testErr)

	// Call 0 succeeds
	if err := mr.Run(&Cmd{Name: "a", Stdout: io.Discard, Stderr: io.Discard}); err != nil {
		t.Fatalf("call 0: unexpected error: %v", err)
	}
	// Call 1 fails
	if err := mr.Run(&Cmd{Name: "b", Stdout: io.Discard, Stderr: io.Discard}); !errors.Is(err, testErr) {
		t.Fatalf("call 1: got %v, want %v", err, testErr)
	}
	// Call 2 succeeds
	if err := mr.Run(&Cmd{Name: "c", Stdout: io.Discard, Stderr: io.Discard}); err != nil {
		t.Fatalf("call 2: unexpected error: %v", err)
	}
}

// ---------------------------------------------------------------------------
// SysProcAttr – chrootArgs --cgroup flag and forwarding
// ---------------------------------------------------------------------------

func TestChrootArgs_WithUseCgroupFD(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 0 }
	defer func() { getEuid = origEuid }()

	c := &ChrootCmd{
		Cmd: Cmd{
			Name:        "/bin/bash",
			Args:        []string{"-c", "ls"},
			SysProcAttr: &syscall.SysProcAttr{UseCgroupFD: true},
		},
		ChrootDir: "/mnt/root",
	}
	args, err := chrootArgs(c)
	if err != nil {
		t.Fatalf("chrootArgs: unexpected error: %v", err)
	}

	expected := []string{
		"--pid", "--fork", "--kill-child",
		"--mount", "--uts", "--ipc",
		"--mount-proc=/mnt/root/proc",
		"--cgroup",
		"chroot", "/mnt/root", "/bin/bash",
		"-c", "ls",
	}
	if len(args) != len(expected) {
		t.Fatalf("len(args) = %d, want %d\nargs: %v", len(args), len(expected), args)
	}
	for i := range expected {
		if args[i] != expected[i] {
			t.Errorf("args[%d] = %q, want %q", i, args[i], expected[i])
		}
	}
}

func TestChrootArgs_WithUseCgroupFDAndDir(t *testing.T) {
	origEuid := getEuid
	getEuid = func() int { return 0 }
	defer func() { getEuid = origEuid }()

	c := &ChrootCmd{
		Cmd: Cmd{
			Name:        "/bin/bash",
			Args:        []string{"-c", "ls"},
			Dir:         "/work",
			SysProcAttr: &syscall.SysProcAttr{UseCgroupFD: true},
		},
		ChrootDir: "/mnt/root",
	}
	args, err := chrootArgs(c)
	if err != nil {
		t.Fatalf("chrootArgs: unexpected error: %v", err)
	}

	expected := []string{
		"--pid", "--fork", "--kill-child",
		"--mount", "--uts", "--ipc",
		"--mount-proc=/mnt/root/proc",
		"--cgroup",
		"--wd", "/work",
		"chroot", "/mnt/root", "/bin/bash",
		"-c", "ls",
	}
	if len(args) != len(expected) {
		t.Fatalf("len(args) = %d, want %d\nargs: %v", len(args), len(expected), args)
	}
	for i := range expected {
		if args[i] != expected[i] {
			t.Errorf("args[%d] = %q, want %q", i, args[i], expected[i])
		}
	}
}

func TestChrootArgs_WithoutUseCgroupFD(t *testing.T) {
	c := &ChrootCmd{
		Cmd: Cmd{
			Name:        "/bin/bash",
			Args:        []string{"-c", "ls"},
			SysProcAttr: &syscall.SysProcAttr{UseCgroupFD: false},
		},
		ChrootDir: "/mnt/root",
	}
	args, err := chrootArgs(c)
	if err != nil {
		t.Fatalf("chrootArgs: unexpected error: %v", err)
	}
	for _, a := range args {
		if a == "--cgroup" {
			t.Fatal("--cgroup should not be present when UseCgroupFD is false")
		}
	}
}

func TestChrootArgs_NilSysProcAttr(t *testing.T) {
	c := &ChrootCmd{
		Cmd:       Cmd{Name: "/bin/bash", Args: []string{"-c", "ls"}},
		ChrootDir: "/mnt/root",
	}
	args, err := chrootArgs(c)
	if err != nil {
		t.Fatalf("chrootArgs: unexpected error: %v", err)
	}
	for _, a := range args {
		if a == "--cgroup" {
			t.Fatal("--cgroup should not be present when SysProcAttr is nil")
		}
	}
}

func TestChrootRun_ForwardsSysProcAttr(t *testing.T) {
	origRun := Run
	defer func() { Run = origRun }()

	var capturedAttr *syscall.SysProcAttr
	Run = func(c *Cmd) error {
		capturedAttr = c.SysProcAttr
		return nil
	}

	spa := &syscall.SysProcAttr{UseCgroupFD: true}
	err := ChrootRun(&ChrootCmd{
		Cmd: Cmd{
			Name:        "/bin/bash",
			Args:        []string{"-c", "ls"},
			Stdout:      io.Discard,
			Stderr:      io.Discard,
			SysProcAttr: spa,
		},
		ChrootDir: "/mnt",
	})
	if err != nil {
		t.Fatalf("ChrootRun: unexpected error: %v", err)
	}
	if capturedAttr != spa {
		t.Errorf("SysProcAttr not forwarded through ChrootRun: got %v, want %v",
			capturedAttr, spa)
	}
}

// ---------------------------------------------------------------------------
// Rootless user namespace support
// ---------------------------------------------------------------------------

func TestIsRootless(t *testing.T) {
	origEuid := getEuid
	origEnv := getEnv
	defer func() {
		getEuid = origEuid
		getEnv = origEnv
	}()

	cases := []struct {
		name      string
		euid      int
		inUserNS  string
		wantNeeds bool
		wantIn    bool
		wantRootl bool
	}{
		{"host_root", 0, "", false, false, false},
		{"in_userns", 0, "1", false, true, true},
		{"in_userns_other_val", 0, "0", false, false, false},
		{"non_root", 1000, "", true, false, true},
		{"non_root_loop_flag", 1000, "1", true, true, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			getEuid = func() int { return tc.euid }
			getEnv = func(k string) string {
				if k == InUserNSEnvVar {
					return tc.inUserNS
				}
				return ""
			}
			if got := NeedsUserNS(); got != tc.wantNeeds {
				t.Errorf("NeedsUserNS() = %v, want %v", got, tc.wantNeeds)
			}
			if got := InUserNS(); got != tc.wantIn {
				t.Errorf("InUserNS() = %v, want %v", got, tc.wantIn)
			}
			if got := IsRootless(); got != tc.wantRootl {
				t.Errorf("IsRootless() = %v, want %v", got, tc.wantRootl)
			}
		})
	}
}

func TestUserNSArgs(t *testing.T) {
	args := UserNSArgs("rm", []string{"-rf", "--", "/tmp/seed"})
	want := []string{
		"--user", "--map-auto", "--map-root-user", "--setgroups=allow",
		"--", "rm", "-rf", "--", "/tmp/seed",
	}
	if len(args) != len(want) {
		t.Fatalf("len(args) = %d, want %d: %v", len(args), len(want), args)
	}
	for i := range want {
		if args[i] != want[i] {
			t.Errorf("args[%d] = %q, want %q", i, args[i], want[i])
		}
	}
}

func TestUserNSRun_RootAndRootless(t *testing.T) {
	origEuid := getEuid
	origEnv := getEnv
	origRun := Run
	defer func() {
		getEuid = origEuid
		getEnv = origEnv
		Run = origRun
	}()
	getEnv = func(string) string { return "" }

	var captured *Cmd
	Run = func(c *Cmd) error {
		captured = c
		return nil
	}

	getEuid = func() int { return 0 }
	if err := UserNSRun(&Cmd{Name: "tar", Args: []string{"-xf", "a.tar"}}); err != nil {
		t.Fatalf("root UserNSRun: %v", err)
	}
	if captured.Name != "tar" {
		t.Errorf("root mode: Name = %q, want tar", captured.Name)
	}

	getEuid = func() int { return 1000 }
	if err := UserNSRun(&Cmd{Name: "tar", Args: []string{"-xf", "a.tar"}}); err != nil {
		t.Fatalf("rootless UserNSRun: %v", err)
	}
	if captured.Name != "unshare" {
		t.Errorf("rootless mode: Name = %q, want unshare", captured.Name)
	}
	if len(captured.Args) < 6 || captured.Args[3] != "--setgroups=allow" || captured.Args[4] != "--" || captured.Args[5] != "tar" {
		t.Errorf("rootless mode: unexpected Args = %v", captured.Args)
	}
	if err := UserNSRun(&Cmd{}); err == nil {
		t.Error("expected error for empty Name in rootless mode")
	}
}

func TestChrootRun_RootlessArgsAndEnvNoMutation(t *testing.T) {
	origEuid := getEuid
	origRun := Run
	defer func() {
		getEuid = origEuid
		Run = origRun
	}()
	getEuid = func() int { return 1000 }

	var captured *Cmd
	Run = func(c *Cmd) error {
		captured = c
		return nil
	}

	origEnv := make([]string, 2, 4)
	origEnv[0] = "FOO=bar"
	origEnv[1] = "MATRIXOS_ROOTLESS=0"
	err := ChrootRun(&ChrootCmd{
		Cmd: Cmd{
			Name:        "/bin/sh",
			Args:        []string{"-c", "true"},
			Env:         origEnv,
			SysProcAttr: &syscall.SysProcAttr{UseCgroupFD: true},
		},
		ChrootDir: "/mnt/root",
	})
	if err != nil {
		t.Fatalf("ChrootRun: %v", err)
	}
	if captured.Args[0] != "--user" || captured.Args[1] != "--map-auto" ||
		captured.Args[2] != "--map-root-user" || captured.Args[3] != "--setgroups=allow" {
		t.Errorf("missing rootless userns flags in args: %v", captured.Args)
	}
	found := 0
	for _, e := range captured.Env {
		if e == "MATRIXOS_ROOTLESS=1" {
			found++
		}
		if e == "MATRIXOS_ROOTLESS=0" {
			t.Errorf("stale MATRIXOS_ROOTLESS=0 leaked into env: %v", captured.Env)
		}
	}
	if found != 1 {
		t.Errorf("expected exactly one MATRIXOS_ROOTLESS=1, got %d in %v", found, captured.Env)
	}
	if origEnv[1] != "MATRIXOS_ROOTLESS=0" {
		t.Errorf("caller Env slice was mutated: %v", origEnv)
	}
}

func TestChrootEnv_NilStartsFromHostEnv(t *testing.T) {
	origEuid := getEuid
	defer func() { getEuid = origEuid }()
	getEuid = func() int { return 1000 }

	t.Setenv("PATH", "/usr/bin:/bin")
	env := chrootEnv(nil)
	var hasPath, hasRootless bool
	for _, e := range env {
		if strings.HasPrefix(e, "PATH=") {
			hasPath = true
		}
		if e == "MATRIXOS_ROOTLESS=1" {
			hasRootless = true
		}
	}
	if !hasPath || !hasRootless {
		t.Errorf("expected PATH and MATRIXOS_ROOTLESS=1 in env, got hasPath=%v hasRootless=%v", hasPath, hasRootless)
	}
}

func TestUserNSRun_AlreadyInUserNS(t *testing.T) {
	origEuid := getEuid
	origEnv := getEnv
	origRun := Run
	defer func() {
		getEuid = origEuid
		getEnv = origEnv
		Run = origRun
	}()
	getEuid = func() int { return 0 }
	getEnv = func(k string) string {
		if k == InUserNSEnvVar {
			return "1"
		}
		return ""
	}

	var captured *Cmd
	Run = func(c *Cmd) error {
		captured = c
		return nil
	}
	if err := UserNSRun(&Cmd{Name: "rm", Args: []string{"-rf", "/seed"}}); err != nil {
		t.Fatalf("UserNSRun in userns: %v", err)
	}
	if captured.Name != "rm" {
		t.Errorf("expected direct execution of rm inside userns, got %q", captured.Name)
	}
}

func TestChrootRun_AlreadyInUserNS(t *testing.T) {
	origEuid := getEuid
	origEnv := getEnv
	origRun := Run
	defer func() {
		getEuid = origEuid
		getEnv = origEnv
		Run = origRun
	}()
	getEuid = func() int { return 0 }
	getEnv = func(k string) string {
		if k == InUserNSEnvVar {
			return "1"
		}
		return ""
	}

	var captured *Cmd
	Run = func(c *Cmd) error {
		captured = c
		return nil
	}

	minimalEnv := []string{"MATRIXOS_DEV_DIR=/repo", "RUNNER_TYPE=releaser"}
	if err := ChrootRun(&ChrootCmd{
		Cmd: Cmd{
			Name: "/bin/bash",
			Args: []string{"-c", "true"},
			Env:  minimalEnv,
		},
		ChrootDir: "/mnt/image",
	}); err != nil {
		t.Fatalf("ChrootRun in userns: %v", err)
	}
	for _, arg := range captured.Args {
		if arg == "--user" || arg == "--map-auto" {
			t.Errorf("unexpected nested userns flag %q in args: %v", arg, captured.Args)
		}
	}
	foundRootless := false
	for _, e := range captured.Env {
		if e == RootlessEnvVar+"=1" {
			foundRootless = true
		}
	}
	if !foundRootless {
		t.Errorf("expected %s=1 injected into minimal env inside userns, got %v", RootlessEnvVar, captured.Env)
	}
}

func TestReexecInUserNS(t *testing.T) {
	origEuid := getEuid
	origEnv := getEnv
	origExe := executablePath
	origLook := lookPath
	origExec := execSyscall
	origArgs := processArgs
	origEnviron := processEnviron
	defer func() {
		getEuid = origEuid
		getEnv = origEnv
		executablePath = origExe
		lookPath = origLook
		execSyscall = origExec
		processArgs = origArgs
		processEnviron = origEnviron
	}()

	t.Run("RootNoOp", func(t *testing.T) {
		getEuid = func() int { return 0 }
		called := false
		execSyscall = func(string, []string, []string) error {
			called = true
			return nil
		}
		if err := ReexecInUserNS(); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if called {
			t.Error("execSyscall should not be called when euid is 0")
		}
	})

	t.Run("LoopGuard", func(t *testing.T) {
		getEuid = func() int { return 1000 }
		getEnv = func(k string) string {
			if k == InUserNSEnvVar {
				return "1"
			}
			return ""
		}
		called := false
		execSyscall = func(string, []string, []string) error {
			called = true
			return nil
		}
		err := ReexecInUserNS()
		if err == nil || !strings.Contains(err.Error(), InUserNSEnvVar) {
			t.Fatalf("expected loop guard error mentioning %s, got %v", InUserNSEnvVar, err)
		}
		if called {
			t.Error("execSyscall should not be called on loop guard failure")
		}
	})

	t.Run("ExecArgsAndEnv", func(t *testing.T) {
		getEuid = func() int { return 1000 }
		getEnv = func(string) string { return "" }
		executablePath = func() (string, error) { return "/opt/matrixos/vector", nil }
		lookPath = func(name string) (string, error) {
			if name != "unshare" {
				t.Errorf("lookPath(%q), want unshare", name)
			}
			return "/usr/bin/unshare", nil
		}
		processArgs = func() []string { return []string{"vector", "build", "releases", "--verbose"} }
		baseEnv := make([]string, 3, 6)
		baseEnv[0] = "PATH=/usr/bin"
		baseEnv[1] = "MATRIXOS_IN_USERNS=0"
		baseEnv[2] = "MATRIXOS_ROOTLESS=0"
		processEnviron = func() []string { return baseEnv }

		var gotPath string
		var gotArgv, gotEnv []string
		execSyscall = func(argv0 string, argv, envv []string) error {
			gotPath = argv0
			gotArgv = argv
			gotEnv = envv
			return nil
		}

		if err := ReexecInUserNS(); err != nil {
			t.Fatalf("ReexecInUserNS: %v", err)
		}
		if gotPath != "/usr/bin/unshare" {
			t.Errorf("argv0 = %q, want /usr/bin/unshare", gotPath)
		}
		wantArgv := []string{
			"/usr/bin/unshare",
			"--user", "--map-auto", "--map-root-user", "--setgroups=allow",
			"--", "/opt/matrixos/vector", "build", "releases", "--verbose",
		}
		if len(gotArgv) != len(wantArgv) {
			t.Fatalf("argv = %v, want %v", gotArgv, wantArgv)
		}
		for i := range wantArgv {
			if gotArgv[i] != wantArgv[i] {
				t.Errorf("argv[%d] = %q, want %q", i, gotArgv[i], wantArgv[i])
			}
		}
		inCount, rootlessCount := 0, 0
		for _, e := range gotEnv {
			switch e {
			case "MATRIXOS_IN_USERNS=1":
				inCount++
			case "MATRIXOS_ROOTLESS=1":
				rootlessCount++
			case "MATRIXOS_IN_USERNS=0", "MATRIXOS_ROOTLESS=0":
				t.Errorf("stale env entry leaked: %q", e)
			}
		}
		if inCount != 1 || rootlessCount != 1 {
			t.Errorf("expected exactly one of each env var, got in=%d rootless=%d in %v", inCount, rootlessCount, gotEnv)
		}
		if baseEnv[1] != "MATRIXOS_IN_USERNS=0" || baseEnv[2] != "MATRIXOS_ROOTLESS=0" {
			t.Errorf("caller environ slice was mutated: %v", baseEnv)
		}
	})

	t.Run("ErrorPaths", func(t *testing.T) {
		getEuid = func() int { return 1000 }
		getEnv = func(string) string { return "" }
		processArgs = func() []string { return []string{"vector"} }
		processEnviron = func() []string { return nil }

		executablePath = func() (string, error) { return "", fmt.Errorf("exe boom") }
		if err := ReexecInUserNS(); err == nil || !strings.Contains(err.Error(), "exe boom") {
			t.Errorf("expected executablePath error, got %v", err)
		}

		executablePath = func() (string, error) { return "/bin/vector", nil }
		lookPath = func(string) (string, error) { return "", fmt.Errorf("no unshare") }
		if err := ReexecInUserNS(); err == nil || !strings.Contains(err.Error(), "no unshare") {
			t.Errorf("expected lookPath error, got %v", err)
		}

		lookPath = func(string) (string, error) { return "/usr/bin/unshare", nil }
		execSyscall = func(string, []string, []string) error { return fmt.Errorf("exec boom") }
		if err := ReexecInUserNS(); err == nil || !strings.Contains(err.Error(), "exec boom") {
			t.Errorf("expected execSyscall error, got %v", err)
		}
	})
}

func TestChrootOutput_ForwardsSysProcAttr(t *testing.T) {
	origOutput := Output
	defer func() { Output = origOutput }()

	var capturedAttr *syscall.SysProcAttr
	Output = func(c *Cmd) ([]byte, error) {
		capturedAttr = c.SysProcAttr
		return nil, nil
	}

	spa := &syscall.SysProcAttr{UseCgroupFD: true}
	_, err := ChrootOutput(&ChrootCmd{
		Cmd: Cmd{
			Name:        "/bin/echo",
			SysProcAttr: spa,
		},
		ChrootDir: "/mnt",
	})
	if err != nil {
		t.Fatalf("ChrootOutput: unexpected error: %v", err)
	}
	if capturedAttr != spa {
		t.Errorf("SysProcAttr not forwarded through ChrootOutput: got %v, want %v",
			capturedAttr, spa)
	}
}
