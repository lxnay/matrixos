// Package cgroups provides helpers for managing cgroup v2 hierarchies,
// primarily for memory-limiting parallel worker processes.
package cgroups

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"matrixos/vector/lib/runner"
)

const (
	cpuPeriod         = 100000
	defaultPoolPrefix = "vector-seeds"
)

// ErrCgroupUnavailable is returned when rootless delegated cgroup v2 cannot be
// established on the current host or session. Callers may degrade gracefully
// to soft resource limits.
var ErrCgroupUnavailable = errors.New("cgroups: delegated cgroup v2 unavailable")

var (
	defaultCgroupV2Root    = "/sys/fs/cgroup"
	poolSeq                atomic.Uint64
	getEuid                = os.Geteuid
	selfCgroupFile         = "/proc/self/cgroup"
	systemdRunBin          = "systemd-run"
	scopeStartTimeout      = 10 * time.Second
	scopeStopTimeout       = 2 * time.Second
	cgroupRemoveFunc       = os.Remove
	cgroupRemoveMaxRetries = 10
	cgroupRemoveRetryDelay = 25 * time.Millisecond
)

// scopeHolder tracks the transient delegated systemd user scope used when
// running rootless. Closing stdin allows the holder shell to exit cleanly.
type scopeHolder struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	initDir string
	done    chan struct{}
}

func (sh *scopeHolder) stop() {
	if sh == nil {
		return
	}
	if sh.stdin != nil {
		_ = sh.stdin.Close()
		sh.stdin = nil
	}
	if sh.done != nil {
		select {
		case <-sh.done:
		case <-time.After(scopeStopTimeout):
			if sh.cmd != nil && sh.cmd.Process != nil {
				_ = sh.cmd.Process.Kill()
			}
			<-sh.done
		}
	}
	if sh.initDir != "" {
		_ = removeCgroupDir(sh.initDir, true)
		sh.initDir = ""
	}
}

// workerCgroup holds the state for a single per-worker cgroup.
type workerCgroup struct {
	dir string
	fd  int
}

// WorkerPool manages a set of per-worker cgroups with memory limits.
// A nil *WorkerPool is safe to call methods on (no-op).
type WorkerPool struct {
	mu        sync.RWMutex
	parentDir string
	workers   []*workerCgroup
	staleDirs []string
	opts      *WorkerPoolOptions
	cpus      []int
	useCpuset bool
	scope     *scopeHolder
}

// WorkerPoolOptions contains the resource limits for a worker pool.
type WorkerPoolOptions struct {
	Parallelism       int
	MemPerWorkerBytes uint64
	// TotalMemBytes is the actual total memory budget.  Used by
	// BoostWorker to give a sole worker full resources without the
	// lossy MemPerWorkerBytes * Parallelism round-trip.
	TotalMemBytes uint64
	NumCPUs       int
	// CoresMultiplier scales the number of CPU cores assigned to each
	// worker's cpuset.  Values > 1.0 cause overlapping ranges (cores
	// shared between workers); values < 1.0 reduce each worker's
	// slice.  Defaults to 1.0 (strict partition, no overlap).
	CoresMultiplier float64
	// PoolName sets the cgroup parent directory/unit prefix (default: "vector-seeds").
	PoolName string
	// CgroupRoot overrides the cgroup v2 mount point (default: /sys/fs/cgroup).
	// Useful for testing with a fake cgroup tree.
	CgroupRoot string
}

func (o *WorkerPoolOptions) poolPrefix() string {
	if o.PoolName != "" {
		return o.PoolName
	}
	return defaultPoolPrefix
}

// cgroupRoot returns the effective cgroup v2 mount point.
func (o *WorkerPoolOptions) cgroupRoot() string {
	if o.CgroupRoot != "" {
		return o.CgroupRoot
	}
	return defaultCgroupV2Root
}

// NewWorkerPool creates a cgroup v2 hierarchy for parallel workers,
// each limited to the specified memory and CPU slice.
func NewWorkerPool(opts *WorkerPoolOptions) (*WorkerPool, error) {
	if opts == nil {
		return nil, fmt.Errorf("cgroups: options must not be nil")
	}
	if opts.Parallelism < 1 {
		return nil, fmt.Errorf("cgroups: parallelism must be >= 1, got %d", opts.Parallelism)
	}
	if opts.NumCPUs < 1 {
		return nil, fmt.Errorf("cgroups: numCPUs must be >= 1, got %d", opts.NumCPUs)
	}
	if opts.TotalMemBytes == 0 {
		return nil, fmt.Errorf("cgroups: TotalMemBytes must be set")
	}
	if opts.MemPerWorkerBytes == 0 {
		return nil, fmt.Errorf("cgroups: MemPerWorkerBytes must be > 0")
	}

	root := filepath.Clean(opts.cgroupRoot())

	// Verify cgroup v2 is available.
	subCtl := filepath.Join(root, "cgroup.subtree_control")
	if _, err := os.Stat(subCtl); err != nil {
		if opts.CgroupRoot == "" && (getEuid() != 0 || runner.InUserNS()) {
			return nil, fmt.Errorf("%w: %s not available: %v", ErrCgroupUnavailable, subCtl, err)
		}
		return nil, fmt.Errorf("cgroups: cgroup v2 not available (%s): %w", subCtl, err)
	}

	var parentDir string
	var scope *scopeHolder
	poolPrefix := opts.poolPrefix()
	rootless := opts.CgroupRoot == "" && getEuid() != 0
	inUserNS := opts.CgroupRoot == "" && !rootless && runner.InUserNS()
	delegated := rootless || inUserNS
	if inUserNS {
		if dir, ok := tryDelegatedParentFromSelf(root, poolPrefix); ok {
			parentDir = dir
		} else {
			return nil, fmt.Errorf("%w: running inside a user namespace without delegated host cgroup root", ErrCgroupUnavailable)
		}
	} else if rootless {
		var err error
		parentDir, scope, err = createRootlessParentCgroup(root, poolPrefix)
		if err != nil {
			return nil, err
		}
	} else {
		// Try to enable controllers on the root cgroup so they are
		// available for delegation into our child hierarchy.  This is
		// best-effort — the root may already have them, or we may lack
		// permission, both of which are fine.
		enableRootControllers(subCtl)

		parentDir = filepath.Join(root, fmt.Sprintf("%s-%d-%d", poolPrefix, os.Getpid(), poolSeq.Add(1)))
		if err := os.Mkdir(parentDir, 0755); err != nil {
			if opts.CgroupRoot == "" && errors.Is(err, os.ErrPermission) {
				return nil, fmt.Errorf("%w: cannot create parent dir %s: %v", ErrCgroupUnavailable, parentDir, err)
			}
			return nil, fmt.Errorf("cgroups: failed to create parent dir %s: %w", parentDir, err)
		}
	}

	optsCopy := *opts
	cpus := resolveAvailableCPUs(parentDir, root, selfCgroupFile, optsCopy.NumCPUs)
	if len(cpus) > 0 && len(cpus) < optsCopy.NumCPUs {
		optsCopy.NumCPUs = len(cpus)
	}

	useCpuset, err := enableControllers(parentDir, &optsCopy)
	if err != nil {
		scope.stop()
		removeCgroupDir(parentDir, false)
		if delegated {
			return nil, fmt.Errorf("%w: %v", ErrCgroupUnavailable, err)
		}
		return nil, err
	}

	pool := &WorkerPool{
		parentDir: parentDir,
		opts:      &optsCopy,
		cpus:      cpus,
		useCpuset: useCpuset,
		scope:     scope,
	}
	for i := range optsCopy.Parallelism {
		wc, err := createWorkerCgroup(parentDir, i, &optsCopy, useCpuset, cpus)
		if err != nil {
			pool.Close()
			if delegated {
				return nil, fmt.Errorf("%w: %v", ErrCgroupUnavailable, err)
			}
			return nil, err
		}
		pool.workers = append(pool.workers, wc)
	}

	return pool, nil
}

// readSelfCgroupRel reads the caller's unified cgroup v2 relative path from
// /proc/self/cgroup (the "0::<path>" line).
func readSelfCgroupRel(procPath string) (string, error) {
	data, err := os.ReadFile(procPath)
	if err != nil {
		return "", err
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if after, ok := strings.CutPrefix(line, "0::"); ok {
			return strings.TrimSpace(after), nil
		}
	}
	return "", errors.New("no unified cgroup v2 entry in /proc/self/cgroup")
}

// commonAncestorCgroup returns the deepest common ancestor directory of a and b.
func commonAncestorCgroup(a, b string) string {
	cleanA := filepath.Clean(a)
	cleanB := filepath.Clean(b)
	for {
		if cleanA == cleanB {
			return cleanA
		}
		if strings.HasPrefix(cleanB, cleanA+"/") || (cleanA == "/" && strings.HasPrefix(cleanB, "/")) {
			return cleanA
		}
		parent := filepath.Dir(cleanA)
		if parent == cleanA {
			return cleanA
		}
		cleanA = parent
	}
}

// isWritableFile checks whether path exists and can be opened for writing.
func isWritableFile(path string) bool {
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

// isStrictSubdir reports whether target lies strictly underneath cleanRoot.
func isStrictSubdir(cleanRoot, target string) bool {
	cleanTarget := filepath.Clean(target)
	rel, err := filepath.Rel(cleanRoot, cleanTarget)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, "../")
}

// limitedBuffer caps captured bytes so a noisy child process cannot cause
// unbounded memory growth while we still drain the pipe to avoid backpressure.
type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	rem := b.max - b.buf.Len()
	if rem > 0 {
		if len(p) > rem {
			_, _ = b.buf.Write(p[:rem])
		} else {
			_, _ = b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *limitedBuffer) String() string {
	return b.buf.String()
}

// startScopeHolder spawns systemd-run --user --scope -p Delegate=yes with
// positional parameters (no shell interpolation) and waits up to
// scopeStartTimeout for the holder shell to report its scope directory.
func startScopeHolder(runPath, root, procFile, poolPrefix string) (*scopeHolder, string, error) {
	unitName := fmt.Sprintf("%s-%d-%d", poolPrefix, os.Getpid(), poolSeq.Add(1))
	// Use "0" (cgroup v2's self-PID token) rather than "$$" because systemd-run
	// interprets "$$" in unit command arguments as a specifier escape for literal "$".
	const holderScript = `cg="$1$(awk '/^0::/{sub(/^0::/,""); print}' "$2")"; mkdir -p "$cg/init" && echo 0 > "$cg/init/cgroup.procs" && printf '%s\n' "$cg" && read _`
	cmd := exec.Command(
		runPath, "--user", "--scope", "--quiet",
		"--unit="+unitName, "-p", "Delegate=yes",
		"--", "/bin/sh", "-c", holderScript, "_", root, procFile,
	)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, "", fmt.Errorf("%w: stdin pipe: %v", ErrCgroupUnavailable, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, "", fmt.Errorf("%w: stdout pipe: %v", ErrCgroupUnavailable, err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, "", fmt.Errorf("%w: stderr pipe: %v", ErrCgroupUnavailable, err)
	}
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		return nil, "", fmt.Errorf("%w: failed to start delegated scope: %v", ErrCgroupUnavailable, err)
	}

	firstLine := make(chan string, 1)
	stderrBuf := &limitedBuffer{max: 4096}
	var ioWG sync.WaitGroup
	ioWG.Add(2)
	go func() {
		defer ioWG.Done()
		r := bufio.NewReader(stdout)
		line, _ := r.ReadString('\n')
		firstLine <- strings.TrimSpace(line)
		_, _ = io.Copy(io.Discard, r)
	}()
	go func() {
		defer ioWG.Done()
		_, _ = io.Copy(stderrBuf, stderr)
	}()

	done := make(chan struct{})
	go func() {
		ioWG.Wait()
		_ = cmd.Wait()
		close(done)
	}()

	sh := &scopeHolder{cmd: cmd, stdin: stdin, done: done}
	var scopeDir string
	select {
	case scopeDir = <-firstLine:
	case <-time.After(scopeStartTimeout):
		sh.stop()
		return nil, "", fmt.Errorf("%w: timed out waiting for delegated scope", ErrCgroupUnavailable)
	}
	if scopeDir == "" {
		sh.stop()
		msg := strings.TrimSpace(stderrBuf.String())
		if msg == "" {
			msg = "empty scope path"
		}
		return nil, "", fmt.Errorf("%w: %s", ErrCgroupUnavailable, msg)
	}
	return sh, scopeDir, nil
}

// hasCgroupController reports whether the space-separated controller list at
// path contains want.
func hasCgroupController(path, want string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for field := range strings.FieldsSeq(string(data)) {
		if field == want {
			return true
		}
	}
	return false
}

func hasRequiredCgroupControllers(path string) bool {
	return hasCgroupController(path, "memory") &&
		(hasCgroupController(path, "cpu") || hasCgroupController(path, "cpuset"))
}

// tryDirectDelegatedParentCgroup supports container environments (such as
// dev/docker/) where the entrypoint already delegated a cgroup v2 parent
// (e.g. /sys/fs/cgroup/builder.slice) and placed the caller in a child leaf
// scope (e.g. builder.slice/session.scope) without systemd-run.
func tryDirectDelegatedParentCgroup(root, callerDir, poolPrefix string) (string, bool) {
	if !isStrictSubdir(root, callerDir) {
		return "", false
	}
	delegatedBase := filepath.Dir(callerDir)
	if !isStrictSubdir(root, delegatedBase) {
		return "", false
	}
	if !isWritableFile(filepath.Join(delegatedBase, "cgroup.procs")) {
		return "", false
	}
	if !hasRequiredCgroupControllers(filepath.Join(delegatedBase, "cgroup.controllers")) {
		return "", false
	}
	enableRootControllers(filepath.Join(delegatedBase, "cgroup.subtree_control"))

	parentDir := filepath.Join(delegatedBase, fmt.Sprintf("%s-%d-%d", poolPrefix, os.Getpid(), poolSeq.Add(1)))
	if err := os.Mkdir(parentDir, 0755); err != nil {
		return "", false
	}
	// On real kernel cgroupfs, mkdir populates parentDir/cgroup.controllers.
	// If present and missing required controllers, clean up and fall back.
	parentCtls := filepath.Join(parentDir, "cgroup.controllers")
	if _, err := os.Stat(parentCtls); err == nil && !hasRequiredCgroupControllers(parentCtls) {
		_ = removeCgroupDir(parentDir, false)
		return "", false
	}
	return parentDir, true
}

func resolveSelfCgroupDir(root string) (string, error) {
	if _, err := os.Stat(filepath.Join(root, "cgroup.controllers")); err != nil {
		return "", fmt.Errorf("cgroup.controllers missing: %v", err)
	}
	callerRel, err := readSelfCgroupRel(selfCgroupFile)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, filepath.FromSlash(callerRel)), nil
}

func tryDelegatedParentFromSelf(root, poolPrefix string) (string, bool) {
	callerDir, err := resolveSelfCgroupDir(root)
	if err != nil {
		return "", false
	}
	return tryDirectDelegatedParentCgroup(root, callerDir, poolPrefix)
}

// createRootlessParentCgroup first tries a directly delegated parent cgroup
// (e.g. inside containers without systemd), then falls back to spawning a
// transient delegated systemd user scope whose holder moves into <scope>/init.
func createRootlessParentCgroup(root, poolPrefix string) (string, *scopeHolder, error) {
	callerDir, err := resolveSelfCgroupDir(root)
	if err != nil {
		return "", nil, fmt.Errorf("%w: %v", ErrCgroupUnavailable, err)
	}
	if parentDir, ok := tryDirectDelegatedParentCgroup(root, callerDir, poolPrefix); ok {
		return parentDir, nil, nil
	}

	runPath, err := exec.LookPath(systemdRunBin)
	if err != nil {
		return "", nil, fmt.Errorf("%w: %s not found: %v", ErrCgroupUnavailable, systemdRunBin, err)
	}

	sh, scopeDir, err := startScopeHolder(runPath, root, selfCgroupFile, poolPrefix)
	if err != nil {
		return "", nil, err
	}
	scopeDir = filepath.Clean(scopeDir)
	if !isStrictSubdir(root, scopeDir) {
		sh.stop()
		return "", nil, fmt.Errorf("%w: invalid scope dir %q outside %q", ErrCgroupUnavailable, scopeDir, root)
	}
	sh.initDir = filepath.Join(scopeDir, "init")

	ancestor := commonAncestorCgroup(callerDir, scopeDir)
	if !isWritableFile(filepath.Join(ancestor, "cgroup.procs")) {
		sh.stop()
		_ = removeCgroupDir(scopeDir, false)
		return "", nil, fmt.Errorf(
			"%w: common ancestor %s/cgroup.procs is not writable",
			ErrCgroupUnavailable, ancestor,
		)
	}
	return scopeDir, sh, nil
}

// enableControllers enables cgroup v2 controllers on the parent directory.
// memory is always required.  cpuset is preferred for CPU pinning; cpu
// bandwidth throttling (cpu.max) is only enabled as a fallback.
func enableControllers(parentDir string, opts *WorkerPoolOptions) (useCpuset bool, _ error) {
	ctl := filepath.Join(parentDir, "cgroup.subtree_control")
	if err := os.WriteFile(ctl, []byte("+memory"), 0644); err != nil {
		return useCpuset, fmt.Errorf("cgroups: failed to enable memory controller: %w", err)
	}

	useCpuset = false
	cpusPerWorker := opts.NumCPUs / opts.Parallelism
	if cpusPerWorker >= 1 {
		cpusetErr := os.WriteFile(ctl, []byte("+cpuset"), 0644)
		if cpusetErr == nil {
			useCpuset = true
		} else {
			fmt.Fprintf(
				os.Stderr,
				"WARNING: cpuset controller not available, falling back to cpu bandwidth throttling: %v\n",
				cpusetErr,
			)
		}
	}

	if !useCpuset {
		// cpuset not available — fall back to cpu bandwidth throttling.
		if err := os.WriteFile(ctl, []byte("+cpu"), 0644); err != nil {
			return false, fmt.Errorf("cgroups: failed to enable cpu controller: %w", err)
		}
	}
	return useCpuset, nil
}

// enableRootControllers tries to enable memory, cpu, and cpuset on the
// root cgroup's subtree_control.  Each write is independent and
// best-effort — failures are silently ignored (the controller may
// already be enabled, or we may lack permission).
func enableRootControllers(subtreeControlPath string) {
	for _, ctl := range []string{"+memory", "+cpu", "+cpuset"} {
		_ = os.WriteFile(subtreeControlPath, []byte(ctl), 0644)
	}
}

// createWorkerCgroup creates a single worker cgroup directory with
// memory, cpu, and optional cpuset limits, and returns an open fd.
func createWorkerCgroup(parentDir string, index int, opts *WorkerPoolOptions, useCpuset bool, availCPUs []int) (*workerCgroup, error) {
	dir := filepath.Join(parentDir, fmt.Sprintf("worker-%d", index))
	if err := os.Mkdir(dir, 0755); err != nil {
		return nil, fmt.Errorf("cgroups: failed to create worker-%d dir: %w", index, err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(dir)
		}
	}()

	if err := writeMemoryLimit(dir, index, opts.MemPerWorkerBytes); err != nil {
		return nil, err
	}
	if useCpuset {
		// cpuset pins workers to specific cores, which already limits
		// CPU usage and provides cache locality.  cpu.max bandwidth
		// throttling is only needed as a fallback.
		if err := writeCpusetPinningForCPUs(dir, index, opts, availCPUs); err != nil {
			return nil, err
		}
	} else {
		if err := writeCPUQuota(dir, index, opts); err != nil {
			return nil, err
		}
	}

	fd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("cgroups: failed to open worker-%d cgroup fd: %w", index, err)
	}
	ok = true
	return &workerCgroup{dir: dir, fd: fd}, nil
}

func writeMemoryLimit(dir string, index int, memBytes uint64) error {
	path := filepath.Join(dir, "memory.max")
	if err := os.WriteFile(path, fmt.Appendf(nil, "%d", memBytes), 0644); err != nil {
		return fmt.Errorf("cgroups: failed to write memory.max for worker-%d: %w", index, err)
	}
	return nil
}

func writeCPUQuotaValue(dir string, index, cpuQuota int, suffix string) error {
	path := filepath.Join(dir, "cpu.max")
	if err := os.WriteFile(path, fmt.Appendf(nil, "%d %d", cpuQuota, cpuPeriod), 0644); err != nil {
		return fmt.Errorf("cgroups: failed to write cpu.max%s for worker-%d: %w", suffix, index, err)
	}
	return nil
}

func writeCPUQuota(dir string, index int, opts *WorkerPoolOptions) error {
	// CPU bandwidth limit via cpu.max: "$MAX $PERIOD" in µs.
	// e.g. 4 CPUs → "400000 100000" (400ms of CPU time per 100ms).
	// Supports fractional CPUs (e.g. 12 CPUs / 5 workers = 240000).
	cpuQuota := max(opts.NumCPUs*cpuPeriod/opts.Parallelism, cpuPeriod)
	return writeCPUQuotaValue(dir, index, cpuQuota, "")
}

func writeCpusetList(dir string, index int, cpus []int, suffix string) error {
	path := filepath.Join(dir, "cpuset.cpus")
	if err := os.WriteFile(path, []byte(formatCPUSet(cpus)), 0644); err != nil {
		return fmt.Errorf("cgroups: failed to write cpuset.cpus%s for worker-%d: %w", suffix, index, err)
	}
	return nil
}

func writeCpusetPinning(dir string, index int, opts *WorkerPoolOptions) error {
	return writeCpusetPinningForCPUs(dir, index, opts, nil)
}

func writeCpusetPinningForCPUs(dir string, index int, opts *WorkerPoolOptions, availCPUs []int) error {
	if len(availCPUs) == 0 {
		availCPUs = syntheticCPUs(opts.NumCPUs)
	}
	numCPUs := len(availCPUs)

	// Base cores per worker (strict partition).
	baseCPUs := numCPUs / opts.Parallelism
	extraCPUs := numCPUs % opts.Parallelism

	// Apply the multiplier and clamp to total available cores.
	multiplier := opts.CoresMultiplier
	if multiplier <= 0 {
		multiplier = 1.0
	}
	baseForWorker := baseCPUs
	if index < extraCPUs {
		baseForWorker++
	}

	effective := min(
		max(int(math.Round(float64(baseForWorker)*multiplier)), 1),
		numCPUs,
	)

	// Compute the start position from strict partitioning, then centre
	// the (potentially wider) range around it.
	strictStart := index*baseCPUs + min(index, extraCPUs)
	strictMid := strictStart + baseForWorker/2

	cpuStart := strictMid - effective/2
	cpuEnd := cpuStart + effective - 1

	// Clamp to [0, numCPUs-1].
	if cpuStart < 0 {
		cpuStart = 0
		cpuEnd = effective - 1
	}
	if cpuEnd >= numCPUs {
		cpuEnd = numCPUs - 1
		cpuStart = max(cpuEnd-effective+1, 0)
	}

	return writeCpusetList(dir, index, availCPUs[cpuStart:cpuEnd+1], "")
}

func (p *WorkerPool) setWorkerResources(workerIndex int, boosted bool) error {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if workerIndex < 0 || workerIndex >= len(p.workers) {
		return nil
	}
	w := p.workers[workerIndex]
	memBytes := p.opts.MemPerWorkerBytes
	if boosted {
		memBytes = p.opts.TotalMemBytes
	}
	if err := writeMemoryLimit(w.dir, workerIndex, memBytes); err != nil {
		return err
	}
	if p.useCpuset {
		if boosted {
			return writeCpusetList(w.dir, workerIndex, p.cpus, " (boost)")
		}
		return writeCpusetPinningForCPUs(w.dir, workerIndex, p.opts, p.cpus)
	}
	if boosted {
		return writeCPUQuotaValue(w.dir, workerIndex, p.opts.NumCPUs*cpuPeriod, " (boost)")
	}
	return writeCPUQuota(w.dir, workerIndex, p.opts)
}

// BoostWorker reconfigures a worker's cgroup to use all available
// resources (memory + CPU).  This is intended for situations where only
// one seed is runnable at a time and should get the full machine.
func (p *WorkerPool) BoostWorker(workerIndex int) error {
	return p.setWorkerResources(workerIndex, true)
}

// UnboostWorker restores a worker's cgroup to its partitioned share
// of resources.
func (p *WorkerPool) UnboostWorker(workerIndex int) error {
	return p.setWorkerResources(workerIndex, false)
}

// AcquireSysProcAttr duplicates the worker's cgroup directory file descriptor
// with FD_CLOEXEC and returns a SysProcAttr together with a release callback
// that closes the duplicate. Holding an owned duplicate prevents a concurrent
// WorkerPool.Close() from closing or allowing FD reuse of CgroupFD while a
// child process is being forked with clone3(CLONE_INTO_CGROUP).
// Returns (nil, noop) if the pool is nil, closed, or workerIndex is out of range.
func (p *WorkerPool) AcquireSysProcAttr(workerIndex int) (*syscall.SysProcAttr, func()) {
	noop := func() {}
	if p == nil {
		return nil, noop
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if workerIndex < 0 || workerIndex >= len(p.workers) || p.workers[workerIndex].fd < 0 {
		return nil, noop
	}
	dupFd, err := unix.FcntlInt(uintptr(p.workers[workerIndex].fd), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return nil, noop
	}
	release := sync.OnceFunc(func() {
		_ = syscall.Close(dupFd)
	})
	return &syscall.SysProcAttr{
		UseCgroupFD: true,
		CgroupFD:    dupFd,
	}, release
}

// killCgroupTasks best-effort kills any lingering processes in dir using
// cgroup v2's edge-triggered cgroup.kill interface (Linux 5.14+), if present.
func killCgroupTasks(dir string) {
	killPath := filepath.Join(dir, "cgroup.kill")
	if _, err := os.Stat(killPath); err == nil {
		_ = os.WriteFile(killPath, []byte("1"), 0644)
	}
}

// removeCgroupDir removes a cgroup directory, retrying briefly only on
// transient EBUSY while the kernel finishes reaping killed cgroup tasks.
// When killTasks is true, cgroup.kill is written before each attempt so any
// task spawned into the cgroup via a duplicated CgroupFD right after an
// earlier kill is also terminated before the next retry.
func removeCgroupDir(dir string, killTasks bool) error {
	var err error
	for attempt := range cgroupRemoveMaxRetries {
		if killTasks {
			killCgroupTasks(dir)
		}
		err = cgroupRemoveFunc(dir)
		if err == nil || os.IsNotExist(err) {
			return nil
		}
		if !errors.Is(err, syscall.EBUSY) || attempt == cgroupRemoveMaxRetries-1 {
			return err
		}
		time.Sleep(cgroupRemoveRetryDelay)
	}
	return err
}

// Close releases all file descriptors and removes the cgroup hierarchy.
// Calling Close multiple times is safe and retries removal of any cgroup
// directories that were still busy (EBUSY) on an earlier call.
func (p *WorkerPool) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, w := range p.workers {
		if w.fd >= 0 {
			syscall.Close(w.fd)
			w.fd = -1
		}
		p.staleDirs = append(p.staleDirs, w.dir)
	}
	p.workers = nil

	var remaining []string
	for _, dir := range p.staleDirs {
		if err := removeCgroupDir(dir, true); err != nil {
			remaining = append(remaining, dir)
		}
	}
	p.staleDirs = remaining

	if p.scope != nil {
		p.scope.stop()
		p.scope = nil
	}

	if p.parentDir != "" {
		if err := removeCgroupDir(p.parentDir, false); err == nil || os.IsNotExist(err) {
			p.parentDir = ""
		}
	}
}
