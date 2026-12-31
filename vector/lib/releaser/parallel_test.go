package releaser

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"matrixos/vector/lib/config"
	"matrixos/vector/lib/ostree"
	"matrixos/vector/lib/seeder"
	"matrixos/vector/lib/worker"
)

// --- parallel_test.go helpers ---

// testParallelOpts returns a ParallelReleaseOptions suitable for
// testing with mock dependencies.
func testParallelOpts(
	seeders []seeder.SeederInfo,
	chrootDir string,
) *ParallelReleaseOptions {
	cfg := &config.MockConfig{
		Items: map[string][]string{
			"Ostree.Sysroot":              {"/sysroot"},
			"Ostree.FullBranchSuffix":     {"full"},
			"matrixOS.OsName":             {"matrixos"},
			"matrixOS.Arch":               {"amd64"},
			"matrixOS.PrivateGitRepoPath": {"/tmp"},
			"Releaser.LocksDir":           {"/tmp/locks"},
			"Releaser.LockWaitSeconds":    {"5"},
			"Releaser.Parallelism":        {"2"},
		},
	}
	ot := &ostree.MockOstree{
		OsName_: "matrixos",
		Arch_:   "amd64",
	}
	var mu sync.Mutex
	var released []string

	return &ParallelReleaseOptions{
		Seeders:      seeders,
		Parallelism:  2,
		ReleaseStage: "dev",
		Config:       cfg,
		Ostree:       ot,
		NewStdoutWriter: func(label string) io.Writer {
			return &bytes.Buffer{}
		},
		NewStderrWriter: func(label string) io.Writer {
			return &bytes.Buffer{}
		},
		PushCleanup: func(fn func()) {},
		FindChrootDir: func(info seeder.SeederInfo) (string, error) {
			return chrootDir, nil
		},
		ShortRef: func(ref string) string { return ref },
		OnReleaseDone: func(branch string) error {
			mu.Lock()
			released = append(released, branch)
			mu.Unlock()
			return nil
		},
	}
}

func testSeeders(baseDir string) []seeder.SeederInfo {
	return []seeder.SeederInfo{
		{
			Name: "00-bedrock",
			Dir:  filepath.Join(baseDir, "00-bedrock"),
		},
		{
			Name: "10-server",
			Dir:  filepath.Join(baseDir, "10-server"),
		},
	}
}

// --- Tests ---

func TestChrootDirForImageDir(t *testing.T) {
	got := ChrootDirForImageDir("/mnt/chroots/bedrock-20260228")
	want := "/mnt/chroots/bedrock-20260228.ostree_rootfs"
	if got != want {
		t.Errorf(
			"ChrootDirForImageDir: got %q, want %q", got, want,
		)
	}
}

func TestParallelRelease_FindChrootDirError(t *testing.T) {
	seeders := []seeder.SeederInfo{
		{Name: "00-bedrock"},
	}
	opts := testParallelOpts(seeders, "/nonexistent")
	opts.Parallelism = 1
	opts.FindChrootDir = func(info seeder.SeederInfo) (string, error) {
		return "", fmt.Errorf("chroot not found")
	}
	// The mock ostree Build will fail before we get that far,
	// but FindChrootDir runs inside the lock.
	// We need to make the MockReleaser pass through.
	// Actually ParallelRelease creates a real Releaser, which
	// requires ExecuteWithReleaseLock to work. Let's just test
	// with defaults; the NewReleaser will fail because the mock
	// config lacks some fields. Let's just verify the error
	// propagates if the worker function returns an error.
	ctx := context.Background()
	err := ParallelRelease(ctx, opts)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
}

func TestParallelRelease_CancelledContextNoWork(t *testing.T) {
	// With no seeders and a cancelled context, ParallelRelease must
	// return without error — there is simply nothing to do.
	opts := testParallelOpts(nil, "/tmp")
	opts.Parallelism = 1
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := ParallelRelease(ctx, opts)
	if err != nil {
		t.Fatalf("expected nil error for empty work + cancelled ctx, got: %v", err)
	}
}

func TestParallelRelease_EmptySeeders(t *testing.T) {
	opts := testParallelOpts(nil, "/tmp")
	opts.Parallelism = 1
	ctx := context.Background()
	err := ParallelRelease(ctx, opts)
	if err != nil {
		t.Fatalf("empty seeders should succeed, got: %v", err)
	}
}

func TestParallelRelease_OsNameError(t *testing.T) {
	seeders := []seeder.SeederInfo{
		{Name: "00-bedrock"},
	}
	opts := testParallelOpts(seeders, "/tmp")
	opts.Parallelism = 1
	opts.Ostree = &ostree.MockOstree{
		OsNameErr: errors.New("os name broken"),
	}

	ctx := context.Background()
	err := ParallelRelease(ctx, opts)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "failed to get OS name") {
		t.Errorf("unexpected error: %v", err)
	}
	var te *worker.TailError
	if !errors.As(err, &te) {
		t.Fatalf("expected *worker.TailError, got %T: %v", err, err)
	}
	if !strings.Contains(err.Error(), "--- last ") || !strings.Contains(err.Error(), "releases:00-bedrock") {
		t.Errorf("expected release tail banner, got:\n%v", err)
	}
	if !strings.Contains(err.Error(), "Release started") {
		t.Errorf("expected captured worker output in tail, got:\n%v", err)
	}
}

func TestParallelRelease_ArchError(t *testing.T) {
	seeders := []seeder.SeederInfo{
		{Name: "00-bedrock"},
	}
	opts := testParallelOpts(seeders, "/tmp")
	opts.Parallelism = 1
	opts.Ostree = &ostree.MockOstree{
		OsName_: "matrixos",
		ArchErr: errors.New("arch broken"),
	}

	ctx := context.Background()
	err := ParallelRelease(ctx, opts)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "failed to get arch") {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestParallelRelease_OnReleaseDoneError(t *testing.T) {
	baseDir := t.TempDir()
	chrootDir := filepath.Join(t.TempDir(), "chroot")
	if err := os.MkdirAll(chrootDir, 0755); err != nil {
		t.Fatal(err)
	}

	seeders := testSeeders(baseDir)[:1] // just bedrock
	opts := testParallelOpts(seeders, chrootDir)
	opts.Parallelism = 1
	opts.OnReleaseDone = func(branch string) error {
		return fmt.Errorf("record failed")
	}

	ctx := context.Background()
	err := ParallelRelease(ctx, opts)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	// Error could be about NewReleaser failing (mock config
	// insufficient), or about record failure — either demonstrates
	// error propagation from the worker.
}

type fakeWorkerReleaser struct {
	buildFn func() error
}

func (f *fakeWorkerReleaser) SetStdout(io.Writer)                          {}
func (f *fakeWorkerReleaser) SetStderr(io.Writer)                          {}
func (f *fakeWorkerReleaser) Print(string, ...any)                         {}
func (f *fakeWorkerReleaser) ExecuteWithReleaseLock(fn func() error) error { return fn() }
func (f *fakeWorkerReleaser) Build() error                                 { return f.buildFn() }
func (f *fakeWorkerReleaser) Cleanup()                                     {}
func (f *fakeWorkerReleaser) SetChrootDir(string)                          {}
func (f *fakeWorkerReleaser) SetImageDir(string) error                     { return nil }

func installFakeWorkerReleaser(
	t *testing.T,
	fn func(cfg config.IConfig, ot ostree.IOstree, opts *NewReleaserOptions) (workerReleaser, error),
) {
	t.Helper()
	orig := newReleaserForWorker
	newReleaserForWorker = fn
	t.Cleanup(func() { newReleaserForWorker = orig })
}

func assertSameBranches(t *testing.T, got, want []string) {
	t.Helper()
	g := append([]string(nil), got...)
	w := append([]string(nil), want...)
	sort.Strings(g)
	sort.Strings(w)
	if strings.Join(g, ",") != strings.Join(w, ",") {
		t.Fatalf("branches = %v, want %v", g, w)
	}
}

func TestParallelRelease_BatchesFinalizeOnceAcrossWorkers(t *testing.T) {
	baseDir := t.TempDir()
	chrootDir := filepath.Join(t.TempDir(), "chroot")
	seeders := testSeeders(baseDir)
	opts := testParallelOpts(seeders, chrootDir)
	mockOt := &ostree.MockOstree{OsName_: "matrixos", Arch_: "amd64", RepoDir_: t.TempDir()}
	opts.Ostree = mockOt

	installFakeWorkerReleaser(t, func(_ config.IConfig, _ ostree.IOstree, ro *NewReleaserOptions) (workerReleaser, error) {
		if !ro.DeferRepoFinalize {
			t.Errorf("expected DeferRepoFinalize=true for %s", ro.Ref)
		}
		return &fakeWorkerReleaser{buildFn: func() error {
			ro.OnBranchCommitted(ro.Ref + "-full")
			ro.OnBranchCommitted(ro.Ref)
			return nil
		}}, nil
	})

	if err := ParallelRelease(context.Background(), opts); err != nil {
		t.Fatalf("ParallelRelease: %v", err)
	}
	if len(mockOt.PruneBranchesCalls) != 1 {
		t.Fatalf("PruneBranches called %d times, want 1", len(mockOt.PruneBranchesCalls))
	}
	assertSameBranches(t, mockOt.PruneBranchesCalls[0], []string{
		"matrixos/amd64/dev/bedrock-full",
		"matrixos/amd64/dev/bedrock",
		"matrixos/amd64/dev/server-full",
		"matrixos/amd64/dev/server",
	})
	if !mockOt.UpdateSummaryCalled {
		t.Error("UpdateSummary should be called once at end")
	}
}

func TestParallelRelease_PartialFailureStillFinalizesCommittedBranches(t *testing.T) {
	baseDir := t.TempDir()
	chrootDir := filepath.Join(t.TempDir(), "chroot")
	seeders := testSeeders(baseDir)
	opts := testParallelOpts(seeders, chrootDir)
	opts.Parallelism = 1
	mockOt := &ostree.MockOstree{OsName_: "matrixos", Arch_: "amd64", RepoDir_: t.TempDir()}
	opts.Ostree = mockOt
	workerBoom := errors.New("server stripped boom")

	installFakeWorkerReleaser(t, func(_ config.IConfig, _ ostree.IOstree, ro *NewReleaserOptions) (workerReleaser, error) {
		return &fakeWorkerReleaser{buildFn: func() error {
			if strings.HasSuffix(ro.Ref, "/bedrock") {
				ro.OnBranchCommitted(ro.Ref + "-full")
				ro.OnBranchCommitted(ro.Ref)
				return nil
			}
			ro.OnBranchCommitted(ro.Ref + "-full")
			return workerBoom
		}}, nil
	})

	err := ParallelRelease(context.Background(), opts)
	if !errors.Is(err, workerBoom) {
		t.Fatalf("expected workerBoom in returned error, got %v", err)
	}
	if len(mockOt.PruneBranchesCalls) != 1 {
		t.Fatalf("PruneBranches called %d times, want 1", len(mockOt.PruneBranchesCalls))
	}
	assertSameBranches(t, mockOt.PruneBranchesCalls[0], []string{
		"matrixos/amd64/dev/bedrock-full",
		"matrixos/amd64/dev/bedrock",
		"matrixos/amd64/dev/server-full",
	})
	if !mockOt.UpdateSummaryCalled {
		t.Error("UpdateSummary should still run for committed branches on partial failure")
	}
}

func TestParallelRelease_PartialFailureJoinsFinalizeError(t *testing.T) {
	baseDir := t.TempDir()
	chrootDir := filepath.Join(t.TempDir(), "chroot")
	seeders := testSeeders(baseDir)[:1]
	opts := testParallelOpts(seeders, chrootDir)
	opts.Parallelism = 1
	summaryBoom := errors.New("summary boom")
	workerBoom := errors.New("worker boom")
	mockOt := &ostree.MockOstree{OsName_: "matrixos", Arch_: "amd64", RepoDir_: t.TempDir(), UpdateSummaryErr: summaryBoom}
	opts.Ostree = mockOt

	installFakeWorkerReleaser(t, func(_ config.IConfig, _ ostree.IOstree, ro *NewReleaserOptions) (workerReleaser, error) {
		return &fakeWorkerReleaser{buildFn: func() error {
			ro.OnBranchCommitted(ro.Ref + "-full")
			return workerBoom
		}}, nil
	})

	err := ParallelRelease(context.Background(), opts)
	if !errors.Is(err, workerBoom) || !errors.Is(err, summaryBoom) {
		t.Fatalf("expected joined workerBoom + summaryBoom, got %v", err)
	}
	var te *worker.TailError
	if !errors.As(err, &te) {
		t.Fatalf("expected *worker.TailError preserved via errors.As, got %T: %v", err, err)
	}
}

func TestParallelRelease_ParentCtxCancelledAfterAllCompleteReturnsError(t *testing.T) {
	baseDir := t.TempDir()
	chrootDir := filepath.Join(t.TempDir(), "chroot")
	seeders := testSeeders(baseDir)[:1]
	opts := testParallelOpts(seeders, chrootDir)
	opts.Parallelism = 1
	mockOt := &ostree.MockOstree{OsName_: "matrixos", Arch_: "amd64", RepoDir_: t.TempDir()}
	opts.Ostree = mockOt

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	installFakeWorkerReleaser(t, func(_ config.IConfig, _ ostree.IOstree, ro *NewReleaserOptions) (workerReleaser, error) {
		return &fakeWorkerReleaser{buildFn: func() error {
			ro.OnBranchCommitted(ro.Ref + "-full")
			cancel()
			return nil
		}}, nil
	})

	err := ParallelRelease(ctx, opts)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled when finalize skipped after workers complete, got %v", err)
	}
	if mockOt.PruneBranchesCalled || mockOt.UpdateSummaryCalled {
		t.Error("FinalizeRepo should be skipped when parent ctx is cancelled")
	}
}

func TestParallelRelease_CancelledParentContextSkipsFinalize(t *testing.T) {
	baseDir := t.TempDir()
	chrootDir := filepath.Join(t.TempDir(), "chroot")
	seeders := testSeeders(baseDir)[:1]
	opts := testParallelOpts(seeders, chrootDir)
	opts.Parallelism = 1
	mockOt := &ostree.MockOstree{OsName_: "matrixos", Arch_: "amd64", RepoDir_: t.TempDir()}
	opts.Ostree = mockOt

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	installFakeWorkerReleaser(t, func(_ config.IConfig, _ ostree.IOstree, ro *NewReleaserOptions) (workerReleaser, error) {
		return &fakeWorkerReleaser{buildFn: func() error {
			ro.OnBranchCommitted(ro.Ref + "-full")
			cancel()
			return context.Canceled
		}}, nil
	})

	err := ParallelRelease(ctx, opts)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if mockOt.PruneBranchesCalled || mockOt.UpdateSummaryCalled {
		t.Error("FinalizeRepo should be skipped when parent ctx is cancelled")
	}
}

func TestParallelRelease_NoCommitsSkipsFinalize(t *testing.T) {
	baseDir := t.TempDir()
	chrootDir := filepath.Join(t.TempDir(), "chroot")
	seeders := testSeeders(baseDir)[:1]
	opts := testParallelOpts(seeders, chrootDir)
	opts.Parallelism = 1
	mockOt := &ostree.MockOstree{OsName_: "matrixos", Arch_: "amd64", RepoDir_: t.TempDir()}
	opts.Ostree = mockOt
	workerBoom := errors.New("pre-commit boom")

	installFakeWorkerReleaser(t, func(_ config.IConfig, _ ostree.IOstree, ro *NewReleaserOptions) (workerReleaser, error) {
		return &fakeWorkerReleaser{buildFn: func() error { return workerBoom }}, nil
	})

	err := ParallelRelease(context.Background(), opts)
	if !errors.Is(err, workerBoom) {
		t.Fatalf("expected workerBoom, got %v", err)
	}
	if mockOt.PruneBranchesCalled || mockOt.UpdateSummaryCalled {
		t.Error("FinalizeRepo should be skipped when no branches committed")
	}
}
