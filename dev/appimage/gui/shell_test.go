package main

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestIsValidChrootTarget(t *testing.T) {
	for _, good := range []string{"00-bedrock", "bedrock-20261221", "10-server", "a.b_c-1"} {
		if !isValidChrootTarget(good) {
			t.Errorf("expected valid chroot target %q", good)
		}
	}
	for _, bad := range []string{"", ".", "..", "a..b", "-bad", "a/b", "a b", "a;id", strings.Repeat("x", 129)} {
		if isValidChrootTarget(bad) {
			t.Errorf("expected invalid chroot target %q", bad)
		}
	}
}

func TestSanitizeTermAndClampSize(t *testing.T) {
	if got := sanitizeTerm("xterm-256color"); got != "xterm-256color" {
		t.Fatalf("got %q", got)
	}
	if got := sanitizeTerm("foot+extra"); got != "foot+extra" {
		t.Fatalf("got %q", got)
	}
	if got := sanitizeTerm("xterm;id"); got != defaultShellTerm {
		t.Fatalf("expected fallback for injection, got %q", got)
	}
	if got := sanitizeTerm(""); got != defaultShellTerm {
		t.Fatalf("expected fallback for empty term, got %q", got)
	}
	if r, c := clampTermSize(0, -5); r != 24 || c != 80 {
		t.Fatalf("clampTermSize(0,-5) = %d,%d", r, c)
	}
	if r, c := clampTermSize(999, 999); r != maxTermSize || c != maxTermSize {
		t.Fatalf("clampTermSize(999,999) = %d,%d", r, c)
	}
}

func TestParseChrootsSentinelAndCache(t *testing.T) {
	entries, ok := parseChrootsSentinel("__MATRIXOS_CHROOTS=bedrock-20261221:done,server-20261221:partial,../evil:done,ok-no-status:weird")
	if !ok {
		t.Fatal("expected sentinel match")
	}
	want := []ChrootEntry{
		{Name: "bedrock-20261221", Status: "done"},
		{Name: "server-20261221", Status: "partial"},
		{Name: "ok-no-status", Status: ""},
	}
	if !reflect.DeepEqual(entries, want) {
		t.Fatalf("got %+v, want %+v", entries, want)
	}
	if empty, ok := parseChrootsSentinel("__MATRIXOS_CHROOTS="); !ok || len(empty) != 0 {
		t.Fatalf("empty sentinel failed: ok=%t entries=%v", ok, empty)
	}
	if _, ok := parseChrootsSentinel("regular line"); ok {
		t.Fatal("unexpected match for regular line")
	}

	cacheDir := t.TempDir()
	if err := SaveChrootsCache(cacheDir, entries); err != nil {
		t.Fatalf("SaveChrootsCache failed: %v", err)
	}
	info, err := os.Stat(filepath.Join(cacheDir, "chroots.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("chroots.json mode = %o, want 0600", info.Mode().Perm())
	}
	got := LoadChrootsCache(cacheDir)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LoadChrootsCache = %+v, want %+v", got, want)
	}

	imgEntries, ok := parseStage0ImagesSentinel("__MATRIXOS_STAGE0_IMAGES=a-20261221.img.xz:1234,a-20261221.img.xz:999,../bad:10,neg.img:-5,b.qcow2:0")
	if !ok {
		t.Fatal("expected stage0 images sentinel match")
	}
	wantImgs := []Stage0ImageEntry{
		{Name: "a-20261221.img.xz", Size: 1234},
		{Name: "b.qcow2", Size: 0},
	}
	if !reflect.DeepEqual(imgEntries, wantImgs) {
		t.Fatalf("parseStage0ImagesSentinel = %+v, want %+v", imgEntries, wantImgs)
	}
	if empty, ok := parseStage0ImagesSentinel("__MATRIXOS_STAGE0_IMAGES="); !ok || len(empty) != 0 {
		t.Fatalf("empty images sentinel failed: ok=%t entries=%v", ok, empty)
	}
	if err := SaveStage0ImagesCache(cacheDir, imgEntries); err != nil {
		t.Fatalf("SaveStage0ImagesCache failed: %v", err)
	}
	imgInfo, err := os.Stat(filepath.Join(cacheDir, "stage0-images.json"))
	if err != nil {
		t.Fatal(err)
	}
	if imgInfo.Mode().Perm() != 0o600 {
		t.Fatalf("stage0-images.json mode = %o, want 0600", imgInfo.Mode().Perm())
	}
	if gotImgs := LoadStage0ImagesCache(cacheDir); !reflect.DeepEqual(gotImgs, wantImgs) {
		t.Fatalf("LoadStage0ImagesCache = %+v, want %+v", gotImgs, wantImgs)
	}
}

func TestBuildTerminalCommand(t *testing.T) {
	cmd := []string{"/app/builder", "--attach", "--chroot=00-bedrock"}
	cases := []struct {
		bin  string
		want []string
	}{
		{"/usr/bin/xdg-terminal-exec", append([]string{"/usr/bin/xdg-terminal-exec"}, cmd...)},
		{"/usr/bin/wezterm", append([]string{"/usr/bin/wezterm", "start", "--"}, cmd...)},
		{"/usr/bin/kgx", append([]string{"/usr/bin/kgx", "--"}, cmd...)},
		{"/usr/bin/cosmic-term", append([]string{"/usr/bin/cosmic-term", "--"}, cmd...)},
		{"/usr/bin/foot", append([]string{"/usr/bin/foot", "--"}, cmd...)},
		{"/usr/bin/xfce4-terminal", append([]string{"/usr/bin/xfce4-terminal", "-x"}, cmd...)},
		{"/usr/bin/mate-terminal", append([]string{"/usr/bin/mate-terminal", "-x"}, cmd...)},
		{"/usr/bin/xterm", append([]string{"/usr/bin/xterm", "-e"}, cmd...)},
	}
	for _, tc := range cases {
		if got := BuildTerminalCommand(tc.bin, cmd); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("BuildTerminalCommand(%q) = %v, want %v", tc.bin, got, tc.want)
		}
	}
}

func TestAcquireWorkspaceLockAndRunDirPerms(t *testing.T) {
	cacheDir := t.TempDir()
	lock1, err := acquireWorkspaceLock(cacheDir)
	if err != nil {
		t.Fatalf("first acquireWorkspaceLock failed: %v", err)
	}
	defer lock1.Close()

	runInfo, err := os.Stat(filepath.Join(cacheDir, "run"))
	if err != nil {
		t.Fatal(err)
	}
	if runInfo.Mode().Perm() != 0o700 {
		t.Fatalf("run dir mode = %o, want 0700", runInfo.Mode().Perm())
	}

	if lock2, err := acquireWorkspaceLock(cacheDir); err == nil {
		_ = lock2.Close()
		t.Fatal("expected second acquireWorkspaceLock to fail while held")
	}
	_ = lock1.Close()

	lock3, err := acquireWorkspaceLock(cacheDir)
	if err != nil {
		t.Fatalf("expected acquireWorkspaceLock after close to succeed: %v", err)
	}
	_ = lock3.Close()
}

func TestStreamAttachOutputStripsSplitSentinel(t *testing.T) {
	nonce, err := generateShellNonce()
	if err != nil || len(nonce) != 32 {
		t.Fatalf("unexpected nonce %q err=%v", nonce, err)
	}
	sentinel := stage0ShellEOFPrefix + nonce + "__"

	// Short interactive prompt must flush immediately (0-byte latency).
	prPrompt, pwPrompt := io.Pipe()
	readDone := make(chan string, 1)
	go func() {
		var out bytes.Buffer
		_ = streamAttachOutput(prPrompt, &out, sentinel)
		readDone <- out.String()
	}()
	// Write a prompt with no sentinel prefix; closing right after verifies exact flush.
	_, _ = pwPrompt.Write([]byte("chroot # "))
	_ = pwPrompt.Close()
	if got := <-readDone; got != "chroot # " {
		t.Fatalf("prompt = %q, want %q", got, "chroot # ")
	}
	if k := longestSentinelPrefixLen([]byte("chroot # "), []byte(sentinel)); k != 0 {
		t.Fatalf("expected 0 held bytes for prompt, got %d", k)
	}
	if k := longestSentinelPrefixLen([]byte("abc__MAT"), []byte(sentinel)); k != 5 {
		t.Fatalf("expected 5 held bytes for partial sentinel, got %d", k)
	}

	// Literal static text from repo files must NOT terminate stream.
	full := "echo __MATRIXOS_SHELL_EOF__\r\nhello world\r\n" + sentinel + "\r\ntrailing"
	split := len("echo __MATRIXOS_SHELL_EOF__\r\nhello world\r\n") + 5
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write([]byte(full[:split]))
		_, _ = pw.Write([]byte(full[split:]))
		_ = pw.Close()
	}()
	var out bytes.Buffer
	if err := streamAttachOutput(pr, &out, sentinel); err != nil {
		t.Fatalf("streamAttachOutput failed: %v", err)
	}
	want := "echo __MATRIXOS_SHELL_EOF__\r\nhello world\r\n"
	if out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}

func TestRunAttachStage0ShellHandshake(t *testing.T) {
	cacheDir := t.TempDir()
	runDir, err := stage0RunDir(cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	sockPath := filepath.Join(runDir, "stage0-shell.sock")
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	gotLine := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		line, err := bufio.NewReader(conn).ReadString('\n')
		if err != nil {
			return
		}
		gotLine <- strings.TrimRight(line, "\r\n")
		fields := strings.Split(strings.TrimRight(line, "\r\n"), " ")
		if len(fields) == 6 {
			_, _ = io.WriteString(conn, "shell-ready\r\n"+stage0ShellEOFPrefix+fields[5]+"__\r\n")
		}
	}()

	if err := RunAttachStage0Shell(context.Background(), cacheDir); err != nil {
		t.Fatalf("RunAttachStage0Shell failed: %v", err)
	}
	line := <-gotLine
	fields := strings.Split(line, " ")
	if len(fields) != 6 || fields[0] != "SHELL" || fields[1] != "-" || len(fields[5]) != 32 {
		t.Fatalf("unexpected SHELL handshake: %q", line)
	}
}

func TestParseAndCacheWorkspaceSpace(t *testing.T) {
	sp, ok := parseWorkspaceSpaceSentinel("  __MATRIXOS_WORKSPACE_SPACE=322122547200:280000000000\r")
	if !ok || sp.TotalBytes != 322122547200 || sp.FreeBytes != 280000000000 {
		t.Fatalf("got (%+v, %v), want valid space", sp, ok)
	}
	for _, bad := range []string{
		"__MATRIXOS_WORKSPACE_SPACE=",
		"__MATRIXOS_WORKSPACE_SPACE=100",
		"__MATRIXOS_WORKSPACE_SPACE=0:0",
		"__MATRIXOS_WORKSPACE_SPACE=100:101",
		"__MATRIXOS_WORKSPACE_SPACE=100:-1",
		"__MATRIXOS_WORKSPACE_SPACE=a:b",
		"normal line",
	} {
		if _, ok := parseWorkspaceSpaceSentinel(bad); ok {
			t.Errorf("expected parse failure for %q", bad)
		}
	}

	dir := t.TempDir()
	if err := SaveWorkspaceSpaceCache(dir, sp); err != nil {
		t.Fatalf("SaveWorkspaceSpaceCache: %v", err)
	}
	info, err := os.Stat(filepath.Join(dir, workspaceSpaceCacheFile))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("cache file mode = %o, want 0600", info.Mode().Perm())
	}
	loaded, ok := LoadWorkspaceSpaceCache(dir)
	if !ok || loaded != sp {
		t.Fatalf("LoadWorkspaceSpaceCache = (%+v, %v), want %+v", loaded, ok, sp)
	}
	if err := SaveWorkspaceSpaceCache(dir, WorkspaceSpace{TotalBytes: 10, FreeBytes: 20}); err == nil {
		t.Fatal("expected error for invalid free > total")
	}
}
