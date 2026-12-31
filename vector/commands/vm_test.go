package commands

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"matrixos/vector/lib/config"
)

// newTestVMDriver creates a VMDriver wired to in-process pipes,
// bypassing qemu-system-x86_64 entirely.  The caller writes to
// fakeStdout to simulate VM output and reads from fakeStdin to
// inspect what Send() wrote.
func newTestVMDriver() (vm *VMDriver, fakeStdout io.WriteCloser, fakeStdin io.ReadCloser) {
	// Pipe for VMDriver.stdout (VM → driver)
	stdoutR, stdoutW := io.Pipe()
	// Pipe for VMDriver.stdin  (driver → VM)
	stdinR, stdinW := io.Pipe()

	vm = &VMDriver{
		stdin:  stdinW,
		stdout: stdoutR,
		reader: bufio.NewReader(stdoutR),
	}
	return vm, stdoutW, stdinR
}

// --- NewVMCommand tests ---

func TestNewVMCommand(t *testing.T) {
	cmd := NewVMCommand()
	if cmd == nil {
		t.Fatal("NewVMCommand returned nil")
	}
	if cmd.Name() != "vm" {
		t.Errorf("expected name %q, got %q", "vm", cmd.Name())
	}
}

func TestVMCommandName(t *testing.T) {
	c := &VMCommand{}
	c.fs = nil // Name() is not callable without fs; use NewVMCommand.
	cmd := NewVMCommand()
	if cmd.Name() != "vm" {
		t.Errorf("expected %q, got %q", "vm", cmd.Name())
	}
}

// --- Flag parsing ---

func TestVMCommandInitDefaults(t *testing.T) {
	// Init requires config which we can't load in unit tests,
	// so test flag parsing directly on the flagset.
	c := NewVMCommand()
	// Parse with no flags – should use defaults.
	if err := c.fs.Parse([]string{}); err != nil {
		t.Fatalf("unexpected parse error: %v", err)
	}

	if c.imagePath != "" {
		t.Errorf("default imagePath should be empty, got %q", c.imagePath)
	}
	if c.memory != "4G" {
		t.Errorf("default memory should be %q, got %q", "4G", c.memory)
	}
	if c.sshPort != "" {
		t.Errorf("default sshPort should be empty, got %q", c.sshPort)
	}
	if c.cpus != "4" {
		t.Errorf("default cpus should be %q, got %q", "4", c.cpus)
	}
	if !c.graphical {
		t.Error("default graphical should be true")
	}
	if !c.gpuAccel {
		t.Error("default gpuAccel should be true")
	}
	if !c.audio {
		t.Error("default audio should be true")
	}
	if c.interactive {
		t.Error("default interactive should be false")
	}
	if c.venusAccel {
		t.Error("default venusAccel should be false")
	}
	if c.display != "sdl" {
		t.Errorf("default display should be %q, got %q", "sdl", c.display)
	}
	if c.gpuMemory != "512M" {
		t.Errorf("default gpuMemory should be %q, got %q", "512M", c.gpuMemory)
	}
	if c.waitBoot != 120*time.Second {
		t.Errorf("default waitBoot should be %v, got %v", 120*time.Second, c.waitBoot)
	}
	if c.waitTests != 120*time.Second {
		t.Errorf("default waitTests should be %v, got %v", 120*time.Second, c.waitTests)
	}
	if c.maxRunTime != 300*time.Second {
		t.Errorf("default maxRunTime should be %v, got %v", 300*time.Second, c.maxRunTime)
	}
	if c.audioDev != "pipewire" {
		t.Errorf("default audioDev should be %q, got %q", "pipewire", c.audioDev)
	}
	if c.extraDisk {
		t.Error("default extraDisk should be false")
	}
	if c.extraDiskSize != "64G" {
		t.Errorf("default extraDiskSize should be %q, got %q", "64G", c.extraDiskSize)
	}
	if c.luksKey != "" {
		t.Errorf("default luksKey should be empty, got %q", c.luksKey)
	}
	if c.snapshot {
		t.Error("default snapshot should be false")
	}
}

func TestVMCommandFlagOverrides(t *testing.T) {
	c := NewVMCommand()
	err := c.fs.Parse([]string{
		"-image", "/tmp/test.qcow2",
		"-memory", "8G",
		"-ssh_port", "3333",
		"-cpus", "8",
		"-graphical=false",
		"-gpuaccel=false",
		"-audio=false",
		"-interactive",
		"-venus",
		"-wait_boot", "60s",
		"-wait_tests", "90s",
		"-max_run_time", "600s",
		"-audio_dev", "alsa",
		"-display", "gtk",
		"-gpu_memory", "1G",
		"-extra_disk",
		"-extra_disk_size", "128G",
		"-luks_key", "/tmp/luks.key",
		"-snapshot",
	})
	if err != nil {
		t.Fatalf("unexpected parse error: %v", err)
	}
	if !c.snapshot {
		t.Error("expected snapshot=true when -snapshot flag is passed")
	}

	if c.imagePath != "/tmp/test.qcow2" {
		t.Errorf("imagePath: got %q, want %q", c.imagePath, "/tmp/test.qcow2")
	}
	if c.memory != "8G" {
		t.Errorf("memory: got %q, want %q", c.memory, "8G")
	}
	if c.sshPort != "3333" {
		t.Errorf("sshPort: got %q, want %q", c.sshPort, "3333")
	}
	if c.cpus != "8" {
		t.Errorf("cpus: got %q, want %q", c.cpus, "8")
	}
	if c.graphical {
		t.Error("graphical should be false")
	}
	if c.gpuAccel {
		t.Error("gpuAccel should be false")
	}
	if c.audio {
		t.Error("audio should be false")
	}
	if !c.interactive {
		t.Error("interactive should be true")
	}
	if !c.venusAccel {
		t.Error("venusAccel should be true")
	}
	if c.display != "gtk" {
		t.Errorf("display: got %q, want %q", c.display, "gtk")
	}
	if c.gpuMemory != "1G" {
		t.Errorf("gpuMemory: got %q, want %q", c.gpuMemory, "1G")
	}
	if c.waitBoot != 60*time.Second {
		t.Errorf("waitBoot: got %v, want %v", c.waitBoot, 60*time.Second)
	}
	if c.waitTests != 90*time.Second {
		t.Errorf("waitTests: got %v, want %v", c.waitTests, 90*time.Second)
	}
	if c.maxRunTime != 600*time.Second {
		t.Errorf("maxRunTime: got %v, want %v", c.maxRunTime, 600*time.Second)
	}
	if c.audioDev != "alsa" {
		t.Errorf("audioDev: got %q, want %q", c.audioDev, "alsa")
	}
	if !c.extraDisk {
		t.Error("extraDisk should be true")
	}
	if c.extraDiskSize != "128G" {
		t.Errorf("extraDiskSize: got %q, want %q", c.extraDiskSize, "128G")
	}
	if c.luksKey != "/tmp/luks.key" {
		t.Errorf("luksKey: got %q, want %q", c.luksKey, "/tmp/luks.key")
	}
}

// --- Run validation ---

func TestVMCommandRunMissingImage(t *testing.T) {
	c := NewVMCommand()
	_ = c.fs.Parse([]string{})
	// Manually set a cfg so we don't fail on initBaseConfig.
	c.cfg = &config.MockConfig{}

	err := c.Run()
	if err == nil {
		t.Fatal("expected error for missing --image, got nil")
	}
	if !strings.Contains(err.Error(), "missing required flag: --image") {
		t.Errorf("unexpected error: %v", err)
	}
}

// --- VMDriver.Send ---

func TestVMDriverSend(t *testing.T) {
	vm, _, fakeStdin := newTestVMDriver()
	defer fakeStdin.Close()

	go func() {
		_ = vm.Send("hello world")
		vm.stdin.Close()
	}()

	buf := make([]byte, 256)
	n, err := fakeStdin.Read(buf)
	if err != nil && err != io.EOF {
		t.Fatalf("unexpected error reading from stdin pipe: %v", err)
	}
	got := string(buf[:n])
	if got != "hello world\n" {
		t.Errorf("Send wrote %q, want %q", got, "hello world\n")
	}
}

// --- VMDriver.Expect ---

func TestExpectMatchImmediate(t *testing.T) {
	vm, fakeStdout, _ := newTestVMDriver()

	go func() {
		_, _ = fakeStdout.Write([]byte("matrixos login:"))
		fakeStdout.Close()
	}()

	if err := vm.Expect("matrixos login:", 2*time.Second); err != nil {
		t.Fatalf("Expect failed: %v", err)
	}
}

func TestMatchLoginPrompt(t *testing.T) {
	cases := []struct {
		name   string
		buf    string
		wantOK bool
	}{
		{"default hostname", "matrixos login: ", true},
		{"custom hostname", "Boot ok\r\nmatrixos-live-test login:", true},
		{"bare CR custom hostname", "progress\rmy-box login: ", true},
		{"fqdn 64-char hostname", strings.Repeat("a", 60) + ".org login:", true},
		{"ansi prefix", "\x1b[2J\x1b[Hmatrixos-live-test login:", true},
		{"ansi mid prompt", "\x1b[2Jmatrixos \x1b[0mlogin:", true},
		{"mid-line noise rejected", "starting foo login: bar\n", false},
		{"noise then real prompt", "starting foo login: bar\nmybox-01 login: ", true},
		{"empty hostname rejected", " login:", false},
		{"leading hyphen rejected", "-bad login:", false},
		{"trailing separator rejected", "bad- login:", false},
		{"too long hostname rejected", strings.Repeat("a", 65) + " login:", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			end, ok := matchLoginPrompt(tc.buf)
			if ok != tc.wantOK {
				t.Fatalf("matchLoginPrompt(%q) ok=%v, want %v", tc.buf, ok, tc.wantOK)
			}
			if ok && end <= 0 {
				t.Fatalf("expected positive match end offset for %q, got %d", tc.buf, end)
			}
		})
	}
}

func TestExpectLoginPromptAcrossChunks(t *testing.T) {
	vm, fakeStdout, _ := newTestVMDriver()
	go func() {
		_, _ = fakeStdout.Write([]byte("noise foo login: ignored\r\nmatrixos-live"))
		time.Sleep(30 * time.Millisecond)
		_, _ = fakeStdout.Write([]byte("-test login: "))
		fakeStdout.Close()
	}()
	if err := vm.ExpectLoginPrompt(2 * time.Second); err != nil {
		t.Fatalf("ExpectLoginPrompt failed: %v", err)
	}
}

func TestExpectMatchAcrossChunks(t *testing.T) {
	vm, fakeStdout, _ := newTestVMDriver()

	go func() {
		// Write the target string split across two writes.
		_, _ = fakeStdout.Write([]byte("matrix"))
		time.Sleep(50 * time.Millisecond)
		_, _ = fakeStdout.Write([]byte("os login:"))
		fakeStdout.Close()
	}()

	if err := vm.Expect("matrixos login:", 2*time.Second); err != nil {
		t.Fatalf("Expect failed: %v", err)
	}
}

func TestExpectTimeout(t *testing.T) {
	vm, fakeStdout, _ := newTestVMDriver()
	defer fakeStdout.Close()

	// Never write what is expected; should timeout.
	go func() {
		_, _ = fakeStdout.Write([]byte("some other output\n"))
		// Block to keep the pipe open longer than the timeout.
		time.Sleep(5 * time.Second)
	}()

	err := vm.Expect("matrixos login:", 200*time.Millisecond)
	if err == nil {
		t.Fatal("expected timeout error, got nil")
	}
	if !strings.Contains(err.Error(), "timeout waiting for pattern") {
		t.Errorf("expected timeout error, got: %v", err)
	}
}

func TestExpectEOFBeforeMatch(t *testing.T) {
	vm, fakeStdout, _ := newTestVMDriver()

	go func() {
		_, _ = fakeStdout.Write([]byte("some output but not the target"))
		fakeStdout.Close()
	}()

	err := vm.Expect("matrixos login:", 2*time.Second)
	if err == nil {
		t.Fatal("expected EOF error, got nil")
	}
	if !strings.Contains(err.Error(), "EOF reached while waiting for pattern") {
		t.Errorf("expected EOF error, got: %v", err)
	}
}

func TestExpectBufferTrimming(t *testing.T) {
	vm, fakeStdout, _ := newTestVMDriver()

	go func() {
		// Write enough data to trigger the 4096-byte trim logic.
		filler := strings.Repeat("x", 5000)
		_, _ = fakeStdout.Write([]byte(filler))
		// Now write the target after the trim boundary.
		_, _ = fakeStdout.Write([]byte("TARGET_FOUND"))
		fakeStdout.Close()
	}()

	if err := vm.Expect("TARGET_FOUND", 2*time.Second); err != nil {
		t.Fatalf("Expect failed after buffer trim: %v", err)
	}
}

func TestExpectWithANSISequences(t *testing.T) {
	vm, fakeStdout, _ := newTestVMDriver()

	go func() {
		// Write output with ANSI escape sequences interspersed.
		_, _ = fakeStdout.Write([]byte("\x1b[2Jmatrixos \x1b[0mlogin:"))
		fakeStdout.Close()
	}()

	// The match buffer includes raw bytes (ANSI stripping only affects print output),
	// so the target must still appear verbatim in the raw stream.
	if err := vm.Expect("login:", 2*time.Second); err != nil {
		t.Fatalf("Expect failed with ANSI output: %v", err)
	}
}

func TestExpectEmptyTarget(t *testing.T) {
	vm, fakeStdout, _ := newTestVMDriver()

	go func() {
		_, _ = fakeStdout.Write([]byte("anything"))
		fakeStdout.Close()
	}()

	// Empty string is always contained in any string.
	if err := vm.Expect("", 2*time.Second); err != nil {
		t.Fatalf("Expect failed for empty target: %v", err)
	}
}

// --- NewVMDriver ---

func TestNewVMDriverReturnsNonNil(t *testing.T) {
	// We pass a bogus binary that won't exist, but NewVMDriver only creates
	// the exec.Cmd without starting it, so it should succeed.
	ctx := context.Background()
	vm, err := NewVMDriver(ctx, []string{"-version"})
	if err != nil {
		t.Fatalf("NewVMDriver returned error: %v", err)
	}
	if vm == nil {
		t.Fatal("NewVMDriver returned nil")
	}
	if vm.cmd == nil {
		t.Error("VMDriver.cmd is nil")
	}
	if vm.stdin == nil {
		t.Error("VMDriver.stdin is nil")
	}
	if vm.stdout == nil {
		t.Error("VMDriver.stdout is nil")
	}
	if vm.reader == nil {
		t.Error("VMDriver.reader is nil")
	}
}

func TestNewVMDriverContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	vm, err := NewVMDriver(ctx, []string{"-version"})
	if err != nil {
		t.Fatalf("NewVMDriver returned error: %v", err)
	}
	// Cancel before starting — just verifying it doesn't panic.
	cancel()
	_ = vm
}

// --- Multiple Expect calls in sequence ---

func TestExpectSequentialMatches(t *testing.T) {
	vm, fakeStdout, _ := newTestVMDriver()

	go func() {
		_, _ = fakeStdout.Write([]byte("matrixos login: "))
		time.Sleep(50 * time.Millisecond)
		_, _ = fakeStdout.Write([]byte("Password: "))
		time.Sleep(50 * time.Millisecond)
		_, _ = fakeStdout.Write([]byte("root@matrixos# "))
		fakeStdout.Close()
	}()

	if err := vm.Expect("matrixos login:", 2*time.Second); err != nil {
		t.Fatalf("first Expect failed: %v", err)
	}
	if err := vm.Expect("Password:", 2*time.Second); err != nil {
		t.Fatalf("second Expect failed: %v", err)
	}
	if err := vm.Expect("#", 2*time.Second); err != nil {
		t.Fatalf("third Expect failed: %v", err)
	}
}

// --- Send and Expect interaction ---

func TestSendAndExpect(t *testing.T) {
	vm, fakeStdout, fakeStdin := newTestVMDriver()

	go func() {
		// Simulate: login prompt → read username → password prompt
		_, _ = fakeStdout.Write([]byte("login: "))

		// Read what the driver sends.
		buf := make([]byte, 256)
		n, _ := fakeStdin.Read(buf)
		got := string(buf[:n])
		if got != "root\n" {
			t.Errorf("expected %q from Send, got %q", "root\n", got)
		}

		_, _ = fakeStdout.Write([]byte("Password: "))

		n, _ = fakeStdin.Read(buf)
		got = string(buf[:n])
		if got != "matrix\n" {
			t.Errorf("expected %q from Send, got %q", "matrix\n", got)
		}

		_, _ = fakeStdout.Write([]byte("root@matrixos# "))
		fakeStdout.Close()
		fakeStdin.Close()
	}()

	if err := vm.Expect("login:", 2*time.Second); err != nil {
		t.Fatalf("Expect login failed: %v", err)
	}
	if err := vm.Send("root"); err != nil {
		t.Fatalf("Send root failed: %v", err)
	}
	if err := vm.Expect("Password:", 2*time.Second); err != nil {
		t.Fatalf("Expect password failed: %v", err)
	}
	if err := vm.Send("matrix"); err != nil {
		t.Fatalf("Send password failed: %v", err)
	}
	if err := vm.Expect("#", 2*time.Second); err != nil {
		t.Fatalf("Expect prompt failed: %v", err)
	}
}

// --- gpuAccel flag ---

func TestVMCommandGpuAccelDefault(t *testing.T) {
	c := NewVMCommand()
	if err := c.fs.Parse([]string{}); err != nil {
		t.Fatalf("unexpected parse error: %v", err)
	}
	if !c.gpuAccel {
		t.Error("gpuAccel should default to true")
	}
}

func TestVMCommandGpuAccelDisabled(t *testing.T) {
	c := NewVMCommand()
	if err := c.fs.Parse([]string{"-gpuaccel=false"}); err != nil {
		t.Fatalf("unexpected parse error: %v", err)
	}
	if c.gpuAccel {
		t.Error("gpuAccel should be false after -gpuaccel=false")
	}
}

func TestVMCommandGpuAccelDisabledWithNonGraphical(t *testing.T) {
	// Both flags can coexist; gpuAccel is irrelevant when graphical is off,
	// but parsing should still succeed.
	c := NewVMCommand()
	if err := c.fs.Parse([]string{"-gpuaccel=false", "-graphical=false"}); err != nil {
		t.Fatalf("unexpected parse error: %v", err)
	}
	if c.gpuAccel {
		t.Error("gpuAccel should be false")
	}
	if c.graphical {
		t.Error("graphical should be false")
	}
}

func TestVMCommandGpuAccelExplicitTrue(t *testing.T) {
	c := NewVMCommand()
	if err := c.fs.Parse([]string{"-gpuaccel=true"}); err != nil {
		t.Fatalf("unexpected parse error: %v", err)
	}
	if !c.gpuAccel {
		t.Error("gpuAccel should be true when explicitly set to true")
	}
}

// --- extra_disk flags ---

func TestVMCommandExtraDiskDefault(t *testing.T) {
	c := NewVMCommand()
	if err := c.fs.Parse([]string{}); err != nil {
		t.Fatalf("unexpected parse error: %v", err)
	}
	if c.extraDisk {
		t.Error("extraDisk should default to false")
	}
	if c.extraDiskSize != "64G" {
		t.Errorf("extraDiskSize should default to %q, got %q", "64G", c.extraDiskSize)
	}
}

func TestVMCommandExtraDiskEnabled(t *testing.T) {
	c := NewVMCommand()
	if err := c.fs.Parse([]string{"-extra_disk"}); err != nil {
		t.Fatalf("unexpected parse error: %v", err)
	}
	if !c.extraDisk {
		t.Error("extraDisk should be true after -extra_disk")
	}
	// Size should still be the default.
	if c.extraDiskSize != "64G" {
		t.Errorf("extraDiskSize should be %q, got %q", "64G", c.extraDiskSize)
	}
}

func TestVMCommandExtraDiskSizeOverride(t *testing.T) {
	c := NewVMCommand()
	if err := c.fs.Parse([]string{"-extra_disk", "-extra_disk_size", "256G"}); err != nil {
		t.Fatalf("unexpected parse error: %v", err)
	}
	if !c.extraDisk {
		t.Error("extraDisk should be true")
	}
	if c.extraDiskSize != "256G" {
		t.Errorf("extraDiskSize: got %q, want %q", c.extraDiskSize, "256G")
	}
}

func TestVMCommandExtraDiskSizeWithoutExtraDisk(t *testing.T) {
	// Setting the size without enabling extra_disk should parse fine;
	// the size is simply ignored at runtime.
	c := NewVMCommand()
	if err := c.fs.Parse([]string{"-extra_disk_size", "100G"}); err != nil {
		t.Fatalf("unexpected parse error: %v", err)
	}
	if c.extraDisk {
		t.Error("extraDisk should be false")
	}
	if c.extraDiskSize != "100G" {
		t.Errorf("extraDiskSize: got %q, want %q", c.extraDiskSize, "100G")
	}
}

// --- Constants ---

func TestConstants(t *testing.T) {
	bin := qemuSystemBinary()
	if !strings.HasPrefix(bin, "qemu-system-") {
		t.Errorf("qemuSystemBinary(): got %q, want prefix %q", bin, "qemu-system-")
	}
	if rootPassword != "matrix" {
		t.Errorf("rootPassword: got %q, want %q", rootPassword, "matrix")
	}
	if vmLoginStepTimeout < 30*time.Second {
		t.Errorf("vmLoginStepTimeout = %v, want >= 30s for nested-KVM logins", vmLoginStepTimeout)
	}
}

// --- budgetRemaining ---

func TestBudgetRemainingCappedByCap(t *testing.T) {
	// Budget is large; result must be capped to cap.
	start := time.Now()
	got := budgetRemaining(start, 10*time.Second, 3*time.Second)
	if got > 3*time.Second {
		t.Errorf("expected result <= cap (3s), got %v", got)
	}
	if got <= 0 {
		t.Errorf("expected positive result, got %v", got)
	}
}

func TestBudgetRemainingDecrementsByElapsed(t *testing.T) {
	// Start is 2s in the past; budget is 5s; cap is 5s.
	// Remaining should be ~3s, not 5s.
	start := time.Now().Add(-2 * time.Second)
	got := budgetRemaining(start, 5*time.Second, 5*time.Second)
	if got >= 4*time.Second {
		t.Errorf("budget should be reduced by elapsed time; got %v, want < 4s", got)
	}
	if got <= 0 {
		t.Errorf("expected positive result, got %v", got)
	}
}

func TestBudgetRemainingExpired(t *testing.T) {
	// Start is 10s in the past; budget is only 5s → already expired.
	start := time.Now().Add(-10 * time.Second)
	got := budgetRemaining(start, 5*time.Second, 5*time.Second)
	if got > 0 {
		t.Errorf("expected non-positive result for expired budget, got %v", got)
	}
}

func TestBudgetRemainingCapWinsOverBudget(t *testing.T) {
	// Both budget and cap are large; cap must still win.
	start := time.Now()
	got := budgetRemaining(start, 100*time.Second, 1*time.Second)
	if got > 1*time.Second {
		t.Errorf("cap should limit result to 1s, got %v", got)
	}
}

func TestBudgetRemainingBudgetWinsOverCap(t *testing.T) {
	// 4s elapsed out of 5s budget; remaining ≈1s, cap is 10s → budget wins.
	start := time.Now().Add(-4 * time.Second)
	got := budgetRemaining(start, 5*time.Second, 10*time.Second)
	if got >= 2*time.Second {
		t.Errorf("depleted budget should limit result, got %v", got)
	}
	if got <= 0 {
		t.Errorf("expected positive result, got %v", got)
	}
}

// --- matchTestResult & ExpectTestResult ---

func TestMatchTestResult(t *testing.T) {
	tests := []struct {
		name     string
		buf      string
		eof      bool
		wantCode int
		wantEnd  int
		wantOK   bool
	}{
		{
			name:     "start of buffer with CRLF",
			buf:      "TEST_RESULT:0\r\n",
			wantCode: 0,
			wantEnd:  15,
			wantOK:   true,
		},
		{
			name:     "after newline with LF",
			buf:      "logs\nTEST_RESULT:42\ntrailing",
			wantCode: 42,
			wantEnd:  20,
			wantOK:   true,
		},
		{
			name:     "CR-only terminator",
			buf:      "logs\rTEST_RESULT:7\rnext",
			wantCode: 7,
			wantEnd:  19,
			wantOK:   true,
		},
		{
			name:     "ignores echoed printf command and matches real line",
			buf:      "root@matrixos # printf '\\nTEST_RESULT:%d\\n' \"${?}\"\r\n\r\nTEST_RESULT:0\r\n",
			wantCode: 0,
			wantEnd:  69,
			wantOK:   true,
		},
		{
			name:   "rejects mid-line spoof",
			buf:    "Dec 21 proc[1]: TEST_RESULT:0\r\n",
			wantOK: false,
		},
		{
			name:   "rejects trailing non-digits",
			buf:    "TEST_RESULT:0foo\n",
			wantOK: false,
		},
		{
			name:     "skips overflowing integer and finds subsequent valid result",
			buf:      "TEST_RESULT:99999999999999999999999\nTEST_RESULT:0\n",
			wantCode: 0,
			wantEnd:  50,
			wantOK:   true,
		},
		{
			name:   "waits on incomplete line before EOF",
			buf:    "TEST_RESULT:1",
			eof:    false,
			wantOK: false,
		},
		{
			name:     "accepts trailing result at clean EOF without newline",
			buf:      "TEST_RESULT:2",
			eof:      true,
			wantCode: 2,
			wantEnd:  13,
			wantOK:   true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			code, end, ok := matchTestResult(tc.buf, tc.eof)
			if ok != tc.wantOK || code != tc.wantCode || end != tc.wantEnd {
				t.Errorf("matchTestResult(%q, %v) = (%d, %d, %v), want (%d, %d, %v)",
					tc.buf, tc.eof, code, end, ok, tc.wantCode, tc.wantEnd, tc.wantOK)
			}
		})
	}
}

func TestExpectTestResultSuccessIgnoresEchoedCommand(t *testing.T) {
	vm, fakeStdout, fakeStdin := newTestVMDriver()
	defer fakeStdin.Close()

	go func() {
		_, _ = fakeStdout.Write([]byte("root@matrixos /tmp/tests # printf '\\nTEST_RESULT:%d\\n' \"${?}\"\r\n"))
		_, _ = fakeStdout.Write([]byte("\r\nTEST_RESULT:0\r\ntrailing"))
		fakeStdout.Close()
	}()

	code, err := vm.ExpectTestResult(2 * time.Second)
	if err != nil {
		t.Fatalf("ExpectTestResult failed: %v", err)
	}
	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}
	if err := vm.Expect("trailing", 2*time.Second); err != nil {
		t.Errorf("expected remaining buffer to preserve trailing bytes: %v", err)
	}
}

func TestExpectTestResultNonZeroFailsFast(t *testing.T) {
	vm, fakeStdout, fakeStdin := newTestVMDriver()
	done := make(chan struct{})
	defer func() {
		close(done)
		fakeStdout.Close()
		fakeStdin.Close()
		<-vm.pumpDone
	}()

	go func() {
		_, _ = fakeStdout.Write([]byte("root@matrixos /tmp/tests # printf '\\nTEST_RESULT:%d\\n' \"${?}\"\r\n"))
		_, _ = fakeStdout.Write([]byte("\r\nTEST_RESULT:1\r\n"))
		<-done
	}()

	start := time.Now()
	code, err := vm.ExpectTestResult(3 * time.Second)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("ExpectTestResult returned unexpected error: %v", err)
	}
	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}
	if elapsed > time.Second {
		t.Errorf("ExpectTestResult did not fail fast: took %v", elapsed)
	}
}

func TestExpectTestResultMultiDigitAcrossChunks(t *testing.T) {
	vm, fakeStdout, fakeStdin := newTestVMDriver()
	defer fakeStdin.Close()

	go func() {
		_, _ = fakeStdout.Write([]byte("\nTEST_RESULT:1"))
		_, _ = fakeStdout.Write([]byte("27\n"))
		fakeStdout.Close()
	}()

	code, err := vm.ExpectTestResult(2 * time.Second)
	if err != nil {
		t.Fatalf("ExpectTestResult failed: %v", err)
	}
	if code != 127 {
		t.Errorf("expected exit code 127, got %d", code)
	}
}

func TestExpectTestResultAtEOFWithoutNewline(t *testing.T) {
	vm, fakeStdout, fakeStdin := newTestVMDriver()
	defer fakeStdin.Close()

	go func() {
		_, _ = fakeStdout.Write([]byte("TEST_RESULT:2"))
		fakeStdout.Close()
	}()

	code, err := vm.ExpectTestResult(2 * time.Second)
	if err != nil {
		t.Fatalf("ExpectTestResult failed: %v", err)
	}
	if code != 2 {
		t.Errorf("expected exit code 2, got %d", code)
	}
}

func TestExpectTestResultTimeout(t *testing.T) {
	vm, fakeStdout, fakeStdin := newTestVMDriver()
	done := make(chan struct{})
	defer func() {
		close(done)
		fakeStdout.Close()
		fakeStdin.Close()
		<-vm.pumpDone
	}()

	go func() {
		_, _ = fakeStdout.Write([]byte("printf '\\nTEST_RESULT:%d\\n' \"${?}\"\r\nstill running...\r\n"))
		<-done
	}()

	code, err := vm.ExpectTestResult(150 * time.Millisecond)
	if err == nil {
		t.Fatal("expected timeout error, got nil")
	}
	if code != -1 {
		t.Errorf("expected code -1 on timeout, got %d", code)
	}
	if !strings.Contains(err.Error(), "timeout waiting for pattern") {
		t.Errorf("expected timeout error, got: %v", err)
	}
}

func TestExpectTestResultReadErrorDoesNotAcceptTruncatedCode(t *testing.T) {
	vm, fakeStdout, fakeStdin := newTestVMDriver()
	defer fakeStdin.Close()
	pw := fakeStdout.(*io.PipeWriter)
	readErr := errors.New("simulated serial read error")

	go func() {
		_, _ = pw.Write([]byte("TEST_RESULT:1"))
		_ = pw.CloseWithError(readErr)
	}()

	code, err := vm.ExpectTestResult(2 * time.Second)
	if !errors.Is(err, readErr) {
		t.Fatalf("expected read error %v, got code=%d err=%v", readErr, code, err)
	}
	if code != -1 {
		t.Errorf("expected code -1 on read error, got %d", code)
	}
}

func TestResolveLuksPassphrase(t *testing.T) {
	tmp := t.TempDir()
	keyFile := filepath.Join(tmp, "key.bin")
	rawKey := []byte{0x00, 0x73, 0x65, 0x63, 0xff, '\n'}
	if err := os.WriteFile(keyFile, rawKey, 0o600); err != nil {
		t.Fatal(err)
	}
	emptyKeyFile := filepath.Join(tmp, "empty.bin")
	if err := os.WriteFile(emptyKeyFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("interactive_ignores_config_and_flag", func(t *testing.T) {
		c := &VMCommand{
			interactive: true,
			luksKey:     "flag-pass",
			cfg: &config.MockConfig{
				Bools: map[string]bool{"Imager.Encryption": true},
				Items: map[string][]string{"Imager.EncryptionKey": {"cfg-pass"}},
			},
		}
		got, ok, err := c.resolveLuksPassphrase()
		if err != nil || ok || got != nil {
			t.Fatalf("got (%v, %v, %v), want (nil, false, nil)", got, ok, err)
		}
	})

	t.Run("encryption_disabled_no_flag", func(t *testing.T) {
		c := &VMCommand{
			cfg: &config.MockConfig{
				Bools: map[string]bool{"Imager.Encryption": false},
				Items: map[string][]string{"Imager.EncryptionKey": {"cfg-pass"}},
			},
		}
		got, ok, err := c.resolveLuksPassphrase()
		if err != nil || ok || got != nil {
			t.Fatalf("got (%v, %v, %v), want (nil, false, nil)", got, ok, err)
		}
	})

	t.Run("config_literal", func(t *testing.T) {
		c := &VMCommand{
			cfg: &config.MockConfig{
				Bools: map[string]bool{"Imager.Encryption": true},
				Items: map[string][]string{"Imager.EncryptionKey": {"MatrixOS2026Enc"}},
			},
		}
		got, ok, err := c.resolveLuksPassphrase()
		if err != nil || !ok || string(got) != "MatrixOS2026Enc" {
			t.Fatalf("got (%q, %v, %v), want (%q, true, nil)", got, ok, err, "MatrixOS2026Enc")
		}
	})

	t.Run("config_keyfile_raw_bytes", func(t *testing.T) {
		c := &VMCommand{
			cfg: &config.MockConfig{
				Bools: map[string]bool{"Imager.Encryption": true},
				Items: map[string][]string{"Imager.EncryptionKey": {keyFile}},
			},
		}
		got, ok, err := c.resolveLuksPassphrase()
		if err != nil || !ok || !bytes.Equal(got, rawKey) {
			t.Fatalf("got (%x, %v, %v), want (%x, true, nil)", got, ok, err, rawKey)
		}
	})

	t.Run("config_missing_or_empty_key", func(t *testing.T) {
		c := &VMCommand{
			cfg: &config.MockConfig{
				Bools: map[string]bool{"Imager.Encryption": true},
				Items: map[string][]string{},
			},
		}
		if _, _, err := c.resolveLuksPassphrase(); err == nil {
			t.Fatal("expected error when Imager.EncryptionKey is missing")
		}
	})

	t.Run("flag_literal_overrides_disabled_config", func(t *testing.T) {
		c := &VMCommand{
			luksKey: "override-pass",
			cfg: &config.MockConfig{
				Bools: map[string]bool{"Imager.Encryption": false},
			},
		}
		got, ok, err := c.resolveLuksPassphrase()
		if err != nil || !ok || string(got) != "override-pass" {
			t.Fatalf("got (%q, %v, %v), want (%q, true, nil)", got, ok, err, "override-pass")
		}
	})

	t.Run("flag_keyfile", func(t *testing.T) {
		c := &VMCommand{
			luksKey: keyFile,
			cfg: &config.MockConfig{
				Bools: map[string]bool{"Imager.Encryption": false},
			},
		}
		got, ok, err := c.resolveLuksPassphrase()
		if err != nil || !ok || !bytes.Equal(got, rawKey) {
			t.Fatalf("got (%x, %v, %v), want (%x, true, nil)", got, ok, err, rawKey)
		}
	})

	t.Run("empty_keyfile_errors", func(t *testing.T) {
		c := &VMCommand{luksKey: emptyKeyFile}
		if _, _, err := c.resolveLuksPassphrase(); err == nil {
			t.Fatal("expected error for empty key file")
		}
	})

	t.Run("oversized_keyfile_errors", func(t *testing.T) {
		bigFile := filepath.Join(tmp, "big.bin")
		if err := os.WriteFile(bigFile, bytes.Repeat([]byte("k"), maxSmbiosCredBytes+1), 0o600); err != nil {
			t.Fatal(err)
		}
		c := &VMCommand{luksKey: bigFile}
		if _, _, err := c.resolveLuksPassphrase(); err == nil {
			t.Fatal("expected error for oversized key file")
		}
	})

	t.Run("directory_keypath_errors", func(t *testing.T) {
		c := &VMCommand{luksKey: tmp}
		if _, _, err := c.resolveLuksPassphrase(); err == nil {
			t.Fatal("expected error for non-regular key path")
		}
	})
}

func TestWriteLuksCredentialFile(t *testing.T) {
	tmp := t.TempDir()
	raw := []byte("MatrixOS\x00\xffPass\n")

	path, err := writeLuksCredentialFile(tmp, raw)
	if err != nil {
		t.Fatalf("writeLuksCredentialFile: %v", err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if mode := fi.Mode().Perm(); mode != 0o600 {
		t.Errorf("mode = %o, want 0600", mode)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	const prefix = "io.systemd.credential.binary:cryptsetup.passphrase="
	if !strings.HasPrefix(string(content), prefix) {
		t.Fatalf("unexpected prefix in %q", string(content))
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(string(content), prefix))
	if err != nil {
		t.Fatalf("base64 decode: %v", err)
	}
	if !bytes.Equal(decoded, raw) {
		t.Errorf("decoded %x, want %x", decoded, raw)
	}

	if _, err := writeLuksCredentialFile(tmp, nil); err == nil {
		t.Error("expected error for empty passphrase")
	}
	if _, err := writeLuksCredentialFile(tmp, bytes.Repeat([]byte("a"), maxSmbiosCredBytes)); err == nil {
		t.Error("expected error for oversized passphrase")
	}
}

func TestQemuSnapshotEnv(t *testing.T) {
	if got, cleanup := snapshotOverlayDir(false, "/tmp/sub"); got != "" {
		cleanup()
		t.Fatalf("expected empty dir when snapshot=false, got %q", got)
	} else {
		cleanup()
	}
	if got, cleanup := snapshotOverlayDir(true, "/tmp/sub"); got == "/tmp" {
		cleanup()
		t.Fatalf("snapshotOverlayDir returned literal /tmp (QEMU rewrites it to /var/tmp)")
	} else {
		cleanup()
	}
	if got, cleanup := snapshotOverlayDir(true, "/var/tmp/disk-sub"); got == "/var/tmp/disk-sub" {
		cleanup()
		t.Fatalf("snapshotOverlayDir accepted non-/tmp fallback %q", got)
	} else {
		cleanup()
	}
	if env := qemuSnapshotEnv(""); env != nil {
		t.Fatalf("expected nil env when snapshotDir is empty, got %v", env)
	}
	env := qemuSnapshotEnv("/dev/shm")
	if env == nil {
		t.Fatal("expected non-nil env for /dev/shm")
	}
	matches := 0
	for _, entry := range env {
		if strings.HasPrefix(entry, "TMPDIR=") {
			matches++
			if entry != "TMPDIR=/dev/shm" {
				t.Fatalf("unexpected TMPDIR entry %q", entry)
			}
		}
	}
	if matches != 1 {
		t.Fatalf("expected exactly one TMPDIR entry, got %d", matches)
	}
}
