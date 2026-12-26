package imager

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"

	"golang.org/x/sys/unix"

	"matrixos/vector/lib/config"
	"matrixos/vector/lib/filesystems"
	"matrixos/vector/lib/ostree"
	"matrixos/vector/lib/runner"
	"matrixos/vector/lib/validation"
	"matrixos/vector/lib/worker"
)

type ImageMode int

const (
	ModeFlashToDevice ImageMode = iota
	ModeCreateImageFile
)

// NewImagerOptions contains device configuration for image creation.
type NewImagerOptions struct {
	EfiDevice          string
	BootDevice         string
	RootDevice         string
	DevicePath         string
	Mode               ImageMode
	AcquireSysProcAttr func() (*syscall.SysProcAttr, func())
}

// IImager defines the interface for image operations used by command-level
// callers. Only methods that are called through IImager-typed variables
// appear here; the remaining public methods live on the concrete *Imager.
type IImager interface {
	// SetStdout replaces the writer used for informational output.
	SetStdout(w io.Writer)
	// SetStderr replaces the writer used for warnings and errors.
	SetStderr(w io.Writer)

	// Print writes a formatted informational message to stdout.
	Print(format string, args ...any)
	// PrintWarning writes a formatted warning message to stderr.
	PrintWarning(format string, args ...any)
	// PrintError writes a formatted error/diagnostic message to stderr.
	PrintError(format string, args ...any)

	// SetRef sets the ostree ref.
	SetRef(ref string)

	// Build implements the core image setup logic. It partitions, formats,
	// mounts, deploys ostree, installs the bootloader, and performs
	// post-processing (productionization, compression, signing).
	Build(opts *BuildOptions) error
	// Cleanup unmounts all mount points tracked by this Imager instance in
	// reverse order, closes LUKS mappers, syncs when needed, and removes temp dirs.
	// It is safe to call multiple times.
	Cleanup()
	// ExecuteWithImageLock acquires an exclusive file lock for the given ref,
	// executes fn under that lock, and releases the lock when fn returns.
	ExecuteWithImageLock(fn func() error) error
}

// Compile-time interface check.
var _ IImager = (*Imager)(nil)

// Imager provides image creation and manipulation operations.
type Imager struct {
	*ImagerConfig
	worker.IO
	ostree             ostree.IOstree
	fsenc              filesystems.IFsenc
	runner             runner.Func
	outputRunner       runner.OutputFunc
	bootloader         Bootloader
	bootloaderName     string
	imageLayout        *imagePartitionLayout
	efiDevice          string
	bootDevice         string
	rootDevice         string
	realRootDevice     string // if encrypted, devicePath is replaced.
	devicePath         string
	imagePath          string
	mode               ImageMode
	acquireSysProcAttr func() (*syscall.SysProcAttr, func())
	rootfs             string
	ref                string
	encrypted          bool

	// Mount points, set by Mount* methods on success.
	efifsMount  string
	bootfsMount string
	rootfsMount string

	// QA validation instance.
	qa *validation.QA

	// cleanupMu serializes Cleanup() calls so concurrent callers (e.g.
	// SignalGuard and finalizeBuild/defer) never remove temp dirs or close
	// LUKS devices while an earlier Cleanup() is still unmounting.
	cleanupMu sync.Mutex

	// trackMu guards trackedMounts, trackedTmpDirs, cleaning, and cleanupGen.
	// Lock order: cleanupMu -> trackMu.
	trackMu        sync.Mutex
	trackedMounts  []string
	trackedTmpDirs []string
	cleaning       bool
	cleanupGen     uint64

	// inFlightOps tracks mountPartition and device operations admitted while
	// !cleaning && cleanupGen == 0. Add(1) happens strictly under trackMu
	// before Cleanup() sets cleaning=true/cleanupGen++ and calls Wait().
	inFlightOps sync.WaitGroup
}

// trackMount appends a single mount point to the tracked list.
func (im *Imager) trackMount(mnt string) {
	im.trackMu.Lock()
	defer im.trackMu.Unlock()
	im.trackedMounts = append(im.trackedMounts, mnt)
}

// trackMountIfOpen appends a mount point, increments inFlightOps, and reports
// true only if Cleanup() has not started or already completed on this Imager.
// When it returns true, the caller MUST invoke finishTrackedOp() before
// returning or calling Cleanup().
func (im *Imager) trackMountIfOpen(mnt string) bool {
	im.trackMu.Lock()
	defer im.trackMu.Unlock()
	if im.cleaning || im.cleanupGen > 0 {
		return false
	}
	im.trackedMounts = append(im.trackedMounts, mnt)
	im.inFlightOps.Add(1)
	return true
}

// finishTrackedOp marks an operation admitted by trackMountIfOpen or
// beginTrackedOp as complete.
func (im *Imager) finishTrackedOp() {
	im.inFlightOps.Done()
}

// trackTmpDir appends a single temporary directory to the tracked list.
func (im *Imager) trackTmpDir(tmpDir string) {
	im.trackMu.Lock()
	defer im.trackMu.Unlock()
	im.trackedTmpDirs = append(im.trackedTmpDirs, tmpDir)
}

// beginTrackedOp increments inFlightOps and reports true only if Cleanup() has
// not started or already completed. When it returns true, the caller MUST
// invoke finishTrackedOp() before returning or calling Cleanup().
func (im *Imager) beginTrackedOp() bool {
	im.trackMu.Lock()
	defer im.trackMu.Unlock()
	if im.cleaning || im.cleanupGen > 0 {
		return false
	}
	im.inFlightOps.Add(1)
	return true
}

// cleanupActiveOrRan reports whether Cleanup() is currently running or has
// already run at least once on this Imager instance.
func (im *Imager) cleanupActiveOrRan() bool {
	im.trackMu.Lock()
	defer im.trackMu.Unlock()
	return im.cleaning || im.cleanupGen > 0
}

func (im *Imager) Cleanup() {
	im.cleanupMu.Lock()
	defer im.cleanupMu.Unlock()

	im.trackMu.Lock()
	im.cleaning = true
	im.cleanupGen++
	im.trackMu.Unlock()

	defer func() {
		im.trackMu.Lock()
		im.cleaning = false
		im.cleanupGen++
		im.trackMu.Unlock()
	}()

	// Wait for any already-admitted mount(2) or device operation to complete
	// before unmounting, closing LUKS, or removing tmpDirs.
	im.inFlightOps.Wait()

	for {
		im.trackMu.Lock()
		mounts := slices.Clone(im.trackedMounts)
		im.trackedMounts = nil
		im.trackMu.Unlock()

		if len(mounts) > 0 {
			copts := filesystems.CleanupMountsOptions{
				Stdout: im.Stdout(),
				Stderr: im.Stderr(),
				Mounts: mounts,
			}
			filesystems.CleanupMounts(copts)
		}

		// Close LUKS mappers after unmounting filesystems so dm-crypt releases
		// the backing block device cleanly.
		if im.fsenc != nil {
			im.fsenc.Cleanup()
		}

		// Sync buffers only when real mounts or device-backed mode were active.
		if len(mounts) > 0 || im.imageLayout == nil {
			syscall.Sync()
		}

		// Re-drain only if new mounts were tracked during this pass.
		im.trackMu.Lock()
		moreWork := len(im.trackedMounts) > 0
		im.trackMu.Unlock()
		if !moreWork {
			break
		}
	}

	im.trackMu.Lock()
	tmpDirs := slices.Clone(im.trackedTmpDirs)
	im.trackedTmpDirs = nil
	im.trackMu.Unlock()

	var failedTmpDirs []string
	for _, tmpDir := range tmpDirs {
		if err := filesystems.CheckActiveMounts(tmpDir); err != nil {
			im.PrintWarning("Warning: skipping removal of temp dir %s: %v\n", tmpDir, err)
			failedTmpDirs = append(failedTmpDirs, tmpDir)
			continue
		}
		clearImmutableOnOstreeDeploys(tmpDir)
		im.Print("Removing temp dir %s\n", tmpDir)
		if err := os.RemoveAll(tmpDir); err != nil {
			im.PrintWarning("Warning: failed to remove temp dir %s: %v\n", tmpDir, err)
			failedTmpDirs = append(failedTmpDirs, tmpDir)
		}
	}
	if len(failedTmpDirs) > 0 {
		im.trackMu.Lock()
		im.trackedTmpDirs = append(failedTmpDirs, im.trackedTmpDirs...)
		im.trackMu.Unlock()
	}
}

const fsImmutableFL = 0x10

// clearImmutableOnOstreeDeploys clears FS_IMMUTABLE_FL on deployed OSTree
// directories under tmpDir so os.RemoveAll succeeds when running as host root.
func clearImmutableOnOstreeDeploys(tmpDir string) {
	matches, err := filepath.Glob(filepath.Join(tmpDir, "ostree", "deploy", "*", "deploy", "*"))
	if err != nil {
		return
	}
	for _, path := range matches {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		flags, err := unix.IoctlGetInt(int(f.Fd()), unix.FS_IOC_GETFLAGS)
		if err == nil && (flags&fsImmutableFL) != 0 {
			_ = unix.IoctlSetPointerInt(int(f.Fd()), unix.FS_IOC_SETFLAGS, flags&^fsImmutableFL)
		}
		_ = f.Close()
	}
}

// NewImager creates a new Imager instance.
func NewImager(cfg config.IConfig, ot ostree.IOstree, fsenc filesystems.IFsenc, opts *NewImagerOptions) (*Imager, error) {
	if cfg == nil {
		return nil, errors.New("missing config parameter")
	}
	if ot == nil {
		return nil, errors.New("missing ostree parameter")
	}
	if fsenc == nil {
		return nil, errors.New("missing fsenc parameter")
	}
	encrypted, err := fsenc.EncryptionEnabled()
	if err != nil {
		return nil, fmt.Errorf("failed to check if encryption is enabled: %w", err)
	}

	qa, err := validation.New(cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize QA: %w", err)
	}

	im := &Imager{
		ImagerConfig: NewImagerConfig(cfg),
		ostree:       ot,
		fsenc:        fsenc,
		qa:           qa,
		runner:       runner.Run,
		outputRunner: runner.Output,
		encrypted:    encrypted,
	}
	bootloaderName, err := im.Bootloader()
	if err != nil {
		return nil, fmt.Errorf("failed to read bootloader config: %w", err)
	}
	switch bootloaderName {
	case "grub":
		im.bootloader = NewGrubBootloader(im)
	case "systemd-boot":
		im.bootloader = NewSystemdBootBootloader(im)
	default:
		return nil, ValidateBootloaderAndFilesystem(bootloaderName, "")
	}
	im.bootloaderName = bootloaderName
	// Defer missing/empty Imager.BootFilesystemType to FormatBootfs/MountBootfs/pack
	// because some callers construct Imager without setting that key.
	if bootFs, fsErr := im.BootFilesystemType(); fsErr == nil && bootFs != "" {
		if err := ValidateBootloaderAndFilesystem(bootloaderName, bootFs); err != nil {
			return nil, err
		}
	}
	if opts != nil {
		im.efiDevice = opts.EfiDevice
		im.bootDevice = opts.BootDevice
		im.rootDevice = opts.RootDevice
		im.devicePath = opts.DevicePath
		im.mode = opts.Mode
		im.acquireSysProcAttr = opts.AcquireSysProcAttr
	}
	return im, nil
}

func (im *Imager) validatedBootFilesystemType() (string, error) {
	fsType, err := im.BootFilesystemType()
	if err != nil {
		return "", fmt.Errorf("failed to get boot filesystem type: %w", err)
	}
	if err := ValidateBootloaderAndFilesystem(im.bootloaderName, fsType); err != nil {
		return "", err
	}
	return fsType, nil
}

func (im *Imager) SetEfiDevice(device string) { im.efiDevice = device }

func (im *Imager) SetBootDevice(device string) { im.bootDevice = device }

func (im *Imager) SetRootDevice(device string) { im.rootDevice = device }

func (im *Imager) RootDevice() string { return im.rootDevice }

func (im *Imager) SetDevicePath(devicePath string) { im.devicePath = devicePath }

func (im *Imager) SetRootfs(rootfs string) { im.rootfs = rootfs }

func (im *Imager) SetImagePath(imagePath string) { im.imagePath = imagePath }

func (im *Imager) ImagePath() string { return im.imagePath }

func (im *Imager) SetImageMode(mode ImageMode) error {
	switch mode {
	case ModeFlashToDevice:
		if im.devicePath == "" {
			return errors.New("devicePath must be set for ModeFlashToDevice")
		}
	case ModeCreateImageFile:
		if im.imagePath == "" {
			return errors.New("imagePath must be set for ModeCreateImageFile")
		}
	default:
		return errors.New("invalid image mode")
	}

	im.mode = mode
	return nil
}

func (im *Imager) ImageMode() ImageMode { return im.mode }

func (im *Imager) Ref() string { return im.ref }

func (im *Imager) SetRef(ref string) { im.ref = ref }
