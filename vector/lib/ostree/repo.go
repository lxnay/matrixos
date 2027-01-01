package ostree

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"matrixos/vector/lib/filesystems"
)

var (
	repoLocksMu sync.Mutex
	repoLocks   = make(map[string]*sync.Mutex)
)

// LockRepo acquires an exclusive in-process lock for repoDir and returns its
// unlock function. This serializes ostree repository mutations (init, remote
// setup, commit, prune, summary, and standalone static-delta) across concurrent
// workers. When DeferFinalize is set, Releaser.Release runs static-delta
// generation outside LockRepo before FinalizeRepo runs.
func LockRepo(repoDir string) func() {
	key := filesystems.CanonicalPath(repoDir)
	repoLocksMu.Lock()
	mu, ok := repoLocks[key]
	if !ok {
		mu = &sync.Mutex{}
		repoLocks[key] = mu
	}
	repoLocksMu.Unlock()

	mu.Lock()
	return mu.Unlock
}

type AddRemoteOptions struct {
	Remote    string
	RemoteURL string
	GpgArgs   []string
	RepoDir   string
	Sysroot   string
}

func (o *Ostree) InitRepo() error {
	// Validate ArchiveZlibLevel before running ostree init so invalid config
	// never leaves a partially initialized repo without core.gpg-verify set.
	if _, _, err := o.ArchiveZlibLevel(); err != nil {
		return err
	}

	repoDir, err := o.RepoDir()
	if err != nil {
		return err
	}

	if err := o.ostreeRun("--repo="+repoDir, "init", "--mode=archive"); err != nil {
		return err
	}

	// Ensure concurrent writers block rather than fail-fast when the repo lock
	// is held by another process (e.g. parallel branch releases).
	// Use "--" to prevent "-1" from being parsed as an option flag.
	if err := o.ostreeRun("--repo="+repoDir, "config", "set", "--", "core.lock-timeout-secs", "-1"); err != nil {
		return err
	}
	return o.ApplyArchiveZlibLevel()
}

// listRemotesFromRepo lists remotes using the instance runner.
func (o *Ostree) listRemotesFromRepo(repoDir string) ([]string, error) {
	if repoDir == "" {
		return nil, errors.New("invalid repoDir parameter")
	}
	stdout, err := o.ostreeRunCapture("--repo="+repoDir, "remote", "list")
	if err != nil {
		return nil, err
	}
	return readerToList(stdout)
}

// lastCommitFromRepo returns the last commit for a ref using the instance runner.
func (o *Ostree) lastCommitFromRepo(repoDir, ref string) (string, error) {
	if repoDir == "" {
		return "", errors.New("invalid repoDir parameter")
	}
	if ref == "" {
		return "", errors.New("invalid ref parameter")
	}
	stdout, err := o.ostreeRunCapture("rev-parse", "--repo="+repoDir, ref)
	if err != nil {
		return "", err
	}
	lines, err := readerToList(stdout)
	if err != nil {
		return "", err
	}
	if len(lines) == 0 {
		return "", fmt.Errorf("no commit found for ref %s", ref)
	}
	return lines[0], nil
}

// listLocalRefsFromRepo lists local refs using the instance runner.
func (o *Ostree) listLocalRefsFromRepo(repoDir string) ([]string, error) {
	if repoDir == "" {
		return nil, errors.New("invalid repoDir parameter")
	}
	stdout, err := o.ostreeRunCapture("--repo="+repoDir, "refs")
	if err != nil {
		return nil, err
	}
	refs, err := readerToList(stdout)
	if err != nil {
		return nil, err
	}
	// remove ostree-metadata from the list.
	return slices.DeleteFunc(refs, func(ref string) bool {
		return ref == "ostree-metadata"
	}), nil
}

// listRemoteRefsFromRepo lists remote refs using the instance runner.
func (o *Ostree) listRemoteRefsFromRepo(repoDir, remote string) ([]string, error) {
	if repoDir == "" {
		return nil, errors.New("invalid repoDir parameter")
	}
	if remote == "" {
		return nil, errors.New("invalid remote parameter")
	}
	stdout, err := o.ostreeRunCapture("--repo="+repoDir, "remote", "refs", remote)
	if err != nil {
		return nil, err
	}
	return readerToList(stdout)
}

// addRemote adds a remote using the instance runner.
func (o *Ostree) addRemote(opts AddRemoteOptions) error {
	if opts.Remote == "" {
		return errors.New("invalid Remote parameter")
	}
	if opts.RemoteURL == "" {
		return errors.New("invalid RemoteURL parameter")
	}
	if opts.RepoDir != "" && !directoryExists(opts.RepoDir) {
		return fmt.Errorf("repoDir %s does not exist", opts.RepoDir)
	}
	if opts.Sysroot != "" && !directoryExists(opts.Sysroot) {
		return fmt.Errorf("sysroot %s does not exist", opts.Sysroot)
	}
	args := []string{"remote", "add"}
	if opts.Sysroot != "" {
		args = append(args, "--sysroot="+opts.Sysroot)
	}
	if opts.RepoDir != "" {
		args = append(args, "--repo="+opts.RepoDir)
	}
	args = append(args, "--force")
	args = append(args, opts.GpgArgs...)
	args = append(args, opts.Remote, opts.RemoteURL)
	return o.ostreeRun(args...)
}

// pullFromRepo pulls an ostree ref using the instance runner.
func (o *Ostree) pullFromRepo(repoDir, remote, ref string) error {
	if repoDir == "" {
		return errors.New("invalid repoDir parameter")
	}
	if remote == "" {
		return errors.New("invalid remote parameter")
	}
	if ref == "" {
		return errors.New("invalid ref parameter")
	}
	o.Print("Pulling ostree from %s %s:%s ...\n", repoDir, remote, ref)
	return o.ostreeRun("--repo="+repoDir, "pull", remote, ref)
}

// pruneBranchesFromRepo prunes an ostree repo restricted to branches using the instance runner.
func (o *Ostree) pruneBranchesFromRepo(repoDir string, branches []string, keepObjectsYoungerThan string) error {
	if repoDir == "" {
		return errors.New("invalid repoDir parameter")
	}
	if len(branches) == 0 {
		return errors.New("invalid branches parameter")
	}
	if keepObjectsYoungerThan == "" {
		return errors.New("invalid keepObjectsYoungerThan parameter")
	}
	seen := make(map[string]struct{}, len(branches))
	unique := make([]string, 0, len(branches))
	for _, b := range branches {
		if b == "" {
			return errors.New("invalid branch parameter")
		}
		if _, ok := seen[b]; ok {
			continue
		}
		seen[b] = struct{}{}
		unique = append(unique, b)
	}
	if len(unique) == 1 {
		o.Print("Pruning ostree repo for %s and branch %s ...\n", repoDir, unique[0])
	} else {
		o.Print("Pruning ostree repo for %s and branches: %s ...\n", repoDir, strings.Join(unique, ", "))
	}
	args := []string{
		"--repo=" + repoDir, "prune",
		"--depth=5",
		"--refs-only",
		"--keep-younger-than=" + keepObjectsYoungerThan,
	}
	for _, b := range unique {
		args = append(args, "--only-branch="+b)
	}
	return o.ostreeRun(args...)
}

func (o *Ostree) LastCommit() (string, error) {
	repoDir, err := o.RepoDir()
	if err != nil {
		return "", err
	}
	unlock := LockRepo(repoDir)
	defer unlock()
	return o.lastCommitFromRepo(repoDir, o.ref)
}

func (o *Ostree) Pull() error {
	ref := o.ref
	if ref == "" {
		return errors.New("invalid ref parameter")
	}
	repoDir, err := o.RepoDir()
	if err != nil {
		return err
	}
	remote, err := o.Remote()
	if err != nil {
		return err
	}
	unlock := LockRepo(repoDir)
	defer unlock()
	return o.pullFromRepo(repoDir, remote, ref)
}

func (o *Ostree) Prune() error {
	if o.ref == "" {
		return errors.New("invalid ref parameter")
	}
	return o.PruneBranches([]string{o.ref})
}

func (o *Ostree) PruneBranches(branches []string) error {
	if len(branches) == 0 {
		return errors.New("invalid branches parameter")
	}
	repoDir, err := o.RepoDir()
	if err != nil {
		return err
	}
	keepObjectsYoungerThan, err := o.cfg.GetItem("Ostree.KeepObjectsYoungerThan")
	if err != nil {
		return err
	}
	return o.pruneBranchesFromRepo(repoDir, branches, keepObjectsYoungerThan)
}

func (o *Ostree) parentCommitFromRepo(repoDir, ref string) (string, error) {
	var errBuf bytes.Buffer
	stdout, err := o.ostreeRunCaptureTo(&errBuf, "rev-parse", "--repo="+repoDir, ref+"^")
	if err != nil {
		if strings.Contains(errBuf.String(), "has no parent") || strings.Contains(err.Error(), "no parent") {
			return "", nil
		}
		if errBuf.Len() > 0 {
			fmt.Fprint(o.Stderr(), errBuf.String())
		}
		return "", err
	}
	lines, err := readerToList(stdout)
	if err != nil {
		return "", err
	}
	if len(lines) == 0 {
		return "", nil
	}
	return lines[0], nil
}

func (o *Ostree) GenerateStaticDelta() error {
	ref := o.ref
	if ref == "" {
		return errors.New("invalid ref parameter")
	}

	repoDir, err := o.RepoDir()
	if err != nil {
		return err
	}

	o.Print("Generating static delta for %s and ref %s ...\n", repoDir, ref)

	revNew, err := o.lastCommitFromRepo(repoDir, ref)
	if err != nil {
		return err
	}

	revOld, err := o.parentCommitFromRepo(repoDir, ref)
	if err != nil {
		return err
	}
	if revOld == "" {
		o.Print("Skipping static delta generation for %s: no parent commit (first release on branch).\n", ref)
		return nil
	}

	if err := o.runCmd(
		io.Discard,
		o.Stderr(),
		o.verbose,
		"--repo="+repoDir,
		"rev-parse",
		revOld,
	); err != nil {
		o.PrintError(
			"WARNING: rev-parse for old revision %s failed; skipping static delta generation.\n",
			revOld,
		)
		return nil
	}
	// SAFETY CHECK: Does the parent object actually exist?
	if err := o.runCmd(
		io.Discard,
		o.Stderr(),
		o.verbose,
		"show",
		"--repo="+repoDir,
		revOld,
	); err != nil {
		o.PrintError(
			"WARNING: Parent commit %s is missing or unreadable; skipping static delta generation.\n",
			revOld,
		)
		return nil
	}

	args := []string{
		"--repo=" + repoDir,
		"static-delta", "generate",
		"--if-not-exists",
		"--to=" + revNew,
		"--from=" + revOld,
		"--min-fallback-size=0",
		"--disable-bsdiff",
		"--max-chunk-size=64",
	}

	if o.verbose {
		return o.ostreeRun(args...)
	}

	// Upstream `ostree static-delta generate` hardcodes verbose=TRUE
	// (ot-builtin-static-delta.c), flooding stderr with per-object rollsum
	// lines. Buffer stderr when non-verbose and emit only summary lines to stdout.
	var stderrBuf bytes.Buffer
	err = o.runCmd(o.Stdout(), &stderrBuf, false, args...)
	if err != nil {
		if stderrBuf.Len() > 0 {
			_, _ = o.Stderr().Write(stderrBuf.Bytes())
		}
		return err
	}
	for _, line := range strings.Split(stderrBuf.String(), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "uncompressed=") ||
			strings.HasPrefix(line, "rollsum=") ||
			strings.HasPrefix(line, "bsdiff=") {
			o.Print("%s\n", line)
		}
	}
	return nil
}

func (o *Ostree) UpdateSummary() error {
	o.Print("Updating ostree summary ...\n")

	repoDir, err := o.RepoDir()
	if err != nil {
		return err
	}

	args := []string{
		"--repo=" + repoDir,
		"summary",
		"--update",
	}

	// Hold gpgMu across GpgArgs + summary signing so ostree's internal GPGME
	// signing never races with concurrent gpg keyring/agent operations.
	// Callers (e.g. Releaser.Release) hold LockRepo before UpdateSummary,
	// preserving LockRepo -> gpgMu.
	gpgMu.Lock()
	defer gpgMu.Unlock()

	gpgArgs, err := o.gpgArgsLocked()
	if err != nil {
		return err
	}
	args = append(args, gpgArgs...)

	return o.ostreeRun(args...)
}

func (o *Ostree) addRemoteForTarget(repoDir, sysroot string) error {
	gpgArgs, err := o.ClientSideGpgArgs()
	if err != nil {
		return err
	}
	remote, err := o.Remote()
	if err != nil {
		return err
	}
	remoteURL, err := o.RemoteURL()
	if err != nil {
		return err
	}
	return o.addRemote(AddRemoteOptions{
		Remote:    remote,
		RemoteURL: remoteURL,
		GpgArgs:   gpgArgs,
		RepoDir:   repoDir,
		Sysroot:   sysroot,
	})
}

func (o *Ostree) AddRemote() error {
	repoDir, err := o.RepoDir()
	if err != nil {
		return err
	}
	unlock := LockRepo(repoDir)
	defer unlock()
	return o.addRemoteForTarget(repoDir, "")
}

func (o *Ostree) AddRemoteToRootfs(rootfs string) error {
	return o.addRemoteForTarget("", rootfs)
}

func (o *Ostree) LocalRefs() ([]string, error) {
	repoDir, err := o.RepoDir()
	if err != nil {
		return nil, err
	}
	unlock := LockRepo(repoDir)
	defer unlock()
	return o.listLocalRefsFromRepo(repoDir)
}

func (o *Ostree) RemoteRefs() ([]string, error) {
	repoDir, err := o.RepoDir()
	if err != nil {
		return nil, err
	}
	remote, err := o.Remote()
	if err != nil {
		return nil, err
	}
	unlock := LockRepo(repoDir)
	defer unlock()
	return o.listRemoteRefsFromRepo(repoDir, remote)
}

// MaybeInitializeRemote initializes an ostree remote.
func (o *Ostree) MaybeInitializeRemote() error {
	repoDir, err := o.RepoDir()
	if err != nil {
		return err
	}

	remote, err := o.Remote()
	if err != nil {
		return err
	}
	remoteURL, err := o.RemoteURL()
	if err != nil {
		return err
	}

	unlock := LockRepo(repoDir)
	defer unlock()

	if !directoryExists(repoDir) {
		if err := os.MkdirAll(repoDir, 0755); err != nil {
			return err
		}
	}

	objectsDir := filepath.Join(repoDir, "objects")
	if !directoryExists(objectsDir) {
		o.Print("Initializing local ostree repo at %v ...\n", repoDir)
		if err := o.InitRepo(); err != nil {
			return err
		}
	} else {
		o.Print("ostree repo at %v already initialized. Reusing ...\n", repoDir)
	}

	remotes, err := o.listRemotesFromRepo(repoDir)
	if err != nil {
		return err
	}
	remoteFound := slices.Contains(remotes, remote)
	if remoteFound {
		o.Print("Remote %v already exists, reusing ...\n", remote)
	} else {
		o.Print("Initializing remote %v at %v ...\n", remote, repoDir)
		gpgArgs, err := o.ClientSideGpgArgs()
		if err != nil {
			return err
		}
		err = o.addRemote(AddRemoteOptions{
			Remote:    remote,
			RemoteURL: remoteURL,
			GpgArgs:   gpgArgs,
			RepoDir:   repoDir,
		})
		if err != nil {
			return err
		}
	}

	o.Print("Showing current ostree remotes:")
	err = o.ostreeRun("--repo="+repoDir, "remote", "list", "-u")
	return err
}
