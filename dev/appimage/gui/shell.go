package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	stage0ChrootsPrefix     = "__MATRIXOS_CHROOTS="
	stage0ImagesPrefix      = "__MATRIXOS_STAGE0_IMAGES="
	stage0SpacePrefix       = "__MATRIXOS_WORKSPACE_SPACE="
	stage0ShellEOFPrefix    = "__MATRIXOS_SHELL_EOF_"
	workspaceSpaceCacheFile = "workspace-space.json"
	jsonCacheTempPrefix     = ".cache-"
	jsonCacheTempSuffix     = ".json"
	defaultShellTerm        = "xterm-256color"
	maxChrootTargetLen      = 128
	maxTermSize             = 500
)

var (
	chrootTargetRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	shellTermRe    = regexp.MustCompile(`^[a-zA-Z0-9._+-]+$`)
	terminalOrder  = []string{
		"xdg-terminal-exec",
		"cosmic-term",
		"kgx",
		"gnome-terminal",
		"konsole",
		"alacritty",
		"kitty",
		"wezterm",
		"foot",
		"xfce4-terminal",
		"mate-terminal",
		"terminator",
		"xterm",
	}
)

// ChrootEntry describes a seeded chroot discovered inside workspace.img.
type ChrootEntry struct {
	Name   string `json:"name"`
	Status string `json:"status"` // "done", "partial", or ""
}

// Stage0ImageEntry describes a staged image artifact discovered inside workspace.img.
type Stage0ImageEntry struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// WorkspaceSpace holds the last reported btrfs total and available bytes inside workspace.img,
// optionally paired with the host allocated byte count at snapshot time for live delta estimates.
type WorkspaceSpace struct {
	TotalBytes         int64 `json:"totalBytes"`
	FreeBytes          int64 `json:"freeBytes"`
	HostAllocatedBytes int64 `json:"hostAllocatedBytes,omitempty"`
	HasHostAllocated   bool  `json:"hasHostAllocated,omitempty"`
}

var errWorkspaceNotFound = errors.New("no workspace.img found; run a build first")

func (s WorkspaceSpace) valid() bool {
	return s.TotalBytes > 0 && s.FreeBytes >= 0 && s.FreeBytes <= s.TotalBytes &&
		s.HostAllocatedBytes >= 0 && (s.HasHostAllocated || s.HostAllocatedBytes == 0)
}

func isValidChrootTarget(target string) bool {
	if target == "" || len(target) > maxChrootTargetLen || strings.Contains(target, "..") {
		return false
	}
	return chrootTargetRe.MatchString(target)
}

func sanitizeTerm(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed != "" && len(trimmed) <= 64 && shellTermRe.MatchString(trimmed) {
		return trimmed
	}
	return defaultShellTerm
}

func clampTermSize(rows, cols int) (int, int) {
	if rows <= 0 {
		rows = 24
	} else if rows > maxTermSize {
		rows = maxTermSize
	}
	if cols <= 0 {
		cols = 80
	} else if cols > maxTermSize {
		cols = maxTermSize
	}
	return rows, cols
}

func getHostTermSize(fd int) (int, int) {
	ws, err := unix.IoctlGetWinsize(fd, unix.TIOCGWINSZ)
	if err != nil || ws == nil {
		return clampTermSize(0, 0)
	}
	return clampTermSize(int(ws.Row), int(ws.Col))
}

// enterRawTTY puts fd into raw mode (cfmakeraw equivalent) and returns an
// idempotent restore function. Non-TTY fds return a no-op restore and false.
func enterRawTTY(fd int) (restore func(), isTTY bool) {
	orig, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if err != nil || orig == nil {
		return func() {}, false
	}
	raw := *orig
	raw.Iflag &^= unix.IGNBRK | unix.BRKINT | unix.PARMRK | unix.ISTRIP | unix.INLCR | unix.IGNCR | unix.ICRNL | unix.IXON
	raw.Oflag &^= unix.OPOST
	raw.Lflag &^= unix.ECHO | unix.ECHONL | unix.ICANON | unix.ISIG | unix.IEXTEN
	raw.Cflag &^= unix.CSIZE | unix.PARENB
	raw.Cflag |= unix.CS8
	raw.Cc[unix.VMIN] = 1
	raw.Cc[unix.VTIME] = 0
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, &raw); err != nil {
		return func() {}, false
	}
	var once sync.Once
	saved := *orig
	return func() {
		once.Do(func() {
			_ = unix.IoctlSetTermios(fd, unix.TCSETS, &saved)
		})
	}, true
}

func stage0RunDir(cacheDir string) (string, error) {
	if strings.TrimSpace(cacheDir) == "" {
		return "", errors.New("cacheDir cannot be empty")
	}
	cleanCache, _, err := validateSafeHostDir(cacheDir)
	if err != nil {
		return "", err
	}
	runDir := filepath.Join(cleanCache, "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		return "", fmt.Errorf("failed to create runtime dir %s: %w", runDir, err)
	}
	info, err := os.Lstat(runDir)
	if err != nil {
		return "", fmt.Errorf("cannot stat runtime dir %s: %w", runDir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("refusing non-directory runtime path: %s", runDir)
	}
	if err := os.Chmod(runDir, 0o700); err != nil {
		return "", fmt.Errorf("failed to secure runtime dir %s: %w", runDir, err)
	}
	return runDir, nil
}

func acquireWorkspaceLock(cacheDir string) (*os.File, error) {
	runDir, err := stage0RunDir(cacheDir)
	if err != nil {
		return nil, err
	}
	lockPath := filepath.Join(runDir, "workspace.lock")
	if info, err := os.Lstat(lockPath); err == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing non-regular lock file: %s", lockPath)
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("failed to open workspace lock %s: %w", lockPath, err)
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return nil, errors.New("workspace.img is currently in use by another Stage 0 session (close any open shell or build first)")
		}
		return nil, fmt.Errorf("failed to lock workspace: %w", err)
	}
	return f, nil
}

func parseChrootsSentinel(line string) ([]ChrootEntry, bool) {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, stage0ChrootsPrefix) {
		return nil, false
	}
	payload := strings.TrimPrefix(trimmed, stage0ChrootsPrefix)
	if payload == "" {
		return []ChrootEntry{}, true
	}
	var entries []ChrootEntry
	for _, item := range strings.Split(payload, ",") {
		name, status, _ := strings.Cut(item, ":")
		if !isValidChrootTarget(name) {
			continue
		}
		if status != "done" && status != "partial" {
			status = ""
		}
		entries = append(entries, ChrootEntry{Name: name, Status: status})
	}
	return entries, true
}

func parseStage0ImagesSentinel(line string) ([]Stage0ImageEntry, bool) {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, stage0ImagesPrefix) {
		return nil, false
	}
	payload := strings.TrimPrefix(trimmed, stage0ImagesPrefix)
	if payload == "" {
		return []Stage0ImageEntry{}, true
	}
	seen := make(map[string]bool)
	var entries []Stage0ImageEntry
	for _, item := range strings.Split(payload, ",") {
		name, sizeStr, hasColon := strings.Cut(item, ":")
		if !hasColon || !isValidChrootTarget(name) || seen[name] {
			continue
		}
		sz, err := strconv.ParseInt(sizeStr, 10, 64)
		if err != nil || sz < 0 {
			continue
		}
		seen[name] = true
		entries = append(entries, Stage0ImageEntry{Name: name, Size: sz})
	}
	return entries, true
}

func parseWorkspaceSpaceSentinel(line string) (WorkspaceSpace, bool) {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, stage0SpacePrefix) {
		return WorkspaceSpace{}, false
	}
	payload := strings.TrimPrefix(trimmed, stage0SpacePrefix)
	totalStr, freeStr, hasColon := strings.Cut(payload, ":")
	if !hasColon {
		return WorkspaceSpace{}, false
	}
	total, err1 := strconv.ParseInt(totalStr, 10, 64)
	free, err2 := strconv.ParseInt(freeStr, 10, 64)
	space := WorkspaceSpace{TotalBytes: total, FreeBytes: free}
	if err1 != nil || err2 != nil || !space.valid() {
		return WorkspaceSpace{}, false
	}
	return space, true
}

func removeCacheFile(cacheDir, fileName string) {
	cleanCache, exists, err := validateSafeHostDir(cacheDir)
	if err != nil || !exists {
		return
	}
	p := filepath.Join(cleanCache, fileName)
	if info, err := os.Lstat(p); err == nil && info.Mode().IsRegular() {
		_ = os.Remove(p)
	}
}

func readRegularCacheFile(cacheDir, fileName string) ([]byte, bool, error) {
	cleanCache, exists, err := validateSafeHostDir(cacheDir)
	if err != nil {
		return nil, false, err
	}
	if !exists {
		return nil, false, nil
	}
	p := filepath.Join(cleanCache, fileName)
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("failed to read %s: %w", fileName, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, false, fmt.Errorf("refusing non-regular cache path: %s", p)
	}
	data, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return nil, false, err
	}
	return data, true, nil
}

func readCacheFile(cacheDir, fileName string) ([]byte, bool) {
	data, ok, err := readRegularCacheFile(cacheDir, fileName)
	if err != nil || !ok {
		return nil, false
	}
	return data, true
}

func writeJSONCacheFile(cacheDir, fileName string, v any) error {
	cleanCache, exists, err := validateSafeHostDir(cacheDir)
	if err != nil {
		return err
	}
	if !exists {
		if err := os.MkdirAll(cleanCache, 0o755); err != nil {
			return err
		}
	}
	dst := filepath.Join(cleanCache, fileName)
	if info, err := os.Lstat(dst); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("refusing non-regular cache path: %s", dst)
	}
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(cleanCache, jsonCacheTempPrefix+"*"+jsonCacheTempSuffix)
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// LoadChrootsCache reads cached workspace chroot names from <cacheDir>/chroots.json.
func LoadChrootsCache(cacheDir string) []ChrootEntry {
	data, ok := readCacheFile(cacheDir, "chroots.json")
	if !ok {
		return nil
	}
	var entries []ChrootEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil
	}
	out := make([]ChrootEntry, 0, len(entries))
	for _, e := range entries {
		if isValidChrootTarget(e.Name) {
			if e.Status != "done" && e.Status != "partial" {
				e.Status = ""
			}
			out = append(out, e)
		}
	}
	return out
}

// SaveChrootsCache atomically writes <cacheDir>/chroots.json with mode 0600.
func SaveChrootsCache(cacheDir string, entries []ChrootEntry) error {
	if entries == nil {
		entries = []ChrootEntry{}
	}
	return writeJSONCacheFile(cacheDir, "chroots.json", entries)
}

// LoadStage0ImagesCache reads cached workspace staged images from <cacheDir>/stage0-images.json.
func LoadStage0ImagesCache(cacheDir string) []Stage0ImageEntry {
	data, ok := readCacheFile(cacheDir, "stage0-images.json")
	if !ok {
		return nil
	}
	var entries []Stage0ImageEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil
	}
	out := make([]Stage0ImageEntry, 0, len(entries))
	for _, e := range entries {
		if isValidChrootTarget(e.Name) && e.Size >= 0 {
			out = append(out, e)
		}
	}
	return out
}

// SaveStage0ImagesCache atomically writes <cacheDir>/stage0-images.json with mode 0600.
func SaveStage0ImagesCache(cacheDir string, entries []Stage0ImageEntry) error {
	if entries == nil {
		entries = []Stage0ImageEntry{}
	}
	return writeJSONCacheFile(cacheDir, "stage0-images.json", entries)
}

// LoadWorkspaceSpaceCache reads the last reported btrfs workspace space from <cacheDir>/workspace-space.json.
func LoadWorkspaceSpaceCache(cacheDir string) (WorkspaceSpace, bool) {
	data, ok := readCacheFile(cacheDir, workspaceSpaceCacheFile)
	if !ok {
		return WorkspaceSpace{}, false
	}
	var space WorkspaceSpace
	if err := json.Unmarshal(data, &space); err != nil {
		return WorkspaceSpace{}, false
	}
	if !space.valid() {
		return WorkspaceSpace{}, false
	}
	return space, true
}

// SaveWorkspaceSpaceCache atomically writes <cacheDir>/workspace-space.json with mode 0600.
func SaveWorkspaceSpaceCache(cacheDir string, space WorkspaceSpace) error {
	if !space.valid() {
		return fmt.Errorf("invalid workspace space %+v", space)
	}
	return writeJSONCacheFile(cacheDir, workspaceSpaceCacheFile, space)
}

func clearWorkspaceMetadataCaches(cacheDir string) {
	for _, cacheFile := range []string{"chroots.json", "stage0-images.json", workspaceSpaceCacheFile} {
		removeCacheFile(cacheDir, cacheFile)
	}
}

func statRegularWorkspace(cleanCache string) (string, os.FileInfo, error) {
	wsPath := filepath.Join(cleanCache, "workspace.img")
	info, err := os.Lstat(wsPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil, errWorkspaceNotFound
		}
		return "", nil, fmt.Errorf("cannot stat workspace disk: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", nil, fmt.Errorf("refusing non-regular workspace path: %s", wsPath)
	}
	return wsPath, info, nil
}

func workspaceAllocatedBytes(cacheDir string) (int64, bool) {
	cleanCache, exists, err := validateSafeHostDir(cacheDir)
	if err != nil || !exists {
		return 0, false
	}
	_, info, err := statRegularWorkspace(cleanCache)
	if err != nil {
		return 0, false
	}
	return fileAllocatedBytes(info), true
}

func saveWorkspaceSpaceSnapshot(cacheDir string, space WorkspaceSpace) error {
	if alloc, ok := workspaceAllocatedBytes(cacheDir); ok {
		space.HostAllocatedBytes = alloc
		space.HasHostAllocated = true
	} else {
		space.HostAllocatedBytes = 0
		space.HasHostAllocated = false
	}
	return SaveWorkspaceSpaceCache(cacheDir, space)
}

func stampLegacyWorkspaceSpaceAllocated(cacheDir string) {
	space, ok := LoadWorkspaceSpaceCache(cacheDir)
	if !ok || space.HasHostAllocated {
		return
	}
	_ = saveWorkspaceSpaceSnapshot(cacheDir, space)
}

func resolveSelfExecutable() (string, error) {
	if appImage := strings.TrimSpace(os.Getenv("APPIMAGE")); appImage != "" {
		if info, err := os.Stat(appImage); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return appImage, nil
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("cannot locate builder executable: %w", err)
	}
	return exe, nil
}

// BuildTerminalCommand constructs an argv slice launching cmdArgs inside termBin
// without shell interpolation.
func BuildTerminalCommand(termBin string, cmdArgs []string) []string {
	base := filepath.Base(termBin)
	out := []string{termBin}
	switch base {
	case "xdg-terminal-exec":
		return append(out, cmdArgs...)
	case "wezterm":
		out = append(out, "start", "--")
		return append(out, cmdArgs...)
	case "gnome-terminal", "kgx", "cosmic-term", "kitty", "foot":
		out = append(out, "--")
		return append(out, cmdArgs...)
	case "xfce4-terminal", "mate-terminal", "terminator":
		out = append(out, "-x")
		return append(out, cmdArgs...)
	default:
		out = append(out, "-e")
		return append(out, cmdArgs...)
	}
}

func findTerminalBinary() (string, error) {
	if envTerm := strings.TrimSpace(os.Getenv("TERMINAL")); envTerm != "" {
		if p, err := exec.LookPath(envTerm); err == nil {
			return p, nil
		}
	}
	for _, name := range terminalOrder {
		if p, err := exec.LookPath(name); err == nil {
			return p, nil
		}
	}
	return "", errors.New("no terminal emulator found (set $TERMINAL or install kgx, foot, gnome-terminal, konsole, cosmic-term, alacritty, kitty, wezterm, or xterm)")
}

// LaunchTerminal starts a host terminal emulator executing cmdArgs directly.
func LaunchTerminal(cmdArgs []string) error {
	if len(cmdArgs) == 0 {
		return errors.New("missing terminal command")
	}
	termBin, err := findTerminalBinary()
	if err != nil {
		return err
	}
	argv := BuildTerminalCommand(termBin, cmdArgs)
	cmd := exec.Command(argv[0], argv[1:]...)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("failed to launch terminal %s: %w", filepath.Base(termBin), err)
	}
	go func() {
		_ = cmd.Wait()
	}()
	return nil
}

func ensureExistingWorkspace(cacheDir string) (string, error) {
	cleanCache, exists, err := validateSafeHostDir(cacheDir)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", errWorkspaceNotFound
	}
	wsPath, _, err := statRegularWorkspace(cleanCache)
	return wsPath, err
}

func (r *Stage0Runner) runInteractiveStage0(ctx context.Context, action string, cfg BuilderConfig) error {
	rows, cols := getHostTermSize(int(os.Stdin.Fd()))
	cfg.EnterTerm = sanitizeTerm(os.Getenv("TERM"))
	cfg.EnterRows = rows
	cfg.EnterCols = cols

	prep, err := r.prepareStage0Run(action, cfg, time.Now())
	if err != nil {
		return err
	}
	defer prep.close()

	restore, _ := enterRawTTY(int(os.Stdin.Fd()))
	defer restore()

	cmd := exec.CommandContext(ctx, r.assets.QemuBin, prep.qemuArgs...)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		label := "Stage 0 shell"
		if action == "enter" {
			label = "chroot"
		}
		return fmt.Errorf("interactive %s session exited with error: %w", label, err)
	}
	return nil
}

// RunInteractiveEnter boots Stage 0 interactively and runs `vector dev enter <target>`.
func (r *Stage0Runner) RunInteractiveEnter(ctx context.Context, cfg BuilderConfig, target string) error {
	if !isValidChrootTarget(target) {
		return fmt.Errorf("invalid chroot target %q", target)
	}
	if _, err := ensureExistingWorkspace(cfg.CacheDir); err != nil {
		return err
	}
	cfg.EnterTarget = target
	return r.runInteractiveStage0(ctx, "enter", cfg)
}

// RunInteractiveStage0Shell boots Stage 0 interactively into a login bash shell
// for manual operations.
func (r *Stage0Runner) RunInteractiveStage0Shell(ctx context.Context, cfg BuilderConfig) error {
	cfg.EnterTarget = ""
	return r.runInteractiveStage0(ctx, "shell", cfg)
}

func generateShellNonce() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// longestSentinelPrefixLen returns the length of the longest trailing suffix of
// data that matches a proper prefix of sentinel (0 when none matches).
func longestSentinelPrefixLen(data, sentinel []byte) int {
	maxLen := len(sentinel) - 1
	if maxLen > len(data) {
		maxLen = len(data)
	}
	for k := maxLen; k > 0; k-- {
		if bytes.Equal(data[len(data)-k:], sentinel[:k]) {
			return k
		}
	}
	return 0
}

func streamAttachOutput(r io.Reader, w io.Writer, sentinelStr string) error {
	sentinel := []byte(sentinelStr)
	buf := make([]byte, 4096)
	var pending []byte
	for {
		n, err := r.Read(buf)
		if n > 0 {
			pending = append(pending, buf[:n]...)
			if idx := bytes.Index(pending, sentinel); idx >= 0 {
				prefix := bytes.TrimSuffix(pending[:idx], []byte("\r\n"))
				prefix = bytes.TrimSuffix(prefix, []byte("\n"))
				if len(prefix) > 0 {
					_, _ = w.Write(prefix)
				}
				return nil
			}
			keep := longestSentinelPrefixLen(pending, sentinel)
			if flush := len(pending) - keep; flush > 0 {
				_, _ = w.Write(pending[:flush])
				pending = append(pending[:0], pending[flush:]...)
			}
		}
		if err != nil {
			if len(pending) > 0 {
				_, _ = w.Write(pending)
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func runAttachSession(ctx context.Context, cacheDir, cmd, target string) error {
	cleanCache, exists, err := validateSafeHostDir(cacheDir)
	if err != nil {
		return err
	}
	if !exists {
		return errors.New("no active Stage 0 build socket found")
	}
	sockPath := filepath.Join(cleanCache, "run", "stage0-shell.sock")
	info, err := os.Lstat(sockPath)
	if err != nil || info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("no active Stage 0 build shell socket at %s", sockPath)
	}

	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", sockPath)
	if err != nil {
		return fmt.Errorf("failed to connect to active Stage 0 build: %w", err)
	}
	defer conn.Close()

	nonce, err := generateShellNonce()
	if err != nil {
		return fmt.Errorf("failed to generate shell nonce: %w", err)
	}
	sentinel := stage0ShellEOFPrefix + nonce + "__"

	term := sanitizeTerm(os.Getenv("TERM"))
	rows, cols := getHostTermSize(int(os.Stdin.Fd()))
	handshake := fmt.Sprintf("%s %s %s %d %d %s\n", cmd, target, term, rows, cols, nonce)
	if _, err := io.WriteString(conn, handshake); err != nil {
		return fmt.Errorf("failed to send shell handshake: %w", err)
	}

	restore, _ := enterRawTTY(int(os.Stdin.Fd()))
	defer restore()

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()
	go func() {
		_, _ = io.Copy(conn, os.Stdin)
	}()

	return streamAttachOutput(conn, os.Stdout, sentinel)
}

// RunAttach connects the host terminal to the running Stage 0 VM's live shell
// socket and enters target via `vector dev enter --skiplock`.
func RunAttach(ctx context.Context, cacheDir, target string) error {
	if !isValidChrootTarget(target) {
		return fmt.Errorf("invalid chroot target %q", target)
	}
	return runAttachSession(ctx, cacheDir, "ENTER", target)
}

// RunAttachStage0Shell connects the host terminal to the running Stage 0 VM's
// live shell socket and opens a login bash shell for manual operations.
func RunAttachStage0Shell(ctx context.Context, cacheDir string) error {
	return runAttachSession(ctx, cacheDir, "SHELL", "-")
}
