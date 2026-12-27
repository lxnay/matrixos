package commands

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"

	"matrixos/vector/lib/cgroups"
)

type cgroupOpts struct {
	maxMemGiB       int
	maxCores        int
	coresMultiplier float64
}

type softResourceLimits struct {
	maxProcs  int
	maxMemGiB int
}

type workerCgroupOpts struct {
	poolName         string
	cgroupRoot       string
	parallelism      int
	maxMemGiB        int
	maxCores         int
	coresMultiplier  float64
	capEffectiveCPUs bool
	softFallback     bool
}

// createWorkerCgroups sets up per-worker cgroup v2 resource limits.
// Returns (nil, nil, nil) when no parallel split, explicit cap, or (if
// capEffectiveCPUs is true) container CPU constraint requires a cgroup pool.
// When delegated cgroup v2 is unavailable, it logs a warning and returns soft
// per-worker limits if softFallback is true, or (nil, nil, nil) otherwise.
func createWorkerCgroups(ui *UI, sg *SignalGuard, opts *workerCgroupOpts) (*cgroups.WorkerPool, *softResourceLimits, error) {
	parallelism := max(opts.parallelism, 1)
	hostCPUs := runtime.NumCPU()
	effCPUs := cgroups.EffectiveCPUs(opts.cgroupRoot, "", hostCPUs)
	if parallelism <= 1 && opts.maxMemGiB <= 0 && opts.maxCores <= 0 && (!opts.capEffectiveCPUs || effCPUs >= hostCPUs) {
		return nil, nil, nil
	}

	var si syscall.Sysinfo_t
	if err := syscall.Sysinfo(&si); err != nil {
		return nil, nil, fmt.Errorf("failed to query system memory: %w", err)
	}
	totalBytes := cgroups.EffectiveMemoryBytes(opts.cgroupRoot, "", si.Totalram*uint64(si.Unit))
	if opts.maxMemGiB > 0 {
		configBytes := uint64(opts.maxMemGiB) * 1024 * 1024 * 1024
		if configBytes < totalBytes {
			totalBytes = configBytes
		}
	}
	memPerWorker := totalBytes / uint64(parallelism)
	numCPUs := effCPUs
	if opts.maxCores > 0 && opts.maxCores < numCPUs {
		numCPUs = opts.maxCores
	}
	cpusPerWorker := max(numCPUs/parallelism, 1)

	cgPool, err := cgroups.NewWorkerPool(&cgroups.WorkerPoolOptions{
		PoolName:          opts.poolName,
		Parallelism:       parallelism,
		MemPerWorkerBytes: memPerWorker,
		TotalMemBytes:     totalBytes,
		NumCPUs:           numCPUs,
		CoresMultiplier:   opts.coresMultiplier,
		CgroupRoot:        opts.cgroupRoot,
	})
	if err != nil {
		if errors.Is(err, cgroups.ErrCgroupUnavailable) {
			if opts.softFallback {
				memGiB := max(int(memPerWorker/(1024*1024*1024)), 1)
				ui.PrintErrf(
					"WARNING: rootless cgroup v2 unavailable (%v); falling back to soft limits (%d CPUs, %d GiB RAM per worker).\n",
					err, cpusPerWorker, memGiB,
				)
				return nil, &softResourceLimits{maxProcs: cpusPerWorker, maxMemGiB: memGiB}, nil
			}
			ui.PrintErrf(
				"WARNING: cgroup v2 worker limits unavailable (%v); running without cgroup limits.\n",
				err,
			)
			return nil, nil, nil
		}
		return nil, nil, fmt.Errorf("failed to create worker cgroups: %w", err)
	}

	sg.PushCleanup(cgPool.Close)
	workerWord := "workers"
	if parallelism == 1 {
		workerWord = "worker"
	}
	if opts.coresMultiplier > 0 && opts.coresMultiplier != 1.0 {
		ui.Printf("Worker cgroups: %d %s × %d GiB RAM, %d CPUs each (plus %.1fx oversubscription)\n",
			parallelism, workerWord, memPerWorker/(1024*1024*1024), cpusPerWorker, opts.coresMultiplier)
	} else {
		ui.Printf("Worker cgroups: %d %s × %d GiB RAM, %d CPUs each\n",
			parallelism, workerWord, memPerWorker/(1024*1024*1024), cpusPerWorker)
	}
	return cgPool, nil, nil
}
