package cgroups

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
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

const maxCPUSetIDs = 65536

// parseCPUSet parses Linux cpuset syntax (e.g. "4-7", "0,2,4-6") into sorted,
// deduplicated CPU IDs. Rejects negative numbers, reversed ranges, malformed
// tokens, empty lists, and oversized spans (> maxCPUSetIDs).
func parseCPUSet(raw string) ([]int, bool) {
	var ids []int
	for part := range strings.SplitSeq(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if startStr, endStr, isRange := strings.Cut(part, "-"); isRange {
			start, err1 := strconv.Atoi(startStr)
			end, err2 := strconv.Atoi(endStr)
			if err1 != nil || err2 != nil || start < 0 || end < start {
				return nil, false
			}
			span := end - start
			if span >= maxCPUSetIDs || len(ids) > maxCPUSetIDs-1-span {
				return nil, false
			}
			for id := start; id <= end; id++ {
				ids = append(ids, id)
			}
			continue
		}
		id, err := strconv.Atoi(part)
		if err != nil || id < 0 || len(ids) >= maxCPUSetIDs {
			return nil, false
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, false
	}
	slices.Sort(ids)
	return slices.Compact(ids), true
}

func countCPUSet(raw string) int {
	ids, ok := parseCPUSet(raw)
	if !ok {
		return 0
	}
	return len(ids)
}

// formatCPUSet formats a non-empty sorted slice of CPU IDs into Linux cpuset
// syntax. Contiguous lists always use "lo-hi" (e.g. "0-0", "4-7"); disjoint
// lists emit comma-separated singletons and ranges (e.g. "0,2,4-5").
func formatCPUSet(cpus []int) string {
	if len(cpus) == 0 {
		return ""
	}
	var b strings.Builder
	start, end := cpus[0], cpus[0]
	flush := func(forceRange bool) {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		if forceRange || end > start {
			fmt.Fprintf(&b, "%d-%d", start, end)
		} else {
			fmt.Fprintf(&b, "%d", start)
		}
	}
	for _, id := range cpus[1:] {
		if id == end+1 {
			end = id
			continue
		}
		flush(false)
		start, end = id, id
	}
	flush(b.Len() == 0)
	return b.String()
}

func readFirstCPUSet(dirs []string) ([]int, bool) {
	for _, dir := range dirs {
		if raw, ok := readTrimmedFile(filepath.Join(dir, "cpuset.cpus.effective")); ok {
			if ids, valid := parseCPUSet(raw); valid {
				return ids, true
			}
		}
		if raw, ok := readTrimmedFile(filepath.Join(dir, "cpuset.cpus")); ok {
			if ids, valid := parseCPUSet(raw); valid {
				return ids, true
			}
		}
	}
	return nil, false
}

func syntheticCPUs(n int) []int {
	if n <= 0 {
		return nil
	}
	ids := make([]int, n)
	for i := range n {
		ids[i] = i
	}
	return ids
}

// resolveAvailableCPUs returns the actual CPU IDs available to parentDir by
// walking from parentDir up to cgroupRoot (and falling back to the caller's
// cgroup ancestry). When numCPUs > 0, the list is truncated to numCPUs. If no
// valid cpuset file exists (e.g. synthetic test trees), it returns [0..numCPUs-1].
func resolveAvailableCPUs(parentDir, cgroupRoot, procCgroup string, numCPUs int) []int {
	cleanRoot := filepath.Clean(cgroupRoot)
	var parentAncestors []string
	cur := filepath.Clean(parentDir)
	for {
		parentAncestors = append(parentAncestors, cur)
		if cur == cleanRoot {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur || (!isStrictSubdir(cleanRoot, parent) && parent != cleanRoot) {
			parentAncestors = append(parentAncestors, cleanRoot)
			break
		}
		cur = parent
	}
	ids, ok := readFirstCPUSet(parentAncestors)
	if !ok {
		ids, ok = readFirstCPUSet(cgroupAncestorDirs(cleanRoot, procCgroup))
	}
	if !ok {
		return syntheticCPUs(numCPUs)
	}
	if numCPUs > 0 && len(ids) > numCPUs {
		return ids[:numCPUs]
	}
	return ids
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
