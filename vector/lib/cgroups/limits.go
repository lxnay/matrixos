package cgroups

import (
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// cgroupAncestorDirs returns the cgroup v2 directories governing the current
// process from the innermost directory up to cgroupRoot (inclusive).
// cgroupRoot is always included last so container limits on /sys/fs/cgroup
// (e.g. Docker cgroup: private) are discovered even when the process lives in
// a child slice or /proc/self/cgroup is unreadable.
func cgroupAncestorDirs(cgroupRoot, procCgroup string) []string {
	if cgroupRoot == "" {
		cgroupRoot = defaultCgroupV2Root
	}
	if procCgroup == "" {
		procCgroup = selfCgroupFile
	}
	cleanRoot := filepath.Clean(cgroupRoot)
	var dirs []string
	if rel, err := readSelfCgroupRel(procCgroup); err == nil && rel != "" && rel != "/" {
		cur := filepath.Clean(filepath.Join(cleanRoot, strings.TrimPrefix(rel, "/")))
		for isStrictSubdir(cleanRoot, cur) {
			dirs = append(dirs, cur)
			parent := filepath.Dir(cur)
			if parent == cur {
				break
			}
			cur = parent
		}
	}
	return append(dirs, cleanRoot)
}

func readTrimmedFile(path string) (string, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	s := strings.TrimSpace(string(data))
	if s == "" {
		return "", false
	}
	return s, true
}

// EffectiveMemoryBytes returns the tightest finite cgroup v2 memory.max limit
// across the process's cgroup ancestry, clamped to hostTotalBytes when positive.
// When unconstrained (native rootless/root host), hostTotalBytes is returned
// untouched.
func EffectiveMemoryBytes(cgroupRoot, procCgroup string, hostTotalBytes uint64) uint64 {
	var minLimit uint64
	for _, dir := range cgroupAncestorDirs(cgroupRoot, procCgroup) {
		raw, ok := readTrimmedFile(filepath.Join(dir, "memory.max"))
		if !ok || raw == "max" {
			continue
		}
		v, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || v == 0 {
			continue
		}
		if minLimit == 0 || v < minLimit {
			minLimit = v
		}
	}
	if minLimit > 0 && (hostTotalBytes == 0 || minLimit < hostTotalBytes) {
		return minLimit
	}
	return hostTotalBytes
}

func parseCPUMax(raw string) int {
	fields := strings.Fields(raw)
	if len(fields) != 2 || fields[0] == "max" {
		return 0
	}
	quota, err := strconv.ParseUint(fields[0], 10, 64)
	if err != nil || quota == 0 {
		return 0
	}
	period, err := strconv.ParseUint(fields[1], 10, 64)
	if err != nil || period == 0 {
		return 0
	}
	n := quota / period
	if n < 1 {
		return 1
	}
	if n > uint64(math.MaxInt) {
		return 0
	}
	return int(n)
}

func countCPUSet(raw string) int {
	total := 0
	for part := range strings.SplitSeq(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if startStr, endStr, isRange := strings.Cut(part, "-"); isRange {
			start, err1 := strconv.Atoi(startStr)
			end, err2 := strconv.Atoi(endStr)
			if err1 != nil || err2 != nil || start < 0 || end < start {
				return 0
			}
			span := end - start
			if total > math.MaxInt-1-span {
				return 0
			}
			total += span + 1
			continue
		}
		id, err := strconv.Atoi(part)
		if err != nil || id < 0 || total == math.MaxInt {
			return 0
		}
		total++
	}
	return total
}

// EffectiveCPUs returns the tightest cgroup v2 CPU limit across cpu.max and
// cpuset.cpus.effective (falling back to cpuset.cpus) in the process's cgroup
// ancestry, clamped to hostCPUs when positive. When unconstrained (native
// rootless/root host), hostCPUs is returned untouched.
func EffectiveCPUs(cgroupRoot, procCgroup string, hostCPUs int) int {
	minLimit := 0
	update := func(n int) {
		if n > 0 && (minLimit == 0 || n < minLimit) {
			minLimit = n
		}
	}
	for _, dir := range cgroupAncestorDirs(cgroupRoot, procCgroup) {
		if raw, ok := readTrimmedFile(filepath.Join(dir, "cpu.max")); ok {
			update(parseCPUMax(raw))
		}
		if raw, ok := readTrimmedFile(filepath.Join(dir, "cpuset.cpus.effective")); ok {
			update(countCPUSet(raw))
		} else if raw, ok := readTrimmedFile(filepath.Join(dir, "cpuset.cpus")); ok {
			update(countCPUSet(raw))
		}
	}
	if minLimit > 0 && (hostCPUs <= 0 || minLimit < hostCPUs) {
		return max(minLimit, 1)
	}
	return hostCPUs
}

// CompressorThreads returns the per-worker thread cap for auto-threaded
// compressors (zstd -T0 / xz -T0). It returns 0 when the run is single-worker
// and CPU-unconstrained so callers leave -T0 untouched.
func CompressorThreads(parallelism, itemCount, effCPUs, hostCPUs int) int {
	active := max(parallelism, 1)
	if itemCount > 0 && itemCount < active {
		active = itemCount
	}
	if active <= 1 && (effCPUs <= 0 || (hostCPUs > 0 && effCPUs >= hostCPUs)) {
		return 0
	}
	cpus := effCPUs
	if cpus <= 0 {
		cpus = hostCPUs
	}
	if cpus <= 0 {
		return 0
	}
	return max(cpus/active, 1)
}
