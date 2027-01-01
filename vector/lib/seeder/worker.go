package seeder

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"text/template"
	"time"

	"matrixos/vector/lib/config"
	"matrixos/vector/lib/filesystems"
	"matrixos/vector/lib/ostree"
	"matrixos/vector/lib/runner"
)

var (
	funcMap = template.FuncMap{
		"shq": func(s string) string {
			if strings.ContainsAny(s, "\x00\n\r") {
				panic(fmt.Sprintf("shq: unsafe characters in %q", s))
			}
			return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
		},
	}

	paramsParser = template.Must(
		template.New("paramsParser").Funcs(funcMap).Parse(`
set -eu
export MATRIXOS_DEV_DIR={{shq .DevDir}}
source {{shq .ParamsPath}}
echo "${SEEDER_DEPENDS}"
echo "${SEEDER_CHROOT_NAME}"
echo "${SEEDER_CHROOTS_DIR}"
echo "${PREFERRED_SEEDER_CHROOT_DIR}"
echo $("{{.SeedName}}_params.find_latest_chroot_dir" {{shq .Name}} || true)
{{.SeedName}}_params.find_all_chroot_dirs {{shq .Name}} || echo ""
{{.SeedName}}_params.find_partial_chroot_dirs {{shq .Name}} || echo ""
`))
)

// SeederParams holds the key variables exported by a seeder's params.sh.
type SeederParams struct {
	Depends            []string // SEEDER_DEPENDS (space-separated list)
	ChrootName         string   // SEEDER_CHROOT_NAME
	ChrootsDir         string   // SEEDER_CHROOTS_DIR
	PreferredChrootDir string   // PREFERRED_SEEDER_CHROOT_DIR
	// Computed path to the latest available chroot directory for this seeder.
	// This points to the latest effectively available directory, which may
	// differ from PREFERRED_SEEDER_CHROOT_DIR if that directory is missing or not ready.
	LatestAvailableChrootDir string
	CompleteChrootDirs       []string
	PartialChrootDirs        []string
}

// PrepperOptions configures how the prepper script is executed.
type PrepperOptions struct {
	ChrootDir  string
	Resume     bool
	Stage3File string
}

// --- Done flag management ---

// SeederDoneFlagFile computes the done-flag file path for the given
// seeder name and chroot directory.
// Format: <chrootDir><stateDir>/<prefix>_<name>
func (s *Seeder) SeederDoneFlagFile(name, chrootDir string) (string, error) {
	stateDir, err := s.PhasesStateDir()
	if err != nil {
		return "", err
	}
	prefix, err := s.SeederDoneFlagFilePrefix()
	if err != nil {
		return "", err
	}
	base := filepath.Join(chrootDir, stateDir)
	return filepath.Join(base, prefix+"_"+name), nil
}

var removeDirUserNS = filesystems.RemoveDirUserNS

// RemoveChrootDir removes an existing chroot directory tree safely,
// handling rootless subuid-owned files via user namespace when needed.
func (s *Seeder) RemoveChrootDir(chrootDir string) error {
	return removeDirUserNS(chrootDir, filesystems.RemoveDirOptions{
		Stdout: s.Stdout(),
		Stderr: s.Stderr(),
	})
}

// IsSeederDone checks whether the done-flag file exists for the seeder.
func (s *Seeder) IsSeederDone(name, chrootDir string) (bool, error) {
	flagFile, err := s.SeederDoneFlagFile(name, chrootDir)
	if err != nil {
		return false, err
	}
	return filesystems.FileExists(flagFile), nil
}

const seederNoSyncDirtyPrefix = "seeder.nosync_dirty"

// SeederNoSyncDirtyFlagFile computes the write-ahead dirty marker path used
// while seeding a chroot with Seeder.FsSync=false.
func (s *Seeder) SeederNoSyncDirtyFlagFile(name, chrootDir string) (string, error) {
	stateDir, err := s.PhasesStateDir()
	if err != nil {
		return "", err
	}
	base := filepath.Join(chrootDir, stateDir)
	return filepath.Join(base, seederNoSyncDirtyPrefix+"_"+name), nil
}

// CheckChrootNoSyncDirty fails closed if any FsSync=false seed left a
// write-ahead dirty marker (seeder.nosync_dirty_*) inside chrootDir.
func (c *SeederConfig) CheckChrootNoSyncDirty(chrootDir string) error {
	stateDir, err := c.PhasesStateDir()
	if err != nil {
		return err
	}
	trimmed := strings.TrimSpace(stateDir)
	cleanState := filepath.Clean("/" + trimmed)
	if trimmed == "" || cleanState == "/" {
		return fmt.Errorf("invalid Seeder.ChrootSeedersPhasesStateDir %q", stateDir)
	}
	flagDir, fi, err := filesystems.ResolvePathInRoot(chrootDir, cleanState)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			cur := filepath.Clean(chrootDir)
			for _, seg := range strings.Split(strings.TrimPrefix(cleanState, "/"), "/") {
				next := filepath.Join(cur, seg)
				lfi, lerr := os.Lstat(next)
				if errors.Is(lerr, os.ErrNotExist) {
					return nil
				}
				if lerr != nil {
					return fmt.Errorf("failed to inspect phases state path %s: %w", next, lerr)
				}
				if lfi.Mode()&os.ModeSymlink != 0 {
					return fmt.Errorf("phases state path %s traverses a symlink with missing target; refusing to treat chroot %s as clean", next, chrootDir)
				}
				cur = next
			}
		}
		return fmt.Errorf("failed to resolve phases state dir %s inside %s: %w", stateDir, chrootDir, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("phases state path %s is not a directory", flagDir)
	}
	entries, err := os.ReadDir(flagDir)
	if err != nil {
		return fmt.Errorf("failed to inspect phases state dir %s for nosync dirty markers: %w", flagDir, err)
	}
	prefix := seederNoSyncDirtyPrefix + "_"
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), prefix) {
			dirtyFile := filepath.Join(flagDir, entry.Name())
			return fmt.Errorf(
				"chroot %s was previously seeded with Seeder.FsSync=false and did not shut down cleanly (power outage or SIGKILL; dirty marker: %s); refusing to use/resume potentially corrupted chroot — delete %s and rebuild fresh",
				chrootDir, dirtyFile, chrootDir,
			)
		}
	}
	return nil
}

// CheckNoSyncDirty fails closed if a prior FsSync=false seed exited uncleanly
// (power outage or SIGKILL), leaving any write-ahead dirty marker on disk.
func (s *Seeder) CheckNoSyncDirty(name, chrootDir string) error {
	if err := s.CheckChrootNoSyncDirty(chrootDir); err != nil {
		return fmt.Errorf("[%s] %w", name, err)
	}
	return nil
}

func markNoSyncDirty(dirtyFile string) error {
	flagDir := filepath.Dir(dirtyFile)
	dirExisted := filesystems.DirectoryExists(flagDir)
	if err := os.MkdirAll(flagDir, 0755); err != nil {
		return fmt.Errorf("failed to create %s: %w", flagDir, err)
	}
	f, err := os.Create(dirtyFile)
	if err != nil {
		return fmt.Errorf("failed to create nosync dirty marker %s: %w", dirtyFile, err)
	}
	payload := fmt.Sprintf("pid=%d\ntime=%s\n", os.Getpid(), time.Now().Format(time.RFC3339))
	if _, err := f.WriteString(payload); err != nil {
		_ = f.Close()
		return fmt.Errorf("failed to write nosync dirty marker %s: %w", dirtyFile, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("failed to sync nosync dirty marker %s: %w", dirtyFile, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("failed to close nosync dirty marker %s: %w", dirtyFile, err)
	}
	if err := filesystems.SyncDir(flagDir); err != nil {
		return fmt.Errorf("failed to sync dirty marker dir %s: %w", flagDir, err)
	}
	if !dirExisted {
		_ = filesystems.SyncDir(filepath.Dir(flagDir))
	}
	return nil
}

func clearNoSyncDirty(chrootDir, dirtyFile string) error {
	if err := filesystems.SyncFS(chrootDir); err != nil {
		return fmt.Errorf("failed to sync chroot %s before clearing nosync dirty marker: %w", chrootDir, err)
	}
	if err := os.Remove(dirtyFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("failed to remove nosync dirty marker %s: %w", dirtyFile, err)
	}
	if err := filesystems.SyncDir(filepath.Dir(dirtyFile)); err != nil {
		return fmt.Errorf("failed to sync dirty marker dir %s: %w", filepath.Dir(dirtyFile), err)
	}
	return nil
}

// MarkSeederDone flushes the chroot filesystem via syncfs, then durably
// creates the done-flag file and fsyncs its parent directory.
func (s *Seeder) MarkSeederDone(name, chrootDir string) error {
	if err := s.CheckNoSyncDirty(name, chrootDir); err != nil {
		return err
	}
	flagFile, err := s.SeederDoneFlagFile(name, chrootDir)
	if err != nil {
		return err
	}
	if err := filesystems.SyncFS(chrootDir); err != nil {
		return fmt.Errorf("failed to sync chroot %s before marking done: %w", chrootDir, err)
	}
	flagDir := filepath.Dir(flagFile)
	if err := os.MkdirAll(flagDir, 0755); err != nil {
		return fmt.Errorf("failed to create %s: %w", flagDir, err)
	}
	f, err := os.Create(flagFile)
	if err != nil {
		return fmt.Errorf("failed to touch %s: %w", flagFile, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("failed to sync %s: %w", flagFile, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("failed to close %s: %w", flagFile, err)
	}
	if err := filesystems.SyncDir(flagDir); err != nil {
		return fmt.Errorf("failed to sync flag dir %s: %w", flagDir, err)
	}
	return nil
}

// --- Params parsing ---

func (s *Seeder) parseParamsVariables(name, paramsPath string) (*SeederParams, error) {
	devDir, err := s.DevDir()
	if err != nil {
		return nil, fmt.Errorf("failed to get dev dir: %w", err)
	}

	var scriptBuf bytes.Buffer
	if err := paramsParser.Execute(&scriptBuf, map[string]string{
		"DevDir":     devDir,
		"ParamsPath": paramsPath,
		"SeedName":   SeederNameWithoutOrderPrefix(name),
		"Name":       name,
	}); err != nil {
		return nil, fmt.Errorf("failed to render params parser script: %w", err)
	}

	// Source params.sh and echo the required variables.
	script := scriptBuf.String()

	env := os.Environ()
	env, err = s.generateSharedEnvVarsForMode(env, true)
	if err != nil {
		return nil, err
	}

	var stdout bytes.Buffer
	cmd := &runner.Cmd{
		Name:   "bash",
		Args:   []string{"-c", script},
		Env:    env,
		Stdout: &stdout,
		Stderr: s.Stderr(),
	}
	if err := s.runner(cmd); err != nil {
		return nil, fmt.Errorf(
			"failed to source params %s: %w", paramsPath, err,
		)
	}

	// Split on newlines and drop the trailing empty element caused by
	// the final newline. Do not use TrimSpace on the whole output because
	// that would collapse an empty 4th line (missing latest chroot dir).
	lines := strings.Split(stdout.String(), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) < 7 {
		return nil, fmt.Errorf(
			"expected 7 lines from params %s, got %d",
			paramsPath, len(lines),
		)
	}

	var depends []string
	for field := range strings.FieldsSeq(lines[0]) {
		if field != "" {
			depends = append(depends, field)
		}
	}

	completeChrootDirs := strings.Fields(lines[5])

	var partialChrootDirs []string
	for _, line := range lines[6:] {
		partialChrootDirs = append(partialChrootDirs, strings.Fields(line)...)
	}

	params := &SeederParams{
		Depends:                  depends,
		ChrootName:               strings.TrimSpace(lines[1]),
		ChrootsDir:               strings.TrimSpace(lines[2]),
		PreferredChrootDir:       strings.TrimSpace(lines[3]),
		LatestAvailableChrootDir: strings.TrimSpace(lines[4]),
		CompleteChrootDirs:       completeChrootDirs,
		PartialChrootDirs:        partialChrootDirs,
	}

	if params.ChrootName == "" {
		return nil, fmt.Errorf(
			"SEEDER_CHROOT_NAME is empty in %s", paramsPath,
		)
	}
	if params.ChrootsDir == "" {
		return nil, fmt.Errorf(
			"SEEDER_CHROOTS_DIR is empty in %s", paramsPath,
		)
	}
	if params.PreferredChrootDir == "" {
		return nil, fmt.Errorf(
			"PREFERRED_SEEDER_CHROOT_DIR is empty in %s", paramsPath,
		)
	}

	params.ChrootsDir = filepath.Clean(params.ChrootsDir)
	params.PreferredChrootDir = filepath.Clean(params.PreferredChrootDir)
	if params.LatestAvailableChrootDir != "" {
		params.LatestAvailableChrootDir = filepath.Clean(params.LatestAvailableChrootDir)
	}
	for i, d := range params.CompleteChrootDirs {
		params.CompleteChrootDirs[i] = filepath.Clean(d)
	}
	for i, d := range params.PartialChrootDirs {
		params.PartialChrootDirs[i] = filepath.Clean(d)
	}

	return params, nil
}

// ParseSeederParams resolves the params executable inside info.Dir,
// checks that it exists, and runs it in a bash subshell to extract the
// required seeder variables.
func (s *Seeder) ParseSeederParams(info SeederInfo) (*SeederParams, error) {
	paramsName, err := s.ParamsExecutableName()
	if err != nil {
		return nil, fmt.Errorf("[%s] failed to get params name: %w", info.Name, err)
	}
	paramsPath := filepath.Join(info.Dir, paramsName)
	if !filesystems.FileExists(paramsPath) {
		return nil, fmt.Errorf("[%s] params file not found: %s", info.Name, paramsPath)
	}
	return s.parseParamsVariables(info.Name, paramsPath)
}

// --- GPG key management ---

const (
	gentooRelengEmail       = "releng@gentoo.org"
	gentooRelengFingerprint = "13EBBDBEDE7A12775DFDB1BABB572E0E2D182910"
	gentooKeyserver         = "hkps://keys.gentoo.org"
	gpgImportRetryAttempts  = 7
)

// ImportGentooGpgKeys patches the GPG homedir permissions and imports Gentoo's
// pinned Automated Weekly Release Key directly from keys.gentoo.org (retrying
// transient failures and resetting GPG daemons between attempts). On failure
// it falls back to WKD lookup, and finally reuses a valid cached key from
// homedir if remote lookup remains unreachable.
func (s *Seeder) ImportGentooGpgKeys() error {
	homedir, err := s.GpgKeysDir()
	if err != nil {
		return err
	}

	if err := ostree.PatchGpgHomeDir(homedir); err != nil {
		return fmt.Errorf("patch GPG homedir %s: %w", homedir, err)
	}

	s.Print("Importing Gentoo GPG keys (--homedir=%s) ...\n", homedir)
	fetchRecv := func() error {
		return s.runner(&runner.Cmd{
			Name: "gpg",
			Args: []string{
				"--homedir=" + homedir,
				"--batch", "--yes",
				"--keyserver=" + gentooKeyserver,
				"--recv-keys",
				gentooRelengFingerprint,
			},
			Stdout: s.Stdout(),
			Stderr: s.Stderr(),
		})
	}
	resetDaemons := func() {
		ostree.KillGpgDaemons(s.runner, homedir, s.Stdout(), s.Stderr())
	}

	recvErr := s.retry(gpgImportRetryAttempts, fetchRecv, resetDaemons)
	if recvErr == nil {
		return nil
	}

	s.PrintWarning(
		"WARNING: keyserver fetch for %s failed (%v); trying WKD fallback for %s\n",
		gentooRelengFingerprint, recvErr, gentooRelengEmail,
	)
	wkdErr := s.runner(&runner.Cmd{
		Name: "gpg",
		Args: []string{
			"--homedir=" + homedir,
			"--batch", "--yes",
			"--auto-key-locate=clear,nodefault,wkd",
			"--locate-key",
			gentooRelengEmail,
		},
		Stdout: s.Stdout(),
		Stderr: s.Stderr(),
	})
	if wkdErr == nil {
		return nil
	}

	if s.hasCachedGentooGpgKey(homedir) {
		s.PrintWarning(
			"WARNING: Gentoo GPG key refresh failed (keyserver: %v; WKD: %v); reusing cached Gentoo GPG keys in %s\n",
			recvErr, wkdErr, homedir,
		)
		return nil
	}
	return fmt.Errorf("keyserver fetch failed (%w); WKD fallback failed (%v)", recvErr, wkdErr)
}

func (s *Seeder) hasCachedGentooGpgKey(homedir string) bool {
	var out bytes.Buffer
	err := s.runner(&runner.Cmd{
		Name: "gpg",
		Args: []string{
			"--homedir=" + homedir,
			"--batch",
			"--with-colons",
			"--list-keys",
			gentooRelengEmail,
		},
		Stdout: &out,
		Stderr: io.Discard,
	})
	return err == nil && hasValidGpgPubKey(out.String())
}

func hasValidGpgPubKey(colonOutput string) bool {
	for _, line := range strings.Split(colonOutput, "\n") {
		if !strings.HasPrefix(line, "pub:") {
			continue
		}
		fields := strings.Split(line, ":")
		if len(fields) < 2 {
			continue
		}
		switch fields[1] {
		case "e", "r", "i", "d", "n":
			continue
		}
		if len(fields) > 11 && strings.Contains(fields[11], "D") {
			continue
		}
		return true
	}
	return false
}

// KillGpgDaemons kills any gpg-agent, dirmngr, and scdaemon processes
// for the seeder GPG keys homedir.
func (s *Seeder) KillGpgDaemons() {
	homedir, err := s.GpgKeysDir()
	if err != nil {
		return
	}
	s.Print("Killing GPG daemons for %s ...\n", homedir)
	ostree.KillGpgDaemons(s.runner, homedir, s.Stdout(), s.Stderr())
}

// ResolveSubdailyChrootDate scans chrootsDir for existing *-<today>.NN
// directories and returns the next YYYYMMDD.NN version (or the latest existing
// one when resume is true).
func ResolveSubdailyChrootDate(chrootsDir, today string, resume bool) (string, error) {
	re := regexp.MustCompile(`^.+` + `-` + regexp.QuoteMeta(today) + `\.([0-9]{2})$`)
	maxNN := 0
	entries, err := os.ReadDir(chrootsDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("failed to read chroots dir %s: %w", chrootsDir, err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		m := re.FindStringSubmatch(entry.Name())
		if len(m) != 2 {
			continue
		}
		nn, err := strconv.Atoi(m[1])
		if err == nil && nn > maxNN {
			maxNN = nn
		}
	}
	if resume && maxNN > 0 {
		return fmt.Sprintf("%s.%02d", today, maxNN), nil
	}
	if maxNN >= 99 {
		return "", fmt.Errorf("subdaily sequence overflow (>99) for %s", today)
	}
	return fmt.Sprintf("%s.%02d", today, maxNN+1), nil
}

// ChrootsDir returns the host directory containing seeder chroots.
func (s *SeederConfig) ChrootsDir() (string, error) {
	devDir, err := s.DevDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(devDir, "out", "seeder", "chroots"), nil
}

// ResolveRunSubdailyChrootDate resolves the subdaily YYYYMMDD.NN version for
// the configured chroots directory using today's date.
func (s *SeederConfig) ResolveRunSubdailyChrootDate(resume bool) (string, error) {
	chrootsDir, err := s.ChrootsDir()
	if err != nil {
		return "", err
	}
	return ResolveSubdailyChrootDate(chrootsDir, time.Now().Format("20060102"), resume)
}

func (s *Seeder) resolveSubdailyDate(discovery bool) (string, error) {
	if s.chrootDate != "" {
		return s.chrootDate, nil
	}
	if discovery {
		// Discovery callers (releases, janitor, enter) only scan existing chroots;
		// use resume=true so an existing .99 never triggers an overflow error.
		return s.ResolveRunSubdailyChrootDate(true)
	}
	s.subdailyDateOnce.Do(func() {
		s.subdailyDate, s.subdailyDateErr = s.ResolveRunSubdailyChrootDate(s.resume)
	})
	return s.subdailyDate, s.subdailyDateErr
}

// generateSharedEnvVars generates the environment variables that need to be shared
// between the seeder and prepper scripts. Those variables must be valid both inside
// and outside the chroot, meaning that either one of these conditions holds:
//   - The variable is set to the same value both inside and outside the chroot, value is
//     valid in both cases, for example if used by params.sh.
//   - For inside-of-chroot paths, values must be used only via chroot.sh.
//   - For outside-of-chroot paths, values must be used only via prepper.sh and not passed
//     into the chroot.
func (s *Seeder) generateSharedEnvVars(env []string) ([]string, error) {
	return s.generateSharedEnvVarsForMode(env, false)
}

func (s *Seeder) generateSharedEnvVarsForMode(env []string, discovery bool) ([]string, error) {
	seederPhasesStateDir, err := s.PhasesStateDir()
	if err != nil {
		return nil, err
	}

	seederDoneFlagFilePrefix, err := s.SeederDoneFlagFilePrefix()
	if err != nil {
		return nil, err
	}

	seedsVersioningCadence, err := s.SeedsVersioningCadence()
	if err != nil {
		return nil, err
	}

	defaultDevDir, err := s.DefaultDevDir()
	if err != nil {
		return nil, err
	}

	overlayGitRepo, err := s.configItem("matrixOS.OverlayGitRepo")
	if err != nil {
		return nil, err
	}

	defaultGitRepoPath, err := s.DefaultPrivateGitRepoPath()
	if err != nil {
		return nil, err
	}

	env = config.FilterEnvKey(env, "DEFAULT_MATRIXOS_DEV_DIR")
	env = config.FilterEnvKey(env, "SEEDERS_PHASES_STATE_DIR")
	env = config.FilterEnvKey(env, "SEEDER_DATE_CADENCE")
	env = config.FilterEnvKey(env, "SEEDER_CHROOT_DATE")
	env = config.FilterEnvKey(env, "SEEDER_OVERLAY_GIT_REPO")
	env = config.FilterEnvKey(env, "DEFAULT_PRIVATE_GIT_REPO_PATH")
	env = append(env,
		"SEEDERS_PHASES_STATE_DIR="+seederPhasesStateDir,
		"SEEDER_DONE_FLAG_FILE_PREFIX="+seederDoneFlagFilePrefix,
		"SEEDER_DATE_CADENCE="+seedsVersioningCadence,
		"DEFAULT_MATRIXOS_DEV_DIR="+defaultDevDir,
		"SEEDER_OVERLAY_GIT_REPO="+overlayGitRepo,
		"DEFAULT_PRIVATE_GIT_REPO_PATH="+defaultGitRepoPath,
	)
	if seedsVersioningCadence == "subdaily" {
		subdailyDate, err := s.resolveSubdailyDate(discovery)
		if err != nil {
			return nil, err
		}
		env = append(env, "SEEDER_CHROOT_DATE="+subdailyDate)
	}
	return env, nil
}

// generatePrepperEnvVars generates the environment variables that are
// needed by the prepper script.
func (s *Seeder) generatePrepperEnvVars(env []string, params *SeederParams, opts *PrepperOptions) ([]string, error) {
	downloadsDir, err := s.DownloadsDir()
	if err != nil {
		return nil, err
	}

	stage3URL, err := s.Stage3DownloadUrl()
	if err != nil {
		return nil, err
	}

	lockDir, err := s.LockDir()
	if err != nil {
		return nil, err
	}

	lockWaitSeconds, err := s.LockWaitSeconds()
	if err != nil {
		return nil, err
	}

	preppersPhasesStateDir, err := s.PreppersPhasesStateDir()
	if err != nil {
		return nil, err
	}

	metadataFile, err := s.BuildMetadataFile()
	if err != nil {
		return nil, err
	}

	var resume string
	if opts.Resume {
		resume = "1"
	}

	gpgKeysDir, err := s.GpgKeysDir()
	if err != nil {
		return nil, err
	}

	env = config.FilterEnvKey(env, "CHROOT_DIR")
	env = config.FilterEnvKey(env, "CHROOT_RESUME")
	env = config.FilterEnvKey(env, "DOWNLOAD_DIR")
	env = config.FilterEnvKey(env, "STAGE3_URL")
	env = config.FilterEnvKey(env, "STAGE3_FILE")
	env = config.FilterEnvKey(env, "SEEDER_LOCK_DIR")
	env = config.FilterEnvKey(env, "SEEDER_LOCK_WAIT_SECS")
	env = config.FilterEnvKey(env, "SEEDER_CHROOT_NAME")
	env = config.FilterEnvKey(env, "SEEDER_CHROOTS_DIR")
	env = config.FilterEnvKey(env, "SEEDER_BUILD_METADATA_FILE")
	env = config.FilterEnvKey(env, "PREFERRED_SEEDER_CHROOT_DIR")
	env = config.FilterEnvKey(env, "PREPPERS_PHASES_STATE_DIR")
	env = config.FilterEnvKey(env, "SEEDER_GPG_KEYS_DIR")
	env = append(env,
		"CHROOT_DIR="+opts.ChrootDir,
		"CHROOT_RESUME="+resume,
		"DOWNLOAD_DIR="+downloadsDir,
		"STAGE3_URL="+stage3URL,
		"STAGE3_FILE="+opts.Stage3File,
		"SEEDER_LOCK_DIR="+lockDir,
		"SEEDER_LOCK_WAIT_SECS="+lockWaitSeconds,
		"SEEDER_CHROOT_NAME="+params.ChrootName,
		"SEEDER_CHROOTS_DIR="+params.ChrootsDir,
		"SEEDER_BUILD_METADATA_FILE="+metadataFile,
		"PREFERRED_SEEDER_CHROOT_DIR="+params.PreferredChrootDir,
		"PREPPERS_PHASES_STATE_DIR="+preppersPhasesStateDir,
		"SEEDER_GPG_KEYS_DIR="+gpgKeysDir,
	)

	return env, nil
}

// --- Prepper execution ---

// ExecutePrepper runs the prepper script with the required env vars.
func (s *Seeder) ExecutePrepper(info SeederInfo, params *SeederParams, opts *PrepperOptions) error {
	devDir, err := s.DevDir()
	if err != nil {
		return err
	}

	env := os.Environ()
	env, err = s.generateSharedEnvVars(env)
	if err != nil {
		return err
	}
	env, err = s.generatePrepperEnvVars(env, params, opts)
	if err != nil {
		return err
	}

	env = config.FilterEnvKey(env, "MATRIXOS_DEV_DIR")
	env = append(env,
		"MATRIXOS_DEV_DIR="+devDir,
	)

	cmd := &runner.Cmd{
		Name:   info.PrepperExec,
		Env:    env,
		Stdout: s.Stdout(),
		Stderr: s.Stderr(),
	}
	run := s.userNSRunner
	if run == nil {
		run = runner.UserNSRun
	}
	return run(cmd)
}

// --- Chroot DNS ---

// SetupChrootDNS copies /etc/resolv.conf into the chroot without following
// symlinks outside chrootDir or overwriting host targets through a symlinked
// /etc/resolv.conf.
func (s *Seeder) SetupChrootDNS(chrootDir string) error {
	if err := filesystems.CheckDirIsRoot(chrootDir); err != nil {
		return err
	}
	src := "/etc/resolv.conf"
	chrootDir = filepath.Clean(chrootDir)

	etcPath := filepath.Join(chrootDir, "etc")
	var etcDir string
	if _, err := os.Lstat(etcPath); os.IsNotExist(err) {
		if err := os.MkdirAll(etcPath, 0755); err != nil {
			return fmt.Errorf("failed to create %s: %w", etcPath, err)
		}
		etcDir = etcPath
	} else if err != nil {
		return fmt.Errorf("failed to stat %s: %w", etcPath, err)
	} else {
		resolved, fi, err := filesystems.ResolvePathInRoot(chrootDir, "/etc")
		if err != nil {
			return fmt.Errorf("failed to resolve /etc inside %s: %w", chrootDir, err)
		}
		if !fi.IsDir() {
			return fmt.Errorf("%s is not a directory", resolved)
		}
		etcDir = resolved
	}

	dst := filepath.Join(etcDir, "resolv.conf")
	s.Print("Copying %s to %s\n", src, dst)
	if err := filesystems.CopyFile(src, dst); err != nil {
		return err
	}
	return os.Chmod(dst, 0644)
}

// --- Chroot directory setup ---

// setupDevDir sets up the dev toolkit into the chroot.
func (s *Seeder) setupDevDir(chrootDevDir string) error {
	localClone, err := s.UseLocalGitRepoInsideChroot()
	if err != nil {
		return err
	}
	cloneArgs, err := s.gitCloneArgs()
	if err != nil {
		return fmt.Errorf("error getting git clone args: %w", err)
	}

	if localClone {
		devDir, err := s.DevDir()
		if err != nil {
			return fmt.Errorf("error getting dev dir: %w", err)
		}
		s.Print(
			"Cloning %s (local) into %s ...\n",
			devDir, chrootDevDir,
		)
		args := append([]string{"clone"}, cloneArgs...)
		args = append(args, devDir, chrootDevDir)
		if err := s.runner(&runner.Cmd{
			Name:   "git",
			Args:   args,
			Stdout: s.Stdout(),
			Stderr: s.Stderr(),
		}); err != nil {
			return fmt.Errorf("error cloning git repo (local): %w", err)
		}
	} else {
		gitRepo, err := s.GitRepo()
		if err != nil {
			return fmt.Errorf("error getting git repo: %w", err)
		}
		s.Print(
			"Cloning %s (remote) into %s ...\n",
			gitRepo, chrootDevDir,
		)
		args := append([]string{"clone"}, cloneArgs...)
		args = append(args, gitRepo, chrootDevDir)
		if err := s.RetryableCmd(
			6, "git", args...,
		); err != nil {
			return fmt.Errorf("error cloning git repo (remote): %w", err)
		}
	}

	return nil
}

// cleanDevDirGitDir deletes the .git directory from the dev toolkit in the chroot
// if it exists and the seeder is configured to do so.
func (s *Seeder) cleanDevDirGitDir(chrootDevDir string) error {
	// Maybe delete .git directory.
	deleteDotGit, err := s.DeleteDotGitFromGitRepo()
	if err != nil {
		return fmt.Errorf("error checking if .git should be deleted: %w", err)
	}
	if !deleteDotGit {
		return nil
	}

	dotGitDir := filepath.Join(chrootDevDir, ".git")
	if !filesystems.DirectoryExists(dotGitDir) {
		return nil
	}

	s.Print("Deleting %s ...\n", dotGitDir)
	if err := os.RemoveAll(dotGitDir); err != nil {
		return fmt.Errorf("error deleting %s: %w", dotGitDir, err)
	}

	return nil
}

// SetupChrootDirs creates the seeder phase directories inside the chroot
// and refreshes (removes and re-clones) the dev toolkit so derived seeds
// and --resume runs always execute the current repository scripts and configs.
func (s *Seeder) SetupChrootDirs(chrootDir string) error {
	// Create phases state dir.
	stateDir, err := s.PhasesStateDir()
	if err != nil {
		return err
	}
	phasesDir := filepath.Join(chrootDir, stateDir)
	if err := os.MkdirAll(phasesDir, 0755); err != nil {
		return fmt.Errorf("error creating phases dir %s: %w", phasesDir, err)
	}

	// Resolve and validate the dev toolkit path inside the chroot.
	defaultDevDir, err := s.DefaultDevDir()
	if err != nil {
		return err
	}
	cleanChroot := filepath.Clean(chrootDir)
	chrootDevDir := filepath.Clean(filepath.Join(cleanChroot, defaultDevDir))
	rel, err := filepath.Rel(cleanChroot, chrootDevDir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("refusing unsafe chroot dev dir %q outside chroot %q", chrootDevDir, cleanChroot)
	}

	// Refresh any existing dev toolkit directory (e.g. inherited from an older
	// bedrock snapshot) using rootless-safe removal before re-cloning.
	if _, err := os.Lstat(chrootDevDir); err == nil {
		s.Print("Refreshing existing dev dir %s ...\n", chrootDevDir)
		if err := removeDirUserNS(chrootDevDir, filesystems.RemoveDirOptions{
			Stdout: s.Stdout(),
			Stderr: s.Stderr(),
		}); err != nil {
			return fmt.Errorf("error removing existing dev dir %s: %w", chrootDevDir, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("error stating dev dir %s: %w", chrootDevDir, err)
	}

	if err := s.setupDevDir(chrootDevDir); err != nil {
		return fmt.Errorf("error setting up dev dir: %w", err)
	}

	// Maybe delete .git directory.
	if err := s.cleanDevDirGitDir(chrootDevDir); err != nil {
		return fmt.Errorf("error cleaning dev dir .git: %w", err)
	}

	return nil
}

func (s *Seeder) generateSeederEnvVars(env []string) ([]string, error) {
	defaultDevDir, err := s.DefaultDevDir()
	if err != nil {
		return nil, fmt.Errorf("error getting default dev dir: %w", err)
	}

	privatePath, err := s.PrivateGitRepoPath()
	if err != nil {
		return nil, fmt.Errorf("error getting private repo path: %w", err)
	}

	distDir, err := s.DistfilesDir()
	if err != nil {
		return nil, fmt.Errorf("error getting distfiles dir: %w", err)
	}

	binpkgsDir, err := s.BinpkgsDir()
	if err != nil {
		return nil, fmt.Errorf("error getting binpkgs dir: %w", err)
	}

	env = config.FilterEnvKey(env, "MATRIXOS_DEV_DIR")
	env = config.FilterEnvKey(env, "SEEDER_PRIVATE_GIT_REPO_PATH")
	env = config.FilterEnvKey(env, "SEEDER_DISTFILES_DIR")
	env = config.FilterEnvKey(env, "SEEDER_BINPKGS_DIR")
	env = config.FilterEnvKey(env, "RUNNER_TYPE")
	env = append(env,
		// Inside chroots, we always want /matrixos.
		"MATRIXOS_DEV_DIR="+defaultDevDir,
		// These 3 env vars are path outside of chroot, that can be
		// used to bind mount them inside the chroot. These variables
		// are not meant to be used within the chroot.sh, but by the
		// intermediate pre-chroot() init script.
		"SEEDER_PRIVATE_GIT_REPO_PATH="+privatePath,
		"SEEDER_DISTFILES_DIR="+distDir,
		"SEEDER_BINPKGS_DIR="+binpkgsDir,
		"RUNNER_TYPE=seeder",
	)
	return env, nil
}

// --- Chroot execution ---

// resolveNoSyncChrootBin locates the standalone nosync-chroot helper next to
// the running vector binary or under <devDir>/vector/bin/.
var resolveNoSyncChrootBin = func(devDir string) string {
	var candidates []string
	if exe, err := os.Executable(); err == nil {
		candidates = append(candidates, filepath.Join(filepath.Dir(exe), "nosync-chroot"))
	}
	if devDir != "" {
		candidates = append(candidates, filepath.Join(devDir, "vector", "bin", "nosync-chroot"))
	}
	for _, c := range candidates {
		if checkExecutable(c) == nil {
			return c
		}
	}
	return ""
}

// runInChroot executes execName (with optional args) inside opts.ChrootDir
// with the standard seeder environment and init.sh wrapper.
func (s *Seeder) runInChroot(opts *SeedOptions, execName string, args []string, allowNoSync bool) error {
	// Start with a pristine environment.
	env, err := s.generateSharedEnvVars(opts.Env)
	if err != nil {
		return err
	}
	env, err = s.generateSeederEnvVars(env)
	if err != nil {
		return err
	}

	env = config.FilterEnvKey(env, "SEEDER_MAX_PROCS")
	env = config.FilterEnvKey(env, "SEEDER_MAX_MEM_GIB")
	env = config.FilterEnvKey(env, "SEEDER_FS_SYNC")
	env = config.FilterEnvKey(env, "NOSYNC_CHROOT_BIN")
	env = config.FilterEnvKey(env, "SEEDER_COMMON_FLAGS")
	env = config.FilterEnvKey(env, "SEEDER_EXTRA_USE")
	env = config.FilterEnvKey(env, "SEEDER_CPU_FLAGS_X86")
	env = config.FilterEnvKey(env, "SEEDER_MAKEOPTS")
	env = config.FilterEnvKey(env, "SEEDER_PORTAGE_FEATURES")
	env = config.FilterEnvKey(env, "SEEDER_EXTRA_PACKAGES")
	if opts.MaxProcs > 0 {
		env = append(env, fmt.Sprintf("SEEDER_MAX_PROCS=%d", opts.MaxProcs))
	}
	if opts.MaxMemGiB > 0 {
		env = append(env, fmt.Sprintf("SEEDER_MAX_MEM_GIB=%d", opts.MaxMemGiB))
	}

	for _, entry := range []struct {
		envKey string
		getter func() (string, error)
	}{
		{"SEEDER_COMMON_FLAGS", s.CommonFlags},
		{"SEEDER_EXTRA_USE", s.ExtraUse},
		{"SEEDER_CPU_FLAGS_X86", s.CpuFlagsX86},
		{"SEEDER_MAKEOPTS", s.MakeOpts},
		{"SEEDER_PORTAGE_FEATURES", s.PortageFeatures},
	} {
		val, err := entry.getter()
		if err != nil {
			return err
		}
		if val != "" {
			env = append(env, entry.envKey+"="+val)
		}
	}
	extraPkgs, err := s.ExtraPackages(opts.Info.Name)
	if err != nil {
		return err
	}
	if len(extraPkgs) > 0 {
		env = append(env, "SEEDER_EXTRA_PACKAGES="+strings.Join(extraPkgs, " "))
	}

	devDir, err := s.DevDir()
	if err != nil {
		return err
	}
	if allowNoSync {
		fsSync, err := s.FsSync()
		if err != nil {
			return err
		}
		if !fsSync {
			env = append(env, "SEEDER_FS_SYNC=false")
			if helper := resolveNoSyncChrootBin(devDir); helper != "" {
				env = append(env, "NOSYNC_CHROOT_BIN="+helper)
			}
		}
	}

	// Ensure child commands (including unshare --map-auto / newuidmap) can locate
	// tools when PATH lives outside glibc's default /bin:/usr/bin (e.g. NixOS).
	hasPath := false
	for _, e := range env {
		if len(e) >= 5 && e[:5] == "PATH=" {
			hasPath = true
			break
		}
	}
	if !hasPath {
		if hostPath := os.Getenv("PATH"); hostPath != "" {
			env = append(env, "PATH="+hostPath)
		}
	}

	initScript := filepath.Join(devDir, "build", "init", "init.sh")

	stdin := opts.Stdin
	if stdin == nil {
		stdin = s.stdin
	}
	stdout := opts.Stdout
	if stdout == nil {
		stdout = s.Stdout()
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = s.Stderr()
	}
	dir := opts.Dir
	if dir == "" {
		dir = "/"
	}

	return s.chrootRunner(&runner.ChrootCmd{
		Cmd: runner.Cmd{
			Name:        execName,
			Args:        args,
			Env:         env,
			Dir:         dir,
			Stdin:       stdin,
			Stdout:      stdout,
			Stderr:      stderr,
			SysProcAttr: opts.SysProcAttr,
			Ctx:         opts.Ctx,
		},
		ChrootExec: initScript,
		ChrootDir:  opts.ChrootDir,
	})
}

// Seed runs the seeder's chroot script inside the chroot
// using unshare for namespace isolation.
func (s *Seeder) Seed(opts *SeedOptions) error {
	if opts == nil {
		return fmt.Errorf("opts cannot be nil")
	}
	if err := s.CheckNoSyncDirty(opts.Info.Name, opts.ChrootDir); err != nil {
		return err
	}
	fsSync, err := s.FsSync()
	if err != nil {
		return err
	}
	if fsSync {
		return s.runInChroot(opts, opts.Info.ChrootChrootExec, opts.Info.ChrootChrootArgs, true)
	}

	dirtyFile, err := s.SeederNoSyncDirtyFlagFile(opts.Info.Name, opts.ChrootDir)
	if err != nil {
		return err
	}
	if err := markNoSyncDirty(dirtyFile); err != nil {
		return err
	}

	runErr := s.runInChroot(opts, opts.Info.ChrootChrootExec, opts.Info.ChrootChrootArgs, true)
	clearErr := clearNoSyncDirty(opts.ChrootDir, dirtyFile)
	if runErr != nil && clearErr != nil {
		return fmt.Errorf("%w (also failed to clear nosync dirty marker: %v)", runErr, clearErr)
	}
	if runErr != nil {
		return runErr
	}
	return clearErr
}

// PostBuild runs the post-build script inside the chroot.
// It follows the same pattern as Seed but uses the PostBuildChrootExec path.
func (s *Seeder) PostBuild(opts *SeedOptions) error {
	if opts == nil {
		return fmt.Errorf("opts cannot be nil")
	}
	if opts.Info.PostBuildChrootExec == "" {
		return nil // No post-build script configured.
	}
	return s.runInChroot(opts, opts.Info.PostBuildChrootExec, nil, false)
}
