package commands

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"matrixos/vector/lib/config"
	"matrixos/vector/lib/filesystems"
	"matrixos/vector/lib/worker"
)

var goArchToQemu = map[string]string{
	"amd64": "x86_64",
	"arm64": "aarch64",
}

func qemuSystemBinary() string {
	arch, ok := goArchToQemu[runtime.GOARCH]
	if !ok {
		arch = runtime.GOARCH
	}
	return "qemu-system-" + arch
}

const (
	rootPassword       = "matrix"
	vmLoginStepTimeout = 30 * time.Second
	vmMaxBufferedOut   = 1 << 20 // 1 MiB rolling buffer cap
	maxSmbiosCredBytes = 64000   // well below the 64 KiB SMBIOS structure limit
)

type VMDriver struct {
	ctx      context.Context
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	stdout   io.ReadCloser
	reader   *bufio.Reader
	display  io.Writer // where to echo VM output (nil = discard)
	pumpOnce sync.Once
	waitOnce sync.Once
	waitErr  error
	mu       sync.Mutex
	outBuf   string
	eof      bool
	eofErr   error
	notify   chan struct{}
	pumpDone chan struct{}
}

func NewVMDriver(ctx context.Context, args []string) (*VMDriver, error) {
	cmd := exec.CommandContext(ctx, qemuSystemBinary(), args...)
	cmd.Stderr = os.Stderr

	cmd.Cancel = func() error {
		// Do not send SIGKILL immediately when canceling ctx.
		return cmd.Process.Signal(os.Interrupt)
	}
	// Wait 30s before sending SIGKILL.
	cmd.WaitDelay = 30 * time.Second

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}

	return &VMDriver{
		ctx:     ctx,
		cmd:     cmd,
		stdin:   stdin,
		stdout:  stdout,
		reader:  bufio.NewReader(stdout),
		display: os.Stdout,
	}, nil
}

// Start starts the VM process and immediately begins draining stdout.
func (vm *VMDriver) Start() error {
	if err := vm.cmd.Start(); err != nil {
		return err
	}
	vm.ensurePump()
	return nil
}

// ensurePump starts a single background goroutine that drains vm.reader
// continuously without blocking on Expect callers, avoiding both concurrent
// bufio.Reader access and pipe stalls after Expect returns.
func (vm *VMDriver) ensurePump() {
	vm.pumpOnce.Do(func() {
		vm.notify = make(chan struct{}, 1)
		pumpDone := make(chan struct{})
		vm.mu.Lock()
		vm.pumpDone = pumpDone
		vm.mu.Unlock()
		go func() {
			defer close(pumpDone)
			buf := make([]byte, 1024)
			for {
				n, err := vm.reader.Read(buf)
				if n > 0 {
					chunk := string(buf[:n])
					if vm.display != nil {
						fmt.Fprint(vm.display, chunk)
					}
					vm.mu.Lock()
					vm.outBuf += chunk
					if len(vm.outBuf) > vmMaxBufferedOut {
						vm.outBuf = vm.outBuf[len(vm.outBuf)-vmMaxBufferedOut:]
					}
					vm.mu.Unlock()
					select {
					case vm.notify <- struct{}{}:
					default:
					}
				}
				if err != nil {
					vm.mu.Lock()
					vm.eof = true
					vm.eofErr = err
					vm.mu.Unlock()
					select {
					case vm.notify <- struct{}{}:
					default:
					}
					return
				}
			}
		}()
	})
}

const (
	testResultPrefix  = "TEST_RESULT:"
	loginPromptSuffix = " login:"
)

func isHostnameChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') || b == '-' || b == '_' || b == '.'
}

func isAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func isValidLoginHostname(host string) bool {
	if len(host) == 0 || len(host) > 64 || !isAlnum(host[0]) || !isAlnum(host[len(host)-1]) {
		return false
	}
	for i := 1; i < len(host)-1; i++ {
		if !isHostnameChar(host[i]) {
			return false
		}
	}
	return true
}

// matchLoginPrompt matches a start-of-line "<hostname> login:" prompt (tolerating
// ANSI escape sequences via worker.StripANSI) so custom hostnames work without
// matching mid-line log noise.
func matchLoginPrompt(buf string) (end int, ok bool) {
	lineStart := 0
	for lineStart < len(buf) {
		lineEnd := lineStart
		for lineEnd < len(buf) && buf[lineEnd] != '\n' && buf[lineEnd] != '\r' {
			lineEnd++
		}
		clean := worker.StripANSI(buf[lineStart:lineEnd])
		if idx := strings.Index(clean, loginPromptSuffix); idx > 0 && isValidLoginHostname(clean[:idx]) {
			after := clean[idx+len(loginPromptSuffix):]
			if after == "" || after == " " {
				return lineEnd, true
			}
		}
		lineStart = lineEnd + 1
	}
	return 0, false
}

// ExpectLoginPrompt waits until the VM prints a start-of-line "<hostname> login:" prompt.
func (vm *VMDriver) ExpectLoginPrompt(timeout time.Duration) error {
	return vm.expectMatch("<hostname> login:", timeout, func(buf string, _ bool) (int, bool) {
		return matchLoginPrompt(buf)
	})
}

// matchTestResult finds a completed TEST_RESULT:<code> line in buf.
// It requires the marker to start a line (after \r, \n, or at offset 0),
// skips malformed or overflowing occurrences (such as echoed shell commands
// or oversized numbers), and requires a line break (or clean EOF) after the
// digits so multi-digit codes split across reads are never truncated.
func matchTestResult(buf string, eof bool) (code int, end int, ok bool) {
	offset := 0
	for {
		rel := strings.Index(buf[offset:], testResultPrefix)
		if rel < 0 {
			return 0, 0, false
		}
		start := offset + rel
		digitsStart := start + len(testResultPrefix)
		offset = digitsStart

		// Require start-of-line so mid-line log output cannot spoof a result.
		if start > 0 && buf[start-1] != '\n' && buf[start-1] != '\r' {
			continue
		}

		i := digitsStart
		for i < len(buf) && buf[i] >= '0' && buf[i] <= '9' {
			i++
		}
		if i == digitsStart {
			continue
		}

		var matchEnd int
		switch {
		case i < len(buf) && buf[i] == '\r':
			matchEnd = i + 1
			if matchEnd < len(buf) && buf[matchEnd] == '\n' {
				matchEnd++
			}
		case i < len(buf) && buf[i] == '\n':
			matchEnd = i + 1
		case i == len(buf) && eof:
			matchEnd = i
		default:
			continue
		}

		n, err := strconv.Atoi(buf[digitsStart:i])
		if err != nil {
			continue
		}
		return n, matchEnd, true
	}
}

// expectMatch waits until match(buf, eof) reports a match in vm.outBuf,
// advancing vm.outBuf past the matched end offset.
func (vm *VMDriver) expectMatch(
	desc string,
	timeout time.Duration,
	match func(buf string, eof bool) (end int, ok bool),
) error {
	vm.ensurePump()

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	for {
		vm.mu.Lock()
		eof := vm.eof
		eofErr := vm.eofErr
		cleanEOF := eof && eofErr == io.EOF
		if end, ok := match(vm.outBuf, cleanEOF); ok {
			vm.outBuf = vm.outBuf[end:]
			vm.mu.Unlock()
			return nil
		}
		vm.mu.Unlock()

		if eof {
			if eofErr == io.EOF {
				return fmt.Errorf("EOF reached while waiting for pattern: %q", desc)
			}
			return eofErr
		}

		select {
		case <-vm.notify:
		case <-vm.pumpDone:
		case <-ctx.Done():
			return fmt.Errorf("timeout waiting for pattern: %q", desc)
		}
	}
}

// Expect waits for a specific string in the output within a timeout
func (vm *VMDriver) Expect(target string, timeout time.Duration) error {
	return vm.expectMatch(target, timeout, func(buf string, _ bool) (int, bool) {
		if idx := strings.Index(buf, target); idx >= 0 {
			return idx + len(target), true
		}
		return 0, false
	})
}

// ExpectTestResult waits for a TEST_RESULT:<code> line from the VM and returns
// the parsed exit code so non-zero failures return immediately instead of
// waiting for the full test timeout.
func (vm *VMDriver) ExpectTestResult(timeout time.Duration) (int, error) {
	var code int
	err := vm.expectMatch("TEST_RESULT:<code>", timeout, func(buf string, eof bool) (int, bool) {
		n, end, ok := matchTestResult(buf, eof)
		if !ok {
			return 0, false
		}
		code = n
		return end, true
	})
	if err != nil {
		return -1, err
	}
	return code, nil
}

// Send writes a command to the VM
func (vm *VMDriver) Send(cmd string) error {
	_, err := fmt.Fprintf(vm.stdin, "%s\n", cmd)
	return err
}

func (vm *VMDriver) Close() error {
	if vm == nil {
		return nil
	}
	if vm.stdin != nil {
		_ = vm.stdin.Close()
	}
	if vm.cmd == nil || vm.cmd.Process == nil {
		if vm.stdout != nil {
			_ = vm.stdout.Close()
		}
		return nil
	}
	return vm.Wait()
}

// Wait waits for the stdout pump goroutine to finish draining and then reaps
// the VM process. Waiting for the pump before cmd.Wait() honours os/exec's
// StdoutPipe contract so trailing output is never truncated.
// It is safe to call multiple times (e.g. an explicit Wait followed by a
// deferred Close).
func (vm *VMDriver) Wait() error {
	if vm == nil || vm.cmd == nil || vm.cmd.Process == nil {
		return nil
	}
	vm.waitOnce.Do(func() {
		vm.mu.Lock()
		done := vm.pumpDone
		vm.mu.Unlock()
		if done != nil {
			if vm.ctx != nil {
				select {
				case <-done:
				case <-vm.ctx.Done():
					// Context cancelled: give the pump up to WaitDelay to drain
					// naturally, then fall through to cmd.Wait() which closes
					// StdoutPipe and unblocks the pump even if a descendant kept
					// stdout open.
					delay := vm.cmd.WaitDelay
					if delay <= 0 {
						delay = 5 * time.Second
					}
					timer := time.NewTimer(delay)
					select {
					case <-done:
						timer.Stop()
					case <-timer.C:
					}
				}
			} else {
				<-done
			}
		}
		vm.waitErr = vm.cmd.Wait()
		if done != nil {
			<-done
		}
	})
	return vm.waitErr
}

// VMCommand checks matrixOS images via QEMU
type VMCommand struct {
	BaseCommand
	UI
	SignalGuard
	fs            *flag.FlagSet
	imagePath     string
	memory        string
	gpuMemory     string
	sshPort       string
	waitBoot      time.Duration
	waitTests     time.Duration
	maxRunTime    time.Duration
	display       string
	venusAccel    bool
	graphical     bool
	gpuAccel      bool
	audio         bool
	interactive   bool
	audioDev      string
	cpus          string
	extraDisk     bool
	extraDiskSize string
	luksKey       string
	snapshot      bool
	snapshotDir   string
}

// NewVMCommand creates a new VMCommand
func NewVMCommand() *VMCommand {
	c := &VMCommand{
		fs: flag.NewFlagSet("vm", flag.ExitOnError),
	}
	c.fs.StringVar(&c.imagePath, "image", "", "Path to the matrixOS image")
	c.fs.StringVar(&c.memory, "memory", "4G", "Amount of RAM for the VM")
	c.fs.StringVar(&c.gpuMemory, "gpu_memory", "512M", "Amount of memory for the virtual GPU")
	c.fs.StringVar(&c.audioDev, "audio_dev", "pipewire", "Audio device for the VM (default 'pipewire' for PipeWire)")
	c.fs.StringVar(&c.sshPort, "ssh_port", "", "Local port for SSH forwarding (set to enable)")
	c.fs.DurationVar(&c.waitBoot, "wait_boot", 120*time.Second, "Seconds to wait for boot login prompt")
	c.fs.DurationVar(&c.waitTests, "wait_tests", 120*time.Second, "Seconds to wait for tests to complete")
	c.fs.DurationVar(&c.maxRunTime, "max_run_time", 300*time.Second, "Maximum seconds to allow the entire VM run (including boot and tests), when running in non-interactive mode")
	c.fs.BoolVar(&c.venusAccel, "venus", false, "Enable Venus GPU acceleration (requires QEMU with Venus support)")
	c.fs.BoolVar(&c.gpuAccel, "gpuaccel", true, "Enable GPU acceleration (requires QEMU with GPU support)")
	c.fs.BoolVar(&c.graphical, "graphical", true, "Enable graphical output")
	c.fs.BoolVar(&c.audio, "audio", true, "Enable audio devices")
	c.fs.BoolVar(&c.interactive, "interactive", false, "Run VM interactively without testing")
	c.fs.StringVar(&c.cpus, "cpus", "4", "Number of CPUs for the VM")
	c.fs.StringVar(&c.display, "display", "sdl", "Display type for the VM (e.g., 'sdl', 'gtk', default: 'sdl')")
	c.fs.BoolVar(&c.extraDisk, "extra_disk", false, "Attach an additional empty block device to the VM")
	c.fs.StringVar(&c.extraDiskSize, "extra_disk_size", "64G", "Size of the extra block device (default '64G')")
	c.fs.StringVar(&c.luksKey, "luks_key", "", "LUKS passphrase or path to key file for automated unlock in non-interactive mode (defaults to Imager.EncryptionKey when Imager.Encryption=true)")
	c.fs.BoolVar(&c.snapshot, "snapshot", false, "Discard all disk writes on VM exit using QEMU -snapshot (prefers RAM tmpfs)")
	return c
}

func (c *VMCommand) Name() string {
	return c.fs.Name()
}

func (c *VMCommand) Init(args []string) error {
	if err := c.initBaseConfig(); err != nil {
		return err
	}
	c.fs.Usage = func() {
		fmt.Printf("Usage: vector dev %s\n", c.Name())
		c.fs.PrintDefaults()
	}
	if err := c.fs.Parse(args); err != nil {
		return err
	}

	c.StartUI()

	return nil
}

func (c *VMCommand) Run() error {
	if c.imagePath == "" {
		c.fs.Usage()
		return fmt.Errorf("missing required flag: --image")
	}
	return c.RunWithGuard(c.run)
}

func (c *VMCommand) run() error {
	// Set up styled writers for output.
	c.SetupPrinters("vm")
	defer c.FlushPrinters()
	c.PushCleanup(c.FlushPrinters)

	tempDir, err := os.MkdirTemp("", "matrixos-vm-")
	if err != nil {
		return fmt.Errorf("failed to create temp dir: %w", err)
	}
	defer os.RemoveAll(tempDir)
	c.PushCleanup(func() { _ = os.RemoveAll(tempDir) })

	mroot, err := c.cfg.GetItem("matrixOS.Root")
	if err != nil {
		return fmt.Errorf("failed to get matrixOS.Root from config: %w", err)
	}

	codeSrc := filepath.Join(mroot, "vector/tests/data/OVMF_CODE.fd")
	codeDst := filepath.Join(tempDir, "OVMF_CODE.fd")
	if err := filesystems.CopyFile(codeSrc, codeDst); err != nil {
		return fmt.Errorf("failed to copy OVMF_CODE.fd: %w", err)
	}

	varsSrc := filepath.Join(mroot, "vector/tests/data/OVMF_VARS.fd")
	varsDst := filepath.Join(tempDir, "OVMF_VARS.fd")
	if err := filesystems.CopyFile(varsSrc, varsDst); err != nil {
		return fmt.Errorf("failed to copy OVMF_VARS.fd: %w", err)
	}

	// Generate an ext4 filesystem from vector/tests/vm-suite to inject into the VM for testing.
	// This allows us to easily add test scripts and data without modifying the image build process.
	testImageFile, err := os.CreateTemp("", "vm-suite-*.img")
	if err != nil {
		return fmt.Errorf("failed to create temp file: %w", err)
	}
	testImagePath := testImageFile.Name()
	_ = testImageFile.Close()
	defer os.Remove(testImagePath)
	c.PushCleanup(func() { _ = os.Remove(testImagePath) })

	truncCmd := exec.Command("truncate", "-s", "64M", testImagePath)
	if err := truncCmd.Run(); err != nil {
		return fmt.Errorf("failed to truncate test image: %w", err)
	}

	mkfsTestImgArgs := []string{
		"mkfs.ext4",
		"-L", "TESTDATA",
		"-F",
		"-d", filepath.Join(mroot, "vector/tests/vm-suite"),
		testImagePath,
	}
	c.Printf("Generating test filesystem with command: %v\n", mkfsTestImgArgs)
	if err := exec.Command(mkfsTestImgArgs[0], mkfsTestImgArgs[1:]...).Run(); err != nil {
		return fmt.Errorf("failed to create test image filesystem: %w", err)
	}

	// Optionally create an extra block device.
	var extraDiskPath string
	if c.extraDisk {
		extraDiskFile, err := os.CreateTemp("", "vm-extra-disk-*.img")
		if err != nil {
			return fmt.Errorf("failed to create extra disk temp file: %w", err)
		}
		extraDiskPath = extraDiskFile.Name()
		_ = extraDiskFile.Close()
		defer os.Remove(extraDiskPath)
		c.PushCleanup(func() { _ = os.Remove(extraDiskPath) })

		truncExtraCmd := exec.Command("truncate", "-s", c.extraDiskSize, extraDiskPath)
		if out, err := truncExtraCmd.CombinedOutput(); err != nil {
			return fmt.Errorf("failed to truncate extra disk to %s: %s: %w", c.extraDiskSize, string(out), err)
		}
		c.Printf("Created extra block device: %s (%s)\n", extraDiskPath, c.extraDiskSize)
	}

	format := "raw"
	if strings.HasSuffix(c.imagePath, ".qcow2") {
		format = "qcow2"
	}

	nicArg := "user,model=virtio-net-pci"
	if c.sshPort != "" {
		nicArg += fmt.Sprintf(",hostfwd=tcp::%s-:22", c.sshPort)
	}

	qemuArgs := []string{
		"-enable-kvm", "-m", c.memory,
		"-cpu", "host", "-smp", c.cpus,
		"-nic", nicArg,
		"-drive", "if=pflash,format=raw,readonly=on,file=" + codeDst,
		"-drive", "if=pflash,format=raw,file=" + varsDst,
		"-drive", fmt.Sprintf("file=%s,format=%s,if=virtio", c.imagePath, format),
		"-drive", fmt.Sprintf("file=%s,format=raw,if=virtio", testImagePath),
	}

	if extraDiskPath != "" {
		qemuArgs = append(qemuArgs,
			"-drive", fmt.Sprintf("file=%s,format=raw,if=virtio", extraDiskPath),
		)
	}

	if c.graphical {
		qemuArgs = append(qemuArgs, "-serial", "stdio")
		qemuArgs = append(qemuArgs, c.displayArgs()...)
	} else {
		qemuArgs = append(qemuArgs, "-nographic")
	}

	if !c.interactive {
		// Override SMBIOS manufacturer so grub.cfg enables serial console.
		// See image/boot/*/*/*/grub.cfg
		qemuArgs = append(qemuArgs, "-smbios", "type=1,manufacturer=matrixos-testmode-serial")

		luksKey, hasLuks, err := c.resolveLuksPassphrase()
		if err != nil {
			return fmt.Errorf("failed to resolve LUKS unlock key: %w", err)
		}
		if hasLuks {
			credPath, err := writeLuksCredentialFile(tempDir, luksKey)
			if err != nil {
				return fmt.Errorf("failed to write LUKS credential file: %w", err)
			}
			escapedPath := strings.ReplaceAll(credPath, ",", ",,")
			qemuArgs = append(qemuArgs, "-smbios", "type=11,path="+escapedPath)
			c.Println("Passing LUKS unlock credential to VM via SMBIOS type 11")
		}
	}

	if c.audio {
		qemuArgs = append(qemuArgs,
			"-audiodev", fmt.Sprintf("%s,id=snd0", c.audioDev),
			"-device", "intel-hda",
			"-device", "hda-duplex,audiodev=snd0",
		)
	}

	var snapCleanup func()
	c.snapshotDir, snapCleanup = snapshotOverlayDir(c.snapshot, tempDir)
	defer snapCleanup()
	if c.snapshot {
		qemuArgs = append(qemuArgs, "-snapshot")
		if c.snapshotDir != "" {
			c.Printf("Snapshot mode enabled (RAM tmpfs overlay: %s); original image will not be modified\n", c.snapshotDir)
		} else {
			c.Println("Snapshot mode enabled (temporary overlay in QEMU default dir); original image will not be modified")
		}
	}

	c.Printf("QEMU args: %v\n", qemuArgs)
	if c.interactive {
		return c.runInteractive(qemuArgs)
	} else {
		return c.runTests(qemuArgs)
	}
}

func snapshotOverlayDir(snapshot bool, fallbackSubdir string) (string, func()) {
	if !snapshot {
		return "", func() {}
	}
	return filesystems.QemuSnapshotTmpDir(1<<30, fallbackSubdir)
}

func qemuSnapshotEnv(snapshotDir string) []string {
	if snapshotDir == "" {
		return nil
	}
	return append(config.FilterEnvKey(os.Environ(), "TMPDIR"), "TMPDIR="+snapshotDir)
}

func resolveLuksKeyBytes(keySpec string) ([]byte, error) {
	if keySpec == "" {
		return nil, errors.New("LUKS encryption key is empty")
	}
	info, err := os.Stat(keySpec)
	if err == nil {
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("LUKS key path %s is not a regular file", keySpec)
		}
		if info.Size() == 0 {
			return nil, fmt.Errorf("LUKS key file %s is empty", keySpec)
		}
		if info.Size() > maxSmbiosCredBytes {
			return nil, fmt.Errorf("LUKS key file %s (%d bytes) exceeds SMBIOS limit", keySpec, info.Size())
		}
		data, rErr := os.ReadFile(keySpec)
		if rErr != nil {
			return nil, fmt.Errorf("failed to read LUKS key file %s: %w", keySpec, rErr)
		}
		if len(data) == 0 {
			return nil, fmt.Errorf("LUKS key file %s is empty", keySpec)
		}
		return data, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("failed to stat LUKS key path %s: %w", keySpec, err)
	}
	return []byte(keySpec), nil
}

func (c *VMCommand) resolveLuksPassphrase() ([]byte, bool, error) {
	if c.interactive {
		return nil, false, nil
	}
	if c.luksKey != "" {
		b, err := resolveLuksKeyBytes(c.luksKey)
		return b, err == nil, err
	}
	if c.cfg == nil {
		return nil, false, nil
	}
	enc, err := c.cfg.GetBool("Imager.Encryption")
	if err != nil || !enc {
		return nil, false, nil
	}
	keySpec, err := c.cfg.GetItem("Imager.EncryptionKey")
	if err != nil {
		return nil, false, fmt.Errorf("Imager.Encryption=true but failed to read Imager.EncryptionKey: %w", err)
	}
	b, err := resolveLuksKeyBytes(keySpec)
	return b, err == nil, err
}

func writeLuksCredentialFile(dir string, passphrase []byte) (string, error) {
	if len(passphrase) == 0 {
		return "", errors.New("LUKS passphrase is empty")
	}
	payload := "io.systemd.credential.binary:cryptsetup.passphrase=" + base64.StdEncoding.EncodeToString(passphrase)
	if len(payload) > maxSmbiosCredBytes {
		return "", fmt.Errorf("LUKS credential payload (%d bytes) exceeds SMBIOS limit", len(payload))
	}
	credPath := filepath.Join(dir, "luks-cred.txt")
	if err := os.WriteFile(credPath, []byte(payload), 0o600); err != nil {
		return "", err
	}
	return credPath, nil
}

func (c *VMCommand) displayArgs() []string {
	var qemuArgs []string

	if !c.gpuAccel {
		c.Printf("GPU acceleration disabled, using basic VGA display\n")
		qemuArgs = append(qemuArgs,
			"-device", "virtio-vga,hostmem="+c.gpuMemory,
			"-display", c.display+",gl=off",
		)
		return qemuArgs
	}

	venusAccel := ""
	if c.venusAccel {
		venusAccel = ",venus=on"
	}
	glOn := ",gl=on"

	qemuArgs = append(qemuArgs,
		"-device", "virtio-vga-gl,hostmem="+c.gpuMemory+",blob=true"+venusAccel,
		"-display", c.display+glOn,
	)
	return qemuArgs
}

// startGuardedVM registers QEMU cancellation and teardown cleanups before
// calling start so SIGINT/SIGTERM kills and reaps QEMU before temporary disks
// are removed. The returned stop function is idempotent and should be deferred.
func (c *VMCommand) startGuardedVM(cancel context.CancelFunc, start, stop func() error) (func(), error) {
	var mu sync.Mutex
	started := false
	stopOnce := sync.OnceFunc(func() {
		cancel()
		mu.Lock()
		wasStarted := started
		mu.Unlock()
		if wasStarted {
			_ = stop()
		}
	})
	c.PushPreCleanup(cancel)
	c.PushCleanup(stopOnce)

	mu.Lock()
	err := start()
	if err == nil {
		started = true
	}
	mu.Unlock()
	return stopOnce, err
}

func (c *VMCommand) runInteractive(qemuArgs []string) error {
	c.Println("Starting VM in interactive mode...")
	c.FlushPrinters()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Wire QEMU directly to stdio so interactive input works and large serial
	// output never deadlocks on an unread pipe.
	cmd := exec.CommandContext(ctx, qemuSystemBinary(), qemuArgs...)
	if env := qemuSnapshotEnv(c.snapshotDir); env != nil {
		cmd.Env = env
	}
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Cancel = func() error {
		return cmd.Process.Signal(os.Interrupt)
	}
	cmd.WaitDelay = 5 * time.Second

	var waitOnce sync.Once
	var waitErr error
	waitCmd := func() error {
		waitOnce.Do(func() { waitErr = cmd.Wait() })
		return waitErr
	}

	stopVM, err := c.startGuardedVM(cancel, cmd.Start, waitCmd)
	defer stopVM()
	if err != nil {
		return fmt.Errorf("failed to start VM: %w", err)
	}

	if err := waitCmd(); err != nil {
		return fmt.Errorf("VM exited with error: %w", err)
	}
	return nil
}

// budgetRemaining returns how much time is left within budget given start,
// capped to cap. The result may be negative (budget already expired).
func budgetRemaining(start time.Time, budget, cap time.Duration) time.Duration {
	return min(budget-time.Since(start), cap)
}

func (c *VMCommand) runTests(qemuArgs []string) error {
	c.Println("Starting VM Test...")
	// How long do we allow the whole test suite to run?
	ctx, cancel := context.WithTimeout(context.Background(), c.maxRunTime)
	defer cancel()

	vm, err := NewVMDriver(ctx, qemuArgs)
	if err != nil {
		return fmt.Errorf("failed to init VM: %w", err)
	}
	if env := qemuSnapshotEnv(c.snapshotDir); env != nil {
		vm.cmd.Env = env
	}
	vm.display = os.Stdout

	stopVM, err := c.startGuardedVM(cancel, func() error {
		if err := vm.Start(); err != nil {
			_ = vm.Close()
			return err
		}
		return nil
	}, vm.Close)
	defer stopVM()
	if err != nil {
		return fmt.Errorf("failed to start VM: %w", err)
	}

	startTime := time.Now()

	loginRemainingTime := budgetRemaining(startTime, c.maxRunTime, c.waitBoot)
	if loginRemainingTime <= 0 {
		return fmt.Errorf("no time left to wait for VM boot: %v", loginRemainingTime)
	}

	c.Printf("Waiting for login prompt. Remaining budget: %v\n", loginRemainingTime)
	if err := vm.ExpectLoginPrompt(loginRemainingTime); err != nil {
		return fmt.Errorf("boot failed: %w", err)
	}

	c.Println("Logging in...")
	if err := vm.Send("root"); err != nil {
		return err
	}

	remainingPasswordTime := budgetRemaining(startTime, c.maxRunTime, vmLoginStepTimeout)
	if remainingPasswordTime <= 0 {
		return fmt.Errorf("no time left to wait for password prompt: %v", remainingPasswordTime)
	}

	if err := vm.Expect("Password:", remainingPasswordTime); err != nil {
		return fmt.Errorf("password prompt missing: %w", err)
	}
	if err := vm.Send(rootPassword); err != nil {
		return err
	}

	remainingPromptTime := budgetRemaining(startTime, c.maxRunTime, vmLoginStepTimeout)
	if remainingPromptTime <= 0 {
		return fmt.Errorf("no time left to wait for shell prompt: %v", remainingPromptTime)
	}

	if err := vm.Expect("#", remainingPromptTime); err != nil {
		return fmt.Errorf("login failed: %w", err)
	}

	c.Println("Starting test suite ...")
	if err := vm.Send(`
mkdir -p /tmp/tests
mount /dev/disk/by-label/TESTDATA /tmp/tests
cd /tmp/tests
./main.sh
printf '\nTEST_RESULT:%d\n' "${?}"
`); err != nil {
		return err
	}

	waitLeft := budgetRemaining(startTime, c.maxRunTime, c.waitTests)
	if waitLeft <= 0 {
		return fmt.Errorf("invalid wait time for tests: %v", waitLeft)
	}

	c.Printf("Waiting for test suite to complete. Remaining budget: %v\n", waitLeft)
	exitCode, err := vm.ExpectTestResult(waitLeft)
	if err != nil {
		return fmt.Errorf("Test suite failed: %w", err)
	}
	if exitCode != 0 {
		return fmt.Errorf("Test suite failed with exit code %d", exitCode)
	}

	waitLeft = budgetRemaining(startTime, c.maxRunTime, c.waitTests)
	if waitLeft <= 0 {
		return fmt.Errorf("no time left to wait for VM shutdown: %v", waitLeft)
	}

	c.Printf("Test suite passed, shutting down VM. Remaining budget: %v\n", waitLeft)
	if err := vm.Send("poweroff"); err != nil {
		return err
	}

	waitLeft = budgetRemaining(startTime, c.maxRunTime, c.waitTests)
	if waitLeft <= 0 {
		return fmt.Errorf("no time left to wait for VM shutdown: %v", waitLeft)
	}

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), waitLeft)
	defer shutdownCancel()
	c.Printf("Waiting for VM to shutdown. Remaining budget: %v\n", waitLeft)

	done := make(chan error, 1)
	go func() {
		done <- vm.Wait()
	}()

	select {
	case err := <-done:
		// VM exited voluntarily, check if it was a clean shutdown
		if err != nil {
			return fmt.Errorf("VM shutdown failed: %w", err)
		}
		// fall through to success.
	case <-shutdownCtx.Done():
		c.Printf(
			"VM did not shutdown in time, killing process... Remaining budget: %v\n",
			waitLeft,
		)
		cancel()

		err = <-done // wait for the kill to complete.
		if err != nil {
			return fmt.Errorf(
				"VM shutdown failed, ctx err: %v: %w",
				ctx.Err(),
				err,
			)
		}
		return fmt.Errorf("VM shutdown timed out and was killed")
	}

	c.Printf("\n%s%sSUCCESS: Tests passed.%s\n", c.cBold, c.cGreen, c.cReset)
	return nil
}
