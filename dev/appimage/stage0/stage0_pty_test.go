package stage0_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func openPTY(t *testing.T) (master, slave *os.File, slavePath string) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open /dev/ptmx: %v", err)
	}
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		_ = master.Close()
		t.Fatalf("TIOCSPTLCK: %v", err)
	}
	n, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		_ = master.Close()
		t.Fatalf("TIOCGPTN: %v", err)
	}
	slavePath = fmt.Sprintf("/dev/pts/%d", n)
	slave, err = os.OpenFile(slavePath, os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		_ = master.Close()
		t.Fatalf("open slave %s: %v", slavePath, err)
	}
	t.Cleanup(func() {
		_ = slave.Close()
		_ = master.Close()
	})
	return master, slave, slavePath
}

type procInfo struct {
	state     string
	pgrp      int
	startTime int64
}

func readProcInfo(pid int) *procInfo {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return nil
	}
	idx := bytes.LastIndexByte(data, ')')
	if idx < 0 || idx+2 >= len(data) {
		return nil
	}
	fields := strings.Fields(string(data[idx+2:]))
	if len(fields) < 20 {
		return nil
	}
	pgrp, err := strconv.Atoi(fields[2])
	if err != nil {
		return nil
	}
	startTime, err := strconv.ParseInt(fields[19], 10, 64)
	if err != nil {
		return nil
	}
	return &procInfo{state: fields[0], pgrp: pgrp, startTime: startTime}
}

func isAlive(pid int, expected *procInfo) bool {
	info := readProcInfo(pid)
	if info == nil || info.state == "Z" || info.state == "X" || info.state == "x" {
		return false
	}
	return expected == nil || info.startTime == expected.startTime
}

func waitForFile(path string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func readPTYUntil(fd int, needle []byte, timeout time.Duration) ([]byte, error) {
	var buf []byte
	chunk := make([]byte, 4096)
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		rem := time.Until(deadline)
		ms := int(min(rem, 100*time.Millisecond).Milliseconds())
		if ms < 1 {
			ms = 1
		}
		pfds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		nReady, err := unix.Poll(pfds, ms)
		if err != nil && !errors.Is(err, unix.EINTR) {
			return buf, err
		}
		if nReady <= 0 {
			continue
		}
		n, err := unix.Read(fd, chunk)
		if n > 0 {
			buf = append(buf, chunk[:n]...)
			if bytes.Contains(buf, needle) {
				return buf, nil
			}
		}
		if n == 0 && err == nil {
			return buf, io.EOF
		}
		if err != nil {
			if errors.Is(err, unix.EINTR) || errors.Is(err, unix.EAGAIN) {
				continue
			}
			return buf, err
		}
		if pfds[0].Revents&(unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) != 0 {
			return buf, io.EOF
		}
	}
	return buf, fmt.Errorf("timed out waiting for %q", needle)
}

func drainPTY(fd int, duration time.Duration) []byte {
	var buf []byte
	chunk := make([]byte, 4096)
	deadline := time.Now().Add(duration)
	for time.Now().Before(deadline) {
		pfds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		nReady, err := unix.Poll(pfds, 50)
		if err != nil || nReady <= 0 {
			continue
		}
		n, err := unix.Read(fd, chunk)
		if n > 0 {
			buf = append(buf, chunk[:n]...)
		}
		if n == 0 && err == nil {
			break
		}
		if err != nil && !errors.Is(err, unix.EINTR) && !errors.Is(err, unix.EAGAIN) {
			break
		}
		if pfds[0].Revents&(unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) != 0 && n == 0 {
			break
		}
	}
	return buf
}

func killTree(cmd *exec.Cmd, done <-chan error, waited *bool, vpid, spid int, vinfo, sinfo *procInfo) {
	if cmd != nil && cmd.Process != nil && waited != nil && !*waited {
		_ = cmd.Process.Kill()
		if done != nil {
			<-done
			*waited = true
		}
	}
	samePG := false
	for _, p := range []struct {
		pid  int
		info *procInfo
	}{{vpid, vinfo}, {spid, sinfo}} {
		if p.pid <= 0 || p.info == nil {
			continue
		}
		cur := readProcInfo(p.pid)
		if cur != nil && cur.state != "Z" && cur.state != "X" && cur.state != "x" &&
			cur.startTime == p.info.startTime && cur.pgrp == vpid {
			samePG = true
			break
		}
	}
	if vpid > 0 && samePG {
		_ = syscall.Kill(-vpid, syscall.SIGKILL)
	}
	for _, p := range []struct {
		pid  int
		info *procInfo
	}{{vpid, vinfo}, {spid, sinfo}} {
		if p.pid > 0 && p.info != nil && isAlive(p.pid, p.info) {
			_ = syscall.Kill(p.pid, syscall.SIGKILL)
		}
	}
}

func TestLiveShellLoop_SIGTERMAndChildGroupKill(t *testing.T) {
	initScript, err := filepath.Abs("stage0-init.sh")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("ActiveChildGroup", func(t *testing.T) {
		tmp := t.TempDir()
		matrixosDir := filepath.Join(tmp, "ws", "matrixos")
		if err := os.MkdirAll(filepath.Join(matrixosDir, "vector"), 0o755); err != nil {
			t.Fatal(err)
		}
		pidsFile := filepath.Join(tmp, "pids.txt")
		stub := filepath.Join(matrixosDir, "vector", "vector")
		script := `#!/bin/bash
trap '' HUP
sleep 30 &
spid=$!
printf '%s %s\n' "$$" "$spid" > "${PIDS_FILE}.tmp"
mv -f "${PIDS_FILE}.tmp" "${PIDS_FILE}"
wait "$spid"
`
		if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}

		master, _, slavePath := openPTY(t)
		cmd := exec.Command("bash", "-c", `source "$1"; MATRIXOS_DIR="$2"; _live_shell_loop "$3"`, "_", initScript, matrixosDir, slavePath)
		cmd.Env = append(os.Environ(), "PIDS_FILE="+pidsFile)
		if err := cmd.Start(); err != nil {
			t.Fatalf("start bash: %v", err)
		}
		var vpid, spid int
		var vinfo, sinfo *procInfo
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		waited := false
		defer func() { killTree(cmd, done, &waited, vpid, spid, vinfo, sinfo) }()

		nonce := "0123456789abcdef0123456789abcdef"
		if _, err := fmt.Fprintf(master, "ENTER 00-bedrock xterm-256color 24 80 %s\n", nonce); err != nil {
			t.Fatal(err)
		}
		if !waitForFile(pidsFile, 3*time.Second) {
			t.Fatal("stub vector did not start")
		}
		rawPids, err := os.ReadFile(pidsFile)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fmt.Sscanf(string(rawPids), "%d %d", &vpid, &spid); err != nil {
			t.Fatalf("parse pids %q: %v", rawPids, err)
		}
		vinfo = readProcInfo(vpid)
		sinfo = readProcInfo(spid)

		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			waited = true
			if rc := cmd.ProcessState.ExitCode(); rc != 143 {
				t.Fatalf("active case: expected rc=143 on SIGTERM, got %d (err=%v)", rc, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("active case: timed out waiting for _live_shell_loop to exit on SIGTERM")
		}

		deadDeadline := time.Now().Add(2 * time.Second)
		for (isAlive(vpid, vinfo) || isAlive(spid, sinfo)) && time.Now().Before(deadDeadline) {
			time.Sleep(50 * time.Millisecond)
		}
		if isAlive(vpid, vinfo) {
			t.Fatalf("stub vector %d still alive", vpid)
		}
		if isAlive(spid, sinfo) {
			t.Fatalf("subprocess %d still alive", spid)
		}
		vpid, spid = 0, 0
		if out := drainPTY(int(master.Fd()), 150*time.Millisecond); bytes.Contains(out, []byte("__MATRIXOS_SHELL_EOF_")) {
			t.Fatalf("spurious sentinel emitted: %q", out)
		}
	})

	t.Run("IdleRead", func(t *testing.T) {
		tmp := t.TempDir()
		readyFile := filepath.Join(tmp, "ready.txt")
		_, _, slavePath := openPTY(t)
		cmd := exec.Command("bash", "-c", `source "$1"; : > "$3"; _live_shell_loop "$2"`, "_", initScript, slavePath, readyFile)
		if err := cmd.Start(); err != nil {
			t.Fatalf("start bash: %v", err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		waited := false
		defer func() { killTree(cmd, done, &waited, 0, 0, nil, nil) }()

		if !waitForFile(readyFile, 3*time.Second) {
			t.Fatal("idle _live_shell_loop did not finish sourcing")
		}
		time.Sleep(150 * time.Millisecond)
		if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatalf("idle loop exited early or SIGTERM failed: %v", err)
		}
		select {
		case err := <-done:
			waited = true
			if rc := cmd.ProcessState.ExitCode(); rc != 143 {
				t.Fatalf("idle case: expected rc=143 on SIGTERM, got %d (err=%v)", rc, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("idle case: timed out waiting for _live_shell_loop to exit on SIGTERM")
		}
	})
}

func TestLiveShellLoop_HandlesShellCommandAndRejectsMalformed(t *testing.T) {
	initScript, err := filepath.Abs("stage0-init.sh")
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	ws := filepath.Join(tmp, "ws")
	matrixosDir := filepath.Join(ws, "matrixos")
	if err := os.MkdirAll(matrixosDir, 0o755); err != nil {
		t.Fatal(err)
	}

	master, _, slavePath := openPTY(t)
	cmd := exec.Command("bash", "-c", `source "$1"; WORKSPACE="$2"; MATRIXOS_DIR="$3"; _live_shell_loop "$4"`, "_", initScript, ws, matrixosDir, slavePath)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		done := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			_ = cmd.Process.Kill()
			<-done
		}
	}()

	badNonce := strings.Repeat("a", 32)
	if _, err := fmt.Fprintf(master, "SHELL 00-bedrock xterm-256color 24 80 %s\n", badNonce); err != nil {
		t.Fatal(err)
	}
	badOut, err := readPTYUntil(int(master.Fd()), []byte("__MATRIXOS_SHELL_EOF_"+badNonce+"__"), 4*time.Second)
	if err != nil {
		t.Fatalf("bad request read: %v (got %q)", err, badOut)
	}
	if !bytes.Contains(badOut, []byte("ERROR: invalid shell request")) {
		t.Fatalf("expected invalid shell request error, got %q", badOut)
	}

	okNonce := strings.Repeat("b", 32)
	if _, err := fmt.Fprintf(master, "SHELL - xterm-256color 24 80 %s\n", okNonce); err != nil {
		t.Fatal(err)
	}
	banner, err := readPTYUntil(int(master.Fd()), []byte("Attached to live Stage 0 VM"), 4*time.Second)
	if err != nil {
		t.Fatalf("banner read: %v (got %q)", err, banner)
	}
	if !bytes.Contains(banner, []byte(matrixosDir)) {
		t.Fatalf("expected banner to mention %q, got %q", matrixosDir, banner)
	}
	if _, err := io.WriteString(master, "echo LIVE_STAGE0_OK; exit 0\n"); err != nil {
		t.Fatal(err)
	}
	doneOut, err := readPTYUntil(int(master.Fd()), []byte("__MATRIXOS_SHELL_EOF_"+okNonce+"__"), 4*time.Second)
	if err != nil {
		t.Fatalf("shell command read: %v (got %q)", err, doneOut)
	}
	if !bytes.Contains(doneOut, []byte("LIVE_STAGE0_OK")) {
		t.Fatalf("expected LIVE_STAGE0_OK, got %q", doneOut)
	}
}

// TestLiveStage0WorkspaceSpace validates workspace-space.json when invoked by
// dev/appimage/test.sh --live.
func TestLiveStage0WorkspaceSpace(t *testing.T) {
	spacePath := os.Getenv("MATRIXOS_LIVE_SPACE_JSON")
	if spacePath == "" {
		t.Skip("MATRIXOS_LIVE_SPACE_JSON not set")
	}
	raw, err := os.ReadFile(spacePath)
	if err != nil {
		t.Fatalf("read %s: %v", spacePath, err)
	}
	var data struct {
		TotalBytes int64 `json:"totalBytes"`
		FreeBytes  int64 `json:"freeBytes"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatalf("unmarshal %s: %v", spacePath, err)
	}
	var minTotal int64
	if rawMin := os.Getenv("MATRIXOS_LIVE_SPACE_MIN_TOTAL"); rawMin != "" {
		v, err := strconv.ParseInt(rawMin, 10, 64)
		if err != nil {
			t.Fatalf("invalid MATRIXOS_LIVE_SPACE_MIN_TOTAL=%q: %v", rawMin, err)
		}
		minTotal = v
	}
	if data.TotalBytes <= 0 || data.TotalBytes < minTotal {
		t.Fatalf("totalBytes = %d, want > 0 and >= %d", data.TotalBytes, minTotal)
	}
	if data.FreeBytes <= 0 || data.FreeBytes > data.TotalBytes {
		t.Fatalf("freeBytes = %d out of range (0, %d]", data.FreeBytes, data.TotalBytes)
	}
}

// TestLiveStage0InteractiveShell exercises the live Stage 0 interactive shell
// over a PTY when invoked by dev/appimage/test.sh --live.
func TestLiveStage0InteractiveShell(t *testing.T) {
	apprun := os.Getenv("MATRIXOS_LIVE_SHELL_APPRUN")
	if apprun == "" {
		t.Skip("MATRIXOS_LIVE_SHELL_APPRUN not set")
	}
	cacheDir := os.Getenv("MATRIXOS_LIVE_SHELL_CACHE")
	outDir := os.Getenv("MATRIXOS_LIVE_SHELL_OUT")
	master, slave, _ := openPTY(t)

	cmd := exec.Command(
		apprun, "--headless",
		"--action=shell",
		"--private-keys=",
		"--cache="+cacheDir,
		"--out="+outDir,
		"--mem=2",
		"--cpus=2",
		"--disk-gib=20",
	)
	cmd.Stdin = slave
	cmd.Stdout = slave
	cmd.Stderr = slave
	if err := cmd.Start(); err != nil {
		t.Fatalf("start stage0 shell: %v", err)
	}
	_ = slave.Close()
	waitDone := make(chan error, 1)
	go func() { waitDone <- cmd.Wait() }()
	exited := false
	defer func() {
		if !exited {
			_ = cmd.Process.Kill()
			<-waitDone
		}
	}()

	var buf []byte
	chunk := make([]byte, 4096)
	sent := false
	var waitErr error
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case waitErr = <-waitDone:
			exited = true
		default:
		}
		if exited {
			break
		}
		pfds := []unix.PollFd{{Fd: int32(master.Fd()), Events: unix.POLLIN}}
		nReady, err := unix.Poll(pfds, 250)
		if err != nil && !errors.Is(err, unix.EINTR) {
			break
		}
		if nReady > 0 {
			n, err := unix.Read(int(master.Fd()), chunk)
			if n > 0 {
				buf = append(buf, chunk[:n]...)
				if !sent && bytes.Contains(buf, []byte("Interactive Stage 0 shell")) {
					_, _ = io.WriteString(master, "mkdir -p /workspace/matrixos/out/images && printf keep > /workspace/matrixos/out/images/keep-20261221.img.xz && printf drop > /workspace/matrixos/out/images/drop-20261221.img.xz && echo STAGE0_SHELL_LIVE_\"OK\"\nexit 0\n")
					sent = true
				}
			}
			if n == 0 && err == nil {
				break
			}
			if err != nil && !errors.Is(err, unix.EINTR) && !errors.Is(err, unix.EAGAIN) {
				break
			}
			if pfds[0].Revents&(unix.POLLHUP|unix.POLLERR|unix.POLLNVAL) != 0 && n == 0 {
				break
			}
		}
	}
	if !exited {
		select {
		case waitErr = <-waitDone:
			exited = true
		case <-time.After(15 * time.Second):
			_ = cmd.Process.Kill()
			waitErr = <-waitDone
			exited = true
		}
	}
	// Drain any final bytes emitted right before exit.
	buf = append(buf, drainPTY(int(master.Fd()), 100*time.Millisecond)...)
	if !sent || !bytes.Contains(buf, []byte("STAGE0_SHELL_LIVE_OK")) || waitErr != nil {
		t.Fatalf("Stage 0 shell check failed (sent=%v, err=%v):\n%s", sent, waitErr, string(buf))
	}
}
