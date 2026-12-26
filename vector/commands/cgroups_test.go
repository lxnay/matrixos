package commands

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
)

func TestCreateWorkerCgroups_SingleUnconstrainedReturnsNil(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "cgroup.subtree_control"), []byte("cpu cpuset memory\n"), 0644); err != nil {
		t.Fatal(err)
	}
	var ui UI
	ui.StartUI()
	var sg SignalGuard

	pool, limits, err := createWorkerCgroups(&ui, &sg, &workerCgroupOpts{
		poolName:         "vector-images",
		cgroupRoot:       root,
		parallelism:      1,
		capEffectiveCPUs: true,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if pool != nil || limits != nil {
		if pool != nil {
			pool.Close()
		}
		t.Fatalf("expected (nil, nil), got pool=%v limits=%v", pool, limits)
	}
}

func TestCreateWorkerCgroups_SingleCPUConstrainedCreatesPool(t *testing.T) {
	if runtime.NumCPU() < 2 {
		t.Skip("requires >= 2 host CPUs to test CPU cap below host count")
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "cgroup.subtree_control"), []byte("cpu cpuset memory\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "cpu.max"), []byte("100000 100000\n"), 0644); err != nil {
		t.Fatal(err)
	}
	var ui UI
	ui.StartUI()
	var sg SignalGuard

	pool, limits, err := createWorkerCgroups(&ui, &sg, &workerCgroupOpts{
		poolName:         "vector-images",
		cgroupRoot:       root,
		parallelism:      1,
		capEffectiveCPUs: true,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if limits != nil {
		t.Fatalf("expected nil soft limits, got %+v", limits)
	}
	if pool == nil {
		t.Fatal("expected non-nil worker pool for CPU-constrained single worker")
	}
	defer pool.Close()

	matches, err := filepath.Glob(filepath.Join(root, "vector-images-*", "worker-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 {
		t.Fatalf("expected 1 worker dir under vector-images-*, got %v", matches)
	}
}

func TestCreateWorkerCgroups_ParallelImagesPool(t *testing.T) {
	const gib = uint64(1024 * 1024 * 1024)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "cgroup.subtree_control"), []byte("cpu cpuset memory\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "memory.max"), []byte("4294967296\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "cpu.max"), []byte("400000 100000\n"), 0644); err != nil {
		t.Fatal(err)
	}
	var ui UI
	ui.StartUI()
	var sg SignalGuard

	pool, limits, err := createWorkerCgroups(&ui, &sg, &workerCgroupOpts{
		poolName:         "vector-images",
		cgroupRoot:       root,
		parallelism:      2,
		capEffectiveCPUs: true,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if limits != nil {
		t.Fatalf("expected nil soft limits, got %+v", limits)
	}
	if pool == nil {
		t.Fatal("expected non-nil worker pool")
	}
	defer pool.Close()

	var si syscall.Sysinfo_t
	if err := syscall.Sysinfo(&si); err != nil {
		t.Fatal(err)
	}
	wantWorkerMem := fmt.Sprintf("%d", min(4*gib, si.Totalram*uint64(si.Unit))/2)
	memFiles, err := filepath.Glob(filepath.Join(root, "vector-images-*", "worker-*", "memory.max"))
	if err != nil {
		t.Fatal(err)
	}
	if len(memFiles) != 2 {
		t.Fatalf("expected 2 worker memory.max files under vector-images-*, got %v", memFiles)
	}
	for _, mf := range memFiles {
		data, err := os.ReadFile(mf)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != wantWorkerMem {
			t.Errorf("%s = %q, want %q", mf, string(data), wantWorkerMem)
		}
	}
}

func TestCreateWorkerCgroups_NoSoftFallbackReturnsNil(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires non-root euid for rootless unavailability path")
	}
	// Force systemd-run lookup failure via empty PATH so delegated cgroup v2
	// cannot fall back to systemd-run (and if the test happens to run in a
	// delegated slice like app.slice, accept a real pool or nil/nil).
	t.Setenv("PATH", "")
	var ui UI
	ui.StartUI()
	var sg SignalGuard

	pool, limits, err := createWorkerCgroups(&ui, &sg, &workerCgroupOpts{
		poolName:         "vector-images",
		parallelism:      2,
		capEffectiveCPUs: true,
		softFallback:     false,
	})
	if err != nil {
		t.Fatalf("expected graceful fallback, got error: %v", err)
	}
	if limits != nil {
		t.Fatalf("expected nil soft limits when softFallback=false, got %+v", limits)
	}
	if pool != nil {
		pool.Close()
	}
}
