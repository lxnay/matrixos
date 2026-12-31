package releaser

import (
	"errors"
	"fmt"
	"io"

	"matrixos/vector/lib/config"
	"matrixos/vector/lib/filesystems"
	"matrixos/vector/lib/ostree"
	"matrixos/vector/lib/runner"
	"matrixos/vector/lib/validation"
	"matrixos/vector/lib/worker"
)

// Compile-time interface check.
var _ IRelease = (*Releaser)(nil)

// ReleaseStage represents a release stage (dev or prod).
type ReleaseStage string

const (
	StageDev  ReleaseStage = "dev"
	StageProd ReleaseStage = "prod"
)

// ValidateReleaseStage validates a release stage string.
func ValidateReleaseStage(stage string) (ReleaseStage, error) {
	switch ReleaseStage(stage) {
	case StageDev, StageProd:
		return ReleaseStage(stage), nil
	default:
		return "", fmt.Errorf("unknown release stage: %s", stage)
	}
}

// CommitOptions controls how an ostree commit is performed.
type CommitOptions struct {
	Branch        string // ostree branch to commit to
	ParentBranch  string // parent branch (empty for root branches)
	ParentRev     string // parent commit hash (from rev-parse).
	Consume       bool   // --consume flag for ostree commit
	DeferFinalize bool   // skip per-branch Prune and UpdateSummary (caller runs FinalizeRepo)
}

// RefFilterFunc decides whether a ref should be skipped.
// Returns true to skip, false to include.
type RefFilterFunc func(ref string) bool

// NewReleaserOptions contains options for creating a new Releaser.
type NewReleaserOptions struct {
	ChrootDir         string              // source chroot directory
	ImageDir          string              // destination image directory
	Ref               string              // ostree ref (branch) to operate on
	Variant           *VariantInfo        // optional multi-variant release overlay
	DeferRepoFinalize bool                // skip FinalizeRepo at end of Build (caller batches it)
	OnBranchCommitted func(branch string) // invoked after each commit while ostree.LockRepo is held; must not re-enter LockRepo
}

// IRelease defines the interface for release operations.
// It contains only the methods that callers outside this package use
// through an interface-typed variable (e.g. commands.ReleaseCommand).
// All remaining public methods live on *Releaser directly.
type IRelease interface {
	// SetStdout replaces the writer used for informational output.
	SetStdout(w io.Writer)
	// SetStderr replaces the writer used for warnings and errors.
	SetStderr(w io.Writer)
	// Print writes a formatted informational message to stdout.
	Print(format string, args ...any)
	// ExecuteWithReleaseLock acquires an exclusive file lock for the given .Ref,
	// executes fn under that lock, and releases the lock when fn returns.
	ExecuteWithReleaseLock(fn func() error) error
	// Build runs the full release pipeline for a single branch.
	Build() error
	// Cleanup releases any resources held by this Releaser instance.
	// It is safe to call multiple times.
	Cleanup()
}

// Releaser provides release creation and manipulation operations.
type Releaser struct {
	*ReleaserConfig
	worker.IO
	ostree       ostree.IOstree
	runner       runner.Func
	chrootRunner runner.ChrootRunFunc

	chrootDir         string              // source chroot directory
	imageDir          string              // destination image directory
	ref               string              // ostree ref (branch) to operate on
	variant           *VariantInfo        // optional multi-variant release overlay
	deferRepoFinalize bool                // skip FinalizeRepo at end of Build
	onBranchCommitted func(branch string) // invoked after each successful ostree commit

	// QA validation instance.
	qa *validation.QA
}

// NewReleaser creates a new Releaser instance.
func NewReleaser(cfg config.IConfig, ot ostree.IOstree, opts *NewReleaserOptions) (*Releaser, error) {
	if cfg == nil {
		return nil, errors.New("missing config parameter")
	}
	if ot == nil {
		return nil, errors.New("missing ostree parameter")
	}
	if opts == nil {
		return nil, errors.New("missing options parameter")
	}
	if opts.Ref == "" {
		return nil, errors.New("missing Ref in options")
	}

	qa, err := validation.New(cfg)
	if err != nil {
		return nil, fmt.Errorf("failed to initialize QA: %w", err)
	}

	return &Releaser{
		ReleaserConfig:    NewReleaserConfig(cfg),
		ostree:            ot,
		runner:            runner.Run,
		chrootRunner:      runner.ChrootRun,
		qa:                qa,
		chrootDir:         opts.ChrootDir,
		imageDir:          opts.ImageDir,
		ref:               opts.Ref,
		variant:           opts.Variant,
		deferRepoFinalize: opts.DeferRepoFinalize,
		onBranchCommitted: opts.OnBranchCommitted,
	}, nil
}

// Cleanup releases any resources held by this Releaser instance.
func (r *Releaser) Cleanup() {}

// Build runs the full release pipeline for a single branch.
// The full branch name (with -full suffix) is computed internally via
// IOstree.BranchToFull.  The regular branch used for the second commit
// is taken from r.ref.
func (r *Releaser) Build() (retErr error) {
	// Track branches committed during this Build so FinalizeRepo runs once
	// across both -full and stripped commits (including partial failure after -full).
	var committed []string
	if !r.deferRepoFinalize {
		origOnCommitted := r.onBranchCommitted
		r.onBranchCommitted = func(branch string) {
			committed = append(committed, branch)
			if origOnCommitted != nil {
				origOnCommitted(branch)
			}
		}
		defer func() {
			r.onBranchCommitted = origOnCommitted
		}()
	}

	// Compute the full branch name (with -full suffix).
	fullBranch, err := r.ostree.BranchToFull()
	if err != nil {
		return fmt.Errorf("failed to compute full branch name: %w", err)
	}

	setRefs := func(ref string) {
		r.SetRef(ref)
		r.ostree.SetRef(ref)
		r.Print("Switched to ref: %s\n", ref)
	}

	r.Print("Switching to full branch %s for release build\n", fullBranch)
	originalRef := r.ref
	if !r.deferRepoFinalize {
		// Registered before setRefs(originalRef) so LIFO restores ref first,
		// then prunes and updates summary once for committed branches.
		defer func() {
			if len(committed) == 0 {
				return
			}
			finErr := FinalizeRepo(r.ostree, committed)
			if retErr != nil && finErr != nil {
				retErr = errors.Join(retErr, finErr)
			} else if finErr != nil {
				retErr = finErr
			}
		}()
	}
	setRefs(fullBranch)
	// If we fail, reset the values to their original state.
	defer setRefs(originalRef)

	// Verify releaser environment.
	if err := r.qa.VerifyReleaserEnvironmentSetup("/"); err != nil {
		return fmt.Errorf("environment verification failed: %w", err)
	}

	// Pre-release operations.
	if err := r.CheckMatrixOS(); err != nil {
		return fmt.Errorf("matrixOS check failed: %w", err)
	}
	if err := r.SyncFilesystem(); err != nil {
		return fmt.Errorf("filesystem sync failed: %w", err)
	}
	if err := r.PreCleanQAChecks(); err != nil {
		return fmt.Errorf("pre-clean QA checks failed: %w", err)
	}
	if err := r.CleanRootfs(); err != nil {
		return fmt.Errorf("rootfs clean failed: %w", err)
	}
	if err := r.ApplyVariantOverlay(); err != nil {
		return fmt.Errorf("variant overlay failed: %w", err)
	}
	if err := r.SetupServices(); err != nil {
		return fmt.Errorf("services setup failed: %w", err)
	}
	if err := r.SetupHostname(); err != nil {
		return fmt.Errorf("hostname setup failed: %w", err)
	}

	// Initialize GPG for signing.
	if err := r.ostree.InitializeSigningGpg(); err != nil {
		return fmt.Errorf("GPG signing initialization failed: %w", err)
	}

	// Release hook and ostree preparation.
	if err := r.ReleaseHook(); err != nil {
		return fmt.Errorf("release hook failed: %w", err)
	}
	if err := r.OstreePrepare(); err != nil {
		return fmt.Errorf("ostree preparation failed: %w", err)
	}
	if err := r.MaybeOstreeInit(); err != nil {
		return fmt.Errorf("ostree init failed: %w", err)
	}

	// --- First commit: full branch (no consume) ---
	if err := r.Release(CommitOptions{
		Branch:        fullBranch,
		Consume:       false,
		DeferFinalize: true,
	}); err != nil {
		return fmt.Errorf("full branch release failed: %w", err)
	}

	// Re-link /etc and fix portage for post-clean shrink (uses emerge).
	if err := r.SymlinkEtc(); err != nil {
		return fmt.Errorf("symlink /etc failed: %w", err)
	}
	if err := r.AddExtraDotDotToUsrEtcPortage(); err != nil {
		return fmt.Errorf("add extra ../ to /usr/etc/portage failed: %w", err)
	}

	// Remove dev artifacts to produce the smaller branch.
	if err := r.PostCleanShrink(); err != nil {
		return fmt.Errorf("post-clean shrink failed: %w", err)
	}

	// Restore portage symlink for client-side deployment.
	if err := r.RemoveExtraDotDotFromUsrEtcPortage(); err != nil {
		return fmt.Errorf("remove extra ../ from /usr/etc/portage failed: %w", err)
	}

	// --- Second commit: regular branch (consume; chains to its own history) ---
	if err := r.UnlinkEtc(); err != nil {
		return fmt.Errorf("unlink /etc (second commit) failed: %w", err)
	}

	// Verify ostree ref stayed on fullBranch before switching back.
	if fullBranch != r.ostree.Ref() {
		return fmt.Errorf(
			"unexpected ostree ref after full commit: got %s, want %s",
			r.ostree.Ref(),
			fullBranch,
		)
	}

	r.Print("Switching back to normal branch %s for second commit\n", originalRef)
	setRefs(originalRef)

	// Omit ParentRev so ostree chains r.ref to its own previous commit
	// (fixing ostree log, --depth=5 pruning, and ref^ incremental deltas).
	// Cross-branch dedup with fullBranch is automatic via the SHA256 object store.
	if err := r.Release(CommitOptions{
		Branch:        r.ref,
		ParentBranch:  fullBranch,
		Consume:       true,
		DeferFinalize: true,
	}); err != nil {
		return fmt.Errorf("branch release failed: %w", err)
	}

	return nil
}

// checkImageDir validates that imageDir is a non-empty existing directory.
func checkImageDir(imageDir string) error {
	if imageDir == "" {
		return errors.New("imageDir is empty")
	}
	if !filesystems.DirectoryExists(imageDir) {
		return errors.New("imageDir not found")
	}
	return nil
}

// checkChrootDir validates that chrootDir is a non-empty existing directory.
func checkChrootDir(chrootDir string) error {
	if chrootDir == "" {
		return errors.New("chrootDir is empty")
	}
	if !filesystems.DirectoryExists(chrootDir) {
		return errors.New("chrootDir not found")
	}
	return nil
}
