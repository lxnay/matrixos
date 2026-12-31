package releaser

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"matrixos/vector/lib/config"
	"matrixos/vector/lib/ostree"
	"matrixos/vector/lib/seeder"
	"matrixos/vector/lib/worker"
)

// mkdirAll is a package-level variable for os.MkdirAll, overridable
// in tests.
var mkdirAll = os.MkdirAll

// workerReleaser captures the *Releaser methods used by releaseWorker so tests
// can stub worker execution cleanly.
type workerReleaser interface {
	IRelease
	SetChrootDir(string)
	SetImageDir(string) error
}

// newReleaserForWorker is a package-level factory seam overridable in tests.
var newReleaserForWorker = func(cfg config.IConfig, ot ostree.IOstree, opts *NewReleaserOptions) (workerReleaser, error) {
	return NewReleaser(cfg, ot, opts)
}

// ParallelReleaseOptions configures the parallel release execution
// engine.
type ParallelReleaseOptions struct {
	// Seeders is the ordered list of seeders to release.
	Seeders []seeder.SeederInfo
	// Parallelism is the maximum number of concurrent releases.
	Parallelism int
	// ReleaseStage is the release stage (dev or prod).
	ReleaseStage string

	// Config is the application configuration.
	Config config.IConfig
	// Ostree is the ostree instance used as prototype for cloning
	// per-worker instances.
	Ostree ostree.IOstree

	// NewStdoutWriter creates a labeled stdout writer for a worker.
	NewStdoutWriter func(label string) io.Writer
	// NewStderrWriter creates a labeled stderr writer for a worker.
	NewStderrWriter func(label string) io.Writer
	// PushCleanup registers a function to be called during shutdown.
	PushCleanup func(fn func())

	// FindChrootDir resolves the chroot directory for a seeder.
	FindChrootDir func(info seeder.SeederInfo) (string, error)
	// ShortRef returns a short display name for a branch ref.
	ShortRef func(ref string) string
	// OnReleaseDone is called when a release completes successfully.
	// It receives the branch name.  Serialized internally — the callback
	// does not need its own locking.
	OnReleaseDone func(branch string) error
}

// ParallelRelease builds releases concurrently using a simple
// semaphore-based worker pool.  Unlike seed parallelism, releases
// have no inter-dependencies so all seeders are immediately eligible.
// Repo prune and summary updates are batched once after all workers exit,
// covering every branch that committed durably (including on partial failure,
// unless ctx itself was cancelled).
func ParallelRelease(ctx context.Context, opts *ParallelReleaseOptions) error {
	var onReleaseDoneMu sync.Mutex
	var committedMu sync.Mutex
	var committedBranches []string
	recordCommitted := func(branch string) {
		committedMu.Lock()
		committedBranches = append(committedBranches, branch)
		committedMu.Unlock()
	}

	poolErr := worker.RunPool(ctx, worker.PoolOptions[seeder.SeederInfo]{
		Items:       opts.Seeders,
		Parallelism: opts.Parallelism,
		Run: func(poolCtx context.Context, _ int, info seeder.SeederInfo) error {
			return releaseWorker(poolCtx, opts, info, &onReleaseDoneMu, recordCommitted)
		},
	})

	var finErr error
	if len(committedBranches) > 0 {
		if ctx.Err() == nil {
			finErr = FinalizeRepo(opts.Ostree, committedBranches)
		} else if poolErr == nil {
			finErr = fmt.Errorf("repo finalize skipped: %w", ctx.Err())
		}
	}
	if poolErr != nil && finErr != nil {
		return errors.Join(poolErr, finErr)
	}
	if poolErr != nil {
		return poolErr
	}
	return finErr
}

// releaseWorker processes a single seeder release.
func releaseWorker(
	ctx context.Context,
	opts *ParallelReleaseOptions,
	info seeder.SeederInfo,
	onReleaseDoneMu *sync.Mutex,
	recordCommitted func(branch string),
) (retErr error) {
	seederName := info.Name
	branchShortname := seeder.SeederNameWithoutOrderPrefix(
		seederName,
	)

	label := fmt.Sprintf("releases:%s", seederName)
	tail := worker.NewTailBuffer(worker.DefaultTailLines)
	defer func() {
		if retErr != nil {
			retErr = tail.WrapError(label, fmt.Errorf("seeder %s release failed: %w", seederName, retErr))
		}
	}()

	// Create per-worker stdout writer.
	workerStdout := tail.Tee(opts.NewStdoutWriter(label))
	defer worker.FlushWriters(workerStdout)
	workerPrint := func(format string, args ...any) {
		fmt.Fprintf(workerStdout, format, args...)
	}

	releaseStart := time.Now()
	workerPrint(
		"[%s] Release started at %s\n",
		seederName, releaseStart.Format(time.RFC3339),
	)
	defer func() {
		releaseEnd := time.Now()
		workerPrint(
			"[%s] Release finished at %s (elapsed: %s)\n",
			seederName,
			releaseEnd.Format(time.RFC3339),
			releaseEnd.Sub(releaseStart).Round(time.Second),
		)
	}()

	workerPrint(
		"Working on seeder %s, ostree branch short name: %s\n",
		seederName, branchShortname,
	)

	if err := ctx.Err(); err != nil {
		return err
	}

	// Compute the full ostree branch name.
	osName, err := opts.Ostree.OsName()
	if err != nil {
		return fmt.Errorf("failed to get OS name: %w", err)
	}
	arch, err := opts.Ostree.Arch()
	if err != nil {
		return fmt.Errorf("failed to get arch: %w", err)
	}
	branch, err := ostree.BranchShortnameToNormal(
		opts.ReleaseStage, branchShortname, osName, arch,
	)
	if err != nil {
		return fmt.Errorf(
			"unable to find ostree branch for %s: %w",
			branchShortname, err,
		)
	}

	workerPrint("Determined ostree branch to be: %s\n", branch)

	// Set up release-specific styled writers.
	shortRef := branch
	if opts.ShortRef != nil {
		shortRef = opts.ShortRef(branch)
	}
	relStdout := tail.Tee(opts.NewStdoutWriter(
		fmt.Sprintf("release:%s", shortRef),
	))
	relStderr := tail.Tee(opts.NewStderrWriter(
		fmt.Sprintf("release:%s", shortRef),
	))
	flushWriters := func() {
		worker.FlushWriters(relStdout, relStderr, workerStdout)
	}
	defer flushWriters()

	// Clone an isolated ostree instance for this worker.
	workerOt, err := opts.Ostree.CloneForRef(branch)
	if err != nil {
		return fmt.Errorf(
			"failed to clone ostree for ref %s: %w",
			branch, err,
		)
	}
	workerOt.SetStdout(relStdout)
	workerOt.SetStderr(relStderr)
	workerOt.SetVerbose(false)

	// Create the releaser instance.
	relOpts := &NewReleaserOptions{
		Ref:               branch,
		DeferRepoFinalize: true,
		OnBranchCommitted: recordCommitted,
	}
	rel, err := newReleaserForWorker(opts.Config, workerOt, relOpts)
	if err != nil {
		return fmt.Errorf(
			"failed to initialize releaser: %w", err,
		)
	}
	rel.SetStdout(relStdout)
	rel.SetStderr(relStderr)

	if err := ctx.Err(); err != nil {
		return err
	}

	// Run the release pipeline under an exclusive release lock.
	err = rel.ExecuteWithReleaseLock(func() error {
		opts.PushCleanup(func() {
			rel.Cleanup()
			flushWriters()
		})

		// Locate the chroot directory.
		chrootDir, err := opts.FindChrootDir(info)
		if err != nil {
			return err
		}
		workerPrint(
			"Selected chroot dir: %s for seeder: %s\n",
			chrootDir, seederName,
		)
		rel.SetChrootDir(chrootDir)

		// Compute image directory.
		imageDir := ChrootDirForImageDir(chrootDir)
		if err := mkdirAll(imageDir, 0755); err != nil {
			return fmt.Errorf(
				"failed to create image dir %s: %w",
				imageDir, err,
			)
		}
		if err := rel.SetImageDir(imageDir); err != nil {
			return fmt.Errorf(
				"failed to set image dir %s: %w",
				imageDir, err,
			)
		}

		if err := ctx.Err(); err != nil {
			return err
		}

		if err := rel.Build(); err != nil {
			return err
		}

		rel.Print(
			"Released filesystem to ostree as branch: %s.\n",
			branch,
		)

		if opts.OnReleaseDone != nil {
			onReleaseDoneMu.Lock()
			onDoneErr := opts.OnReleaseDone(branch)
			onReleaseDoneMu.Unlock()
			if onDoneErr != nil {
				return fmt.Errorf(
					"failed to record built release: %w", onDoneErr,
				)
			}
		}

		return nil
	})
	return err
}

// OstreeRootfsSuffix is the directory suffix used for OSTree release staging roots.
const OstreeRootfsSuffix = ".ostree_rootfs"

// ChrootDirForImageDir computes the image directory path from a chroot
// directory, mirroring the bash chroot_dir_for_image_dir function.
func ChrootDirForImageDir(chrootDir string) string {
	return chrootDir + OstreeRootfsSuffix
}
