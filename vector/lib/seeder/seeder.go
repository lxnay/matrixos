// Package seeder provides seed detection, locking, and execution utilities
// for managing matrixOS seeders from outside their root filesystem.
package seeder

import (
	"context"
	"errors"
	"io"
	"sync"
	"syscall"

	"matrixos/vector/lib/config"
	"matrixos/vector/lib/runner"
	"matrixos/vector/lib/worker"
)

// Compile-time interface check.
var _ ISeeder = (*Seeder)(nil)

// SeederFilterFunc decides whether a seeder should be skipped.
// Returns true to skip, false to include.
type SeederFilterFunc func(name string) bool

// SeederInfo holds the resolved paths for a single discovered seeder.
type SeederInfo struct {
	Name                string   // e.g. "00-bedrock"
	Dir                 string   // absolute directory path
	ChrootExec          string   // path to the chroot executable itself (e.g. chroot)
	ChrootChrootExec    string   // path to the chroot executable inside the chroot
	ChrootChrootArgs    []string // args to run the chroot executable inside the chroot
	PrepperExec         string   // path to the prepper executable
	PostBuildExec       string   // path to the post-build executable (empty if absent)
	PostBuildChrootExec string   // path to the post-build executable inside the chroot
}

// NewSeederOptions contains options for creating a new Seeder.
type NewSeederOptions struct {
	Stdin      io.Reader
	Stdout     io.Writer
	Stderr     io.Writer
	ChrootDate string
	Resume     bool
}

// SeedOptions contains options for running a seeder.
type SeedOptions struct {
	ChrootDir   string
	Dir         string
	Info        SeederInfo
	Env         []string
	Stdin       io.Reader
	Stdout      io.Writer
	Stderr      io.Writer
	SysProcAttr *syscall.SysProcAttr
	Ctx         context.Context
	// MaxProcs and MaxMemGiB provide soft resource limit fallbacks passed via
	// SEEDER_MAX_PROCS / SEEDER_MAX_MEM_GIB when cgroups v2 are unavailable.
	MaxProcs  int
	MaxMemGiB int
}

// ISeeder defines the interface for seeder operations.
// Only methods that are called through ISeeder-typed variables (by
// callers, workers, or parallel orchestration) belong here. Pure config
// accessors live on SeederConfig; internal helpers stay on the concrete
// Seeder struct.
type ISeeder interface {
	// --- I/O ---

	// SetStdout replaces the writer used for informational output.
	SetStdout(w io.Writer)
	// SetStderr replaces the writer used for warnings and errors.
	SetStderr(w io.Writer)
	// Print writes a formatted informational message to stdout.
	Print(format string, args ...any)
	// PrintWarning writes a formatted warning message to stderr.
	PrintWarning(format string, args ...any)

	// --- Params ---

	// ParseSeederParams resolves the params executable inside
	// info.Dir, sources it in a bash subshell, and extracts the
	// required variables (SEEDER_CHROOT_NAME, etc.).
	ParseSeederParams(info SeederInfo) (*SeederParams, error)

	// --- Done-flag management ---

	// SeederDoneFlagFile computes the done-flag file path for a seeder.
	SeederDoneFlagFile(name, chrootDir string) (string, error)
	// IsSeederDone checks whether the seeder done-flag file exists.
	IsSeederDone(name, chrootDir string) (bool, error)
	// CheckNoSyncDirty returns an error if a prior FsSync=false seed exited uncleanly.
	CheckNoSyncDirty(name, chrootDir string) error
	// MarkSeederDone flushes the chroot filesystem via syncfs, then durably
	// creates the done-flag file and fsyncs its parent directory.
	MarkSeederDone(name, chrootDir string) error

	// --- Lifecycle / operations ---

	// MaybeInitializePrivateRepo ensures the private example repository exists
	// and is built. It clones the repo from PrivateExampleGitRepo if missing,
	// or runs ./make.sh if the .built marker is absent.
	MaybeInitializePrivateRepo() error
	// ImportGentooGpgKeys imports Gentoo release engineering GPG keys.
	ImportGentooGpgKeys() error
	// KillGpgDaemons kills gpg-agent/dirmngr/scdaemon for the seeder GPG homedir.
	KillGpgDaemons()
	// ExecutePrepper runs the prepper script with required env vars.
	ExecutePrepper(
		info SeederInfo, params *SeederParams, opts *PrepperOptions,
	) error
	// Cleanup releases any resources held by this Seeder instance.
	// It is safe to call multiple times.
	Cleanup()
	// RemoveChrootDir removes an existing chroot directory tree safely
	// (handling rootless subuid-owned files via user namespace when needed).
	RemoveChrootDir(chrootDir string) error
	// SetupChrootDNS copies /etc/resolv.conf into the chroot.
	SetupChrootDNS(chrootDir string) error
	// SetupChrootDirs creates phase dirs and clones the dev toolkit.
	SetupChrootDirs(chrootDir string) error
	// Seed runs the seeder script inside the chroot.
	Seed(opts *SeedOptions) error
	// PostBuild runs the post-build script inside the chroot.
	// It is called sequentially after all parallel builds complete.
	PostBuild(opts *SeedOptions) error

	// --- Locking ---

	// ExecuteWithSeederLock acquires an exclusive file lock for the given seeder name,
	// executes fn under that lock, and releases the lock when fn returns.
	ExecuteWithSeederLock(name string, fn func() error) error
}

// Seeder provides seed detection and manipulation operations.
type Seeder struct {
	*SeederConfig
	worker.IO
	runner           runner.Func
	userNSRunner     runner.Func
	chrootRunner     runner.ChrootRunFunc
	stdin            io.Reader
	chrootDate       string
	resume           bool
	subdailyDateOnce sync.Once
	subdailyDate     string
	subdailyDateErr  error
}

// NewSeeder creates a new Seeder instance.
func NewSeeder(cfg config.IConfig, opts *NewSeederOptions) (*Seeder, error) {
	if cfg == nil {
		return nil, errors.New("missing config parameter")
	}
	if opts == nil {
		opts = &NewSeederOptions{}
	}

	s := &Seeder{
		SeederConfig: NewSeederConfig(cfg),
		runner:       runner.Run,
		userNSRunner: runner.UserNSRun,
		chrootRunner: runner.ChrootRun,
		stdin:        opts.Stdin,
		chrootDate:   opts.ChrootDate,
		resume:       opts.Resume,
	}
	s.SetStdout(opts.Stdout)
	s.SetStderr(opts.Stderr)
	return s, nil
}

// Cleanup releases any resources held by this Seeder instance.
func (s *Seeder) Cleanup() {}
