package commands

import (
	"bufio"
	"bytes"
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"matrixos/vector/lib/filesystems"
	"matrixos/vector/lib/ostree"
	"matrixos/vector/lib/runner"
	"matrixos/vector/lib/worker"
)

var (
	// imagerDefaultFlags are the default flags passed to the imager command.
	imagerDefaultFlags = []string{"--local-ostree"}

	// allLockTimeout is the maximum time to wait for the build lock.
	allLockTimeout = 600 * time.Second

	// allMailCommand is the mail program used to send build-result emails.
	allMailCommand = "mutt"

	// selfExecutable resolves the current vector binary path for subprocess
	// dispatch of releases/images. Replaceable in tests.
	selfExecutable = os.Executable

	// Log line matchers used to extract per-seed, per-release, and per-image
	// timings from the ANSI-stripped build log when composing the summary email.
	// Anchored to styledWriter's optional [build:all] + worker prefix, with
	// inner/outer label parity checks and last-entry deduplication so child
	// build output (e.g. emerge) cannot spoof or duplicate completion entries.
	logPrefixRe       = `^(?:(?:⚙|\[\*\])\s+\[build:all\]\s+|\[build:all\]\s+)?(?:(?:⚙|\[\*\])\s+)?`
	reSeedFinished    = regexp.MustCompile(logPrefixRe + `\[seeds:([^\]]+)\]\s+\[([^\]]+)\]\s+Seed finished at \S+ \(elapsed: ([^)]+)\)$`)
	reSeedSkipped     = regexp.MustCompile(logPrefixRe + `\[seeds:([^\]]+)\]\s+\[([^\]]+)\]\s+Already marked as done via .+\. Skipping\.$`)
	reReleaseBranch   = regexp.MustCompile(logPrefixRe + `\[releases:([^\]]+)\]\s+Determined ostree branch to be: (\S+)$`)
	reReleaseFinished = regexp.MustCompile(logPrefixRe + `\[releases:([^\]]+)\]\s+\[([^\]]+)\]\s+Release finished at \S+ \(elapsed: ([^)]+)\)$`)
	reImageFinished   = regexp.MustCompile(logPrefixRe + `\[images:([^\]]+)\]\s+(?:\[[^\]]+\]\s+)?Image finished at \S+ \(elapsed: ([^)]+)\)$`)
	reImageBuilt      = regexp.MustCompile(logPrefixRe + `\[image:[^\]]+\]\s+Built image for ref: (\S+)\.$`)

	markerFinished      = []byte("finished at")
	markerSeedSkipped   = []byte("Already marked as done via")
	markerReleaseBranch = []byte("Determined ostree branch to be:")
	markerImageBuilt    = []byte("Built image for ref:")
)

type stageTiming struct {
	name     string
	duration time.Duration
	skipped  bool
	failed   bool
}

type itemTiming struct {
	name     string
	duration time.Duration
	rawDur   string
}

type buildSummary struct {
	total         time.Duration
	stages        []stageTiming
	builtSeeders  []string
	builtReleases []string
	imagesBuilt   bool
}

type logTimings struct {
	seeds         []itemTiming
	skippedSeeds  map[string]bool
	releases      []itemTiming
	releaseBranch map[string]string
	images        []itemTiming
	builtImages   map[string]bool
}

// AllCommand orchestrates a full build-and-release cycle:
// seeds → releases → images → janitor → CDN push.
type AllCommand struct {
	BaseCommand
	UI
	SignalGuard
	fs *flag.FlagSet

	// Flags
	forceAll        bool
	forceSeeds      bool
	forceRelease    bool
	onlyImages      bool
	forceImages     bool
	skipImages      bool
	onBuildServer   bool
	resumeSeeders   bool
	buildName       string
	buildID         string
	skipSeedersRaw  string
	onlySeedersRaw  string
	skipVariantsRaw string
	onlyVariantsRaw string
	disableJanitor  bool
	disableMail     bool
	mailUser        string
	cdnPusher       string
	verbose         bool

	// Replaceable for testing
	cmdRunner    runner.Func
	subprocessFn func(exe string, args []string) error

	// Internal state
	logFile string
}

func verifyCndPusher(cdnPusherPath string) (bool, error) {
	run := false
	if cdnPusherPath == "" {
		return run, nil
	}

	if !filesystems.FileExists(cdnPusherPath) {
		return run, fmt.Errorf("cdn-pusher %s: file not found", cdnPusherPath)
	}

	info, err := os.Stat(cdnPusherPath)
	if err != nil {
		return run, fmt.Errorf("cdn-pusher %s: %w", cdnPusherPath, err)
	}

	if info.Mode()&0111 == 0 {
		return run, fmt.Errorf("unable to push to CDN. %s not executable", cdnPusherPath)
	}
	run = true
	return run, nil
}

// NewAllCommand creates a new AllCommand.
func NewAllCommand() *AllCommand {
	return &AllCommand{
		cmdRunner: runner.Run,
	}
}

func (c *AllCommand) Name() string {
	return "all"
}

func (c *AllCommand) Init(args []string) error {
	if err := c.parseArgs(args); err != nil {
		return err
	}

	if err := c.initBaseConfig(); err != nil {
		return err
	}

	c.StartUI()
	return nil
}

func (c *AllCommand) parseArgs(args []string) error {
	c.fs = flag.NewFlagSet("all", flag.ContinueOnError)

	c.fs.BoolVar(&c.forceAll, "force", false,
		"Force fresh rebuild of seeds, releases, and images (shorthand for --force-seeds --force-release --force-images; cannot be combined with --resume)")
	c.fs.BoolVar(&c.forceSeeds, "force-seeds", false,
		"Force fresh rebuild of targeted seed chroots (cannot be combined with --resume)")
	c.fs.BoolVar(&c.forceRelease, "force-release", false,
		"Force the re-release of the latest built seeds")
	c.fs.BoolVar(&c.onlyImages, "only-images", false,
		"Generate images from the last committed branches, "+
			"skipping seeder and releaser")
	c.fs.BoolVar(&c.forceImages, "force-images", false,
		"Force images creation for all branches after the seeder and releaser")
	c.fs.BoolVar(&c.skipImages, "skip-images", false,
		"Skip images generation for all branches after the seeder and releaser")
	c.fs.BoolVar(&c.onBuildServer, "on-build-server", false,
		"Optimize execution if seeding, release and imaging "+
			"happens on the same machine")
	c.fs.BoolVar(&c.resumeSeeders, "resume", false,
		"Allow seeder to resume seeds (chroots) build from a checkpoint")
	c.fs.StringVar(&c.buildName, "build-name", "matrixOS weekly",
		"Name of the build")
	c.fs.StringVar(&c.buildID, "build-id", "weekly",
		"ID of the build")
	c.fs.StringVar(&c.skipSeedersRaw, "skip-seeders", "",
		"Comma-separated list of seeders to skip (by name)")
	c.fs.StringVar(&c.onlySeedersRaw, "only-seeders", "",
		"Comma-separated allow-list of seeders to accept (by name)")
	c.fs.StringVar(&c.skipVariantsRaw, "skip-variants", "",
		"Comma-separated list of release variants to skip (by name)")
	c.fs.StringVar(&c.onlyVariantsRaw, "only-variants", "",
		"Comma-separated allow-list of release variants to accept (by name)")
	c.fs.BoolVar(&c.disableJanitor, "disable-janitor", false,
		"Disable old artifacts cleanup at the end of the build")
	c.fs.BoolVar(&c.disableMail, "disable-send-mail", false,
		"Disable email sending at the end of the build")
	c.fs.StringVar(&c.mailUser, "mail-user", "root",
		"Recipient for build-result emails")
	c.fs.StringVar(&c.cdnPusher, "cdn-pusher", "",
		"Path to an executable that pushes generated artifacts to a CDN")
	c.fs.BoolVar(&c.verbose, "verbose", false, "Show detailed output")

	c.fs.Usage = func() {
		fmt.Printf("Usage: vector build %s [options]\n", c.Name())
		fmt.Println("\nOptions:")
		c.fs.PrintDefaults()
	}
	if err := c.fs.Parse(args); err != nil {
		return err
	}
	if err := rejectExtraArgs(c.fs); err != nil {
		return err
	}

	if c.forceAll {
		c.forceSeeds = true
		c.forceRelease = true
		c.forceImages = true
	}
	if c.buildID == "" {
		return fmt.Errorf("build ID cannot be empty")
	}
	if c.forceAll && c.resumeSeeders {
		return fmt.Errorf("--force and --resume cannot be used together")
	}
	if c.forceSeeds && c.resumeSeeders {
		return fmt.Errorf("--force-seeds and --resume cannot be used together")
	}

	if _, err := verifyCndPusher(c.cdnPusher); err != nil {
		return err
	}

	return nil
}

func (c *AllCommand) Run() error {
	return c.RunWithGuard(c.run)
}

// sendMail sends a build-result email via mutt if available and enabled.
func (c *AllCommand) sendMail(buildErr error, summary *buildSummary) {
	if c.disableMail {
		c.Printf("Not sending an email with the build results.\n")
		return
	}

	muttExec, err := exec.LookPath(allMailCommand)
	if err != nil {
		c.PrintErrf("mutt not installed, not emailing build status.\n")
		return
	}

	status := "SUCCESSFUL"
	if buildErr != nil {
		status = "FAILED"
	}
	subject := fmt.Sprintf(
		"[%s] %s execution at %s",
		c.buildName,
		status,
		time.Now().Format("20060102"),
	)

	muttArgs := []string{"-s", subject}
	if c.logFile != "" && filesystems.FileExists(c.logFile) {
		muttArgs = append(muttArgs, "-a", c.logFile)
	}
	muttArgs = append(muttArgs, "--", c.mailUser)

	body := c.formatMailBody(buildErr, summary)
	cmd := runner.Cmd{
		Name:   muttExec,
		Args:   muttArgs,
		Stdin:  strings.NewReader(body),
		Stdout: c.StdoutWriter(),
		Stderr: c.StderrWriter(),
	}
	if err := c.cmdRunner(&cmd); err != nil {
		c.PrintErrf("Failed to send mail: %v\n", err)
	}
}

func formatDuration(d time.Duration) string {
	return d.Round(time.Second).String()
}

func parseItemTiming(name, rawDur string) itemTiming {
	raw := strings.TrimSpace(rawDur)
	d, err := time.ParseDuration(raw)
	if err != nil {
		return itemTiming{name: name, rawDur: raw}
	}
	return itemTiming{name: name, duration: d}
}

func formatItemDuration(it itemTiming) string {
	if it.rawDur != "" {
		return it.rawDur
	}
	return formatDuration(it.duration)
}

func stageFailed(stages []stageTiming, name string) bool {
	for _, st := range stages {
		if st.name == name {
			return st.failed
		}
	}
	return false
}

func hasTimingMarker(line []byte) bool {
	return bytes.Contains(line, markerFinished) ||
		bytes.Contains(line, markerSeedSkipped) ||
		bytes.Contains(line, markerReleaseBranch) ||
		bytes.Contains(line, markerImageBuilt)
}

func sortedTimings(m map[string]itemTiming) []itemTiming {
	if len(m) == 0 {
		return nil
	}
	out := make([]itemTiming, 0, len(m))
	for _, it := range m {
		out = append(out, it)
	}
	slices.SortFunc(out, func(a, b itemTiming) int {
		return strings.Compare(a.name, b.name)
	})
	return out
}

// parseLogTimings scans logPath for per-seed, per-release, and per-image
// completion lines written by the parallel workers. Overlong lines (such as
// compiler invocations) are skipped in constant memory, and only lines with
// a known marker incur string/ANSI processing.
func parseLogTimings(logPath string) logTimings {
	lt := logTimings{
		skippedSeeds:  make(map[string]bool),
		releaseBranch: make(map[string]string),
		builtImages:   make(map[string]bool),
	}
	if logPath == "" {
		return lt
	}
	f, err := os.Open(logPath)
	if err != nil {
		return lt
	}
	defer f.Close()

	seedByName := make(map[string]itemTiming)
	releaseByName := make(map[string]itemTiming)
	imageByName := make(map[string]itemTiming)

	r := bufio.NewReaderSize(f, 64*1024)
	for {
		raw, isPrefix, readErr := r.ReadLine()
		if isPrefix {
			for isPrefix && readErr == nil {
				_, isPrefix, readErr = r.ReadLine()
			}
			if readErr != nil {
				break
			}
			continue
		}
		if len(raw) > 0 && hasTimingMarker(raw) {
			line := strings.TrimSpace(worker.StripANSI(string(raw)))
			lt.matchLine(line, seedByName, releaseByName, imageByName)
		}
		if readErr != nil {
			break
		}
	}
	lt.seeds = sortedTimings(seedByName)
	lt.releases = sortedTimings(releaseByName)
	lt.images = sortedTimings(imageByName)
	return lt
}

func (lt *logTimings) matchLine(line string, seedByName, releaseByName, imageByName map[string]itemTiming) {
	switch {
	case strings.Contains(line, "Seed finished at"):
		if m := reSeedFinished.FindStringSubmatch(line); m != nil && m[1] == m[2] {
			seedByName[m[1]] = parseItemTiming(m[1], m[3])
		}
	case strings.Contains(line, "Already marked as done via"):
		if m := reSeedSkipped.FindStringSubmatch(line); m != nil && m[1] == m[2] {
			lt.skippedSeeds[m[1]] = true
		}
	case strings.Contains(line, "Determined ostree branch to be:"):
		if m := reReleaseBranch.FindStringSubmatch(line); m != nil {
			lt.releaseBranch[m[1]] = m[2]
		}
	case strings.Contains(line, "Release finished at"):
		if m := reReleaseFinished.FindStringSubmatch(line); m != nil && m[1] == m[2] {
			releaseByName[m[1]] = parseItemTiming(m[1], m[3])
		}
	case strings.Contains(line, "Image finished at"):
		if m := reImageFinished.FindStringSubmatch(line); m != nil {
			imageByName[m[1]] = parseItemTiming(m[1], m[2])
		}
	case strings.Contains(line, "Built image for ref:"):
		if m := reImageBuilt.FindStringSubmatch(line); m != nil {
			lt.builtImages[ostree.CleanRemoteFromRef(m[1])] = true
		}
	}
}

func (c *AllCommand) formatMailBody(buildErr error, summary *buildSummary) string {
	if summary == nil {
		summary = &buildSummary{}
	}
	lt := parseLogTimings(c.logFile)

	status := "SUCCESSFUL"
	if buildErr != nil {
		status = "FAILED"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Build:   %s (%s)\n", c.buildName, c.buildID)
	fmt.Fprintf(&b, "Status:  %s\n", status)
	fmt.Fprintf(&b, "Elapsed: %s\n", formatDuration(summary.total))
	if buildErr != nil {
		errLine := strings.ReplaceAll(strings.TrimSpace(worker.SummaryError(buildErr).Error()), "\n", "; ")
		fmt.Fprintf(&b, "Error:   %s\n", errLine)
	}
	if c.logFile != "" {
		fmt.Fprintf(&b, "Log:     %s\n", c.logFile)
	}

	if len(summary.stages) > 0 {
		b.WriteString("\nStages:\n")
		for _, st := range summary.stages {
			val := formatDuration(st.duration)
			if st.skipped {
				val = "skipped"
			} else if st.failed {
				val += " (FAILED)"
			}
			fmt.Fprintf(&b, "  %-10s %s\n", st.name+":", val)
		}
	}

	c.writeSeedSummary(&b, &lt, summary)
	c.writeReleaseSummary(&b, &lt, summary)
	c.writeImageSummary(&b, &lt, summary)
	return b.String()
}

func (c *AllCommand) writeSeedSummary(b *strings.Builder, lt *logTimings, summary *buildSummary) {
	if len(lt.seeds) == 0 && len(summary.builtSeeders) == 0 {
		return
	}
	failed := stageFailed(summary.stages, "Seeding")
	builtSet := make(map[string]bool, len(summary.builtSeeders))
	for _, s := range summary.builtSeeders {
		builtSet[s] = true
	}

	if len(lt.seeds) == 0 {
		fmt.Fprintf(b, "\nSeeds (%d built):\n", len(summary.builtSeeders))
		for _, s := range summary.builtSeeders {
			fmt.Fprintf(b, "  %s\n", s)
		}
		return
	}

	skippedCount := 0
	for _, it := range lt.seeds {
		if !builtSet[it.name] && lt.skippedSeeds[it.name] {
			skippedCount++
		}
	}
	builtCount := len(summary.builtSeeders)
	if len(summary.builtSeeders) == 0 && skippedCount == 0 && !failed {
		builtCount = len(lt.seeds)
	}
	if skippedCount > 0 {
		fmt.Fprintf(b, "\nSeeds (%d built, %d skipped):\n", builtCount, skippedCount)
	} else {
		fmt.Fprintf(b, "\nSeeds (%d built):\n", builtCount)
	}
	for _, it := range lt.seeds {
		suffix := ""
		if !builtSet[it.name] && lt.skippedSeeds[it.name] {
			suffix = " (skipped)"
		} else if failed && !builtSet[it.name] {
			suffix = " (failed)"
		}
		fmt.Fprintf(b, "  %s: %s%s\n", it.name, formatItemDuration(it), suffix)
	}
}

func (c *AllCommand) writeReleaseSummary(b *strings.Builder, lt *logTimings, summary *buildSummary) {
	if len(lt.releases) == 0 && len(summary.builtReleases) == 0 {
		return
	}
	failed := stageFailed(summary.stages, "Releasing")
	builtSet := make(map[string]bool, len(summary.builtReleases))
	for _, r := range summary.builtReleases {
		builtSet[ostree.CleanRemoteFromRef(r)] = true
	}

	if len(lt.releases) == 0 {
		fmt.Fprintf(b, "\nReleases (%d built):\n", len(summary.builtReleases))
		for _, r := range summary.builtReleases {
			fmt.Fprintf(b, "  %s\n", r)
		}
		return
	}

	builtCount := len(summary.builtReleases)
	if len(summary.builtReleases) == 0 && !failed {
		builtCount = len(lt.releases)
	}
	fmt.Fprintf(b, "\nReleases (%d built):\n", builtCount)
	for _, it := range lt.releases {
		branch := lt.releaseBranch[it.name]
		normBranch := ostree.CleanRemoteFromRef(branch)
		label := it.name
		if branch != "" {
			dispBranch := branch
			if c.onBuildServer {
				dispBranch = normBranch
			}
			label = fmt.Sprintf("%s (%s)", it.name, dispBranch)
		}
		suffix := ""
		if failed && (normBranch == "" || !builtSet[normBranch]) {
			suffix = " (failed)"
		}
		fmt.Fprintf(b, "  %s: %s%s\n", label, formatItemDuration(it), suffix)
	}
}

func (c *AllCommand) writeImageSummary(b *strings.Builder, lt *logTimings, summary *buildSummary) {
	if len(lt.images) == 0 && !summary.imagesBuilt {
		return
	}
	if len(lt.images) == 0 {
		b.WriteString("\nImages: built\n")
		return
	}
	failed := stageFailed(summary.stages, "Imaging")
	matchedBuilt := 0
	for _, it := range lt.images {
		if lt.builtImages[ostree.CleanRemoteFromRef(it.name)] {
			matchedBuilt++
		}
	}
	builtCount := matchedBuilt
	if builtCount == 0 && !failed {
		builtCount = len(lt.images)
	}
	fmt.Fprintf(b, "\nImages (%d built):\n", builtCount)
	for _, it := range lt.images {
		suffix := ""
		if failed && !lt.builtImages[ostree.CleanRemoteFromRef(it.name)] {
			suffix = " (failed)"
		}
		fmt.Fprintf(b, "  %s: %s%s\n", it.name, formatItemDuration(it), suffix)
	}
}

func (c *AllCommand) run() error {
	c.SetupPrinters("build:all")
	defer c.FlushPrinters()
	c.PushCleanup(c.FlushPrinters)

	// Acquire build lock.
	rawUnlock, err := c.acquireBuildLock()
	if err != nil {
		return err
	}
	unlock := sync.OnceFunc(rawUnlock)
	defer unlock()
	c.PushCleanup(unlock)

	// Set up log file.
	logF, err := c.setupLogFile()
	if err != nil {
		return err
	}

	// Tee all styled output (this command + sub-commands) to the log before
	// registering closeLog so a signal cannot close logF and then leave a
	// closed file attached as the global log writer.
	SetGlobalLogWriter(logF)
	c.SetLogWriter(logF)

	// Flush buffered output, detach printers/global log, and close logF once
	// before sendMail attaches c.logFile (and on signal/panic/early return).
	var logFileMu sync.Mutex
	var logClosed bool
	closeLog := sync.OnceFunc(func() {
		c.FlushPrinters()
		c.SetLogWriter(nil)
		ClearGlobalLogWriter()
		logFileMu.Lock()
		logClosed = true
		_ = logF.Close()
		logFileMu.Unlock()
	})
	defer closeLog()
	c.PushCleanup(closeLog)

	c.Printf("Logfile at: %s\n", c.logFile)

	// Run the pipeline, persist final error (with any worker tail) into the
	// log file before closing it, then send mail.
	summary := &buildSummary{}
	pipelineStart := time.Now()
	runErr := c.runPipeline(summary)
	summary.total = time.Since(pipelineStart)
	if runErr != nil {
		c.FlushPrinters()
		logFileMu.Lock()
		if !logClosed {
			globalLogMu.Lock()
			_, _ = fmt.Fprintf(logF, "Error: %v\n", runErr)
			globalLogMu.Unlock()
		}
		logFileMu.Unlock()
	}
	closeLog()

	c.sendMail(runErr, summary)
	return runErr
}

// runPipeline executes the seeds → releases → images → janitor → CDN pipeline.
func (c *AllCommand) runPipeline(summary *buildSummary) error {
	recordStage := func(name string, skipped bool, start time.Time, err error) {
		if skipped {
			summary.stages = append(summary.stages, stageTiming{name: name, skipped: true})
			return
		}
		summary.stages = append(summary.stages, stageTiming{
			name:     name,
			duration: time.Since(start),
			failed:   err != nil,
		})
	}

	t0 := time.Now()
	builtSeeders, done, err := c.buildSeeds()
	summary.builtSeeders = builtSeeders
	recordStage("Seeding", c.onlyImages, t0, err)
	if err != nil {
		return err
	}
	if done {
		return nil
	}

	t0 = time.Now()
	skipRel := c.onlyImages || (!c.forceRelease && len(builtSeeders) == 0)
	builtReleases, done, err := c.buildReleases(builtSeeders)
	summary.builtReleases = builtReleases
	recordStage("Releasing", skipRel, t0, err)
	if err != nil {
		return err
	}
	if done {
		return nil
	}

	t0 = time.Now()
	skipImg := c.skipImages || (len(builtReleases) == 0 && !c.forceImages && !c.onlyImages)
	imagesBuilt, err := c.buildImages(builtReleases)
	summary.imagesBuilt = imagesBuilt
	recordStage("Imaging", skipImg, t0, err)
	if err != nil {
		return err
	}

	t0 = time.Now()
	err = c.runJanitor()
	recordStage("Janitor", c.disableJanitor, t0, err)
	if err != nil {
		return err
	}

	t0 = time.Now()
	err = c.runCDNPusher(builtReleases, imagesBuilt)
	recordStage("CDN push", c.cdnPusher == "", t0, err)
	if err != nil {
		return err
	}

	return nil
}

func (c *AllCommand) runSubprocess(exe string, args []string) error {
	if c.subprocessFn != nil {
		return c.subprocessFn(exe, args)
	}
	return c.runGuardedSubprocess(exe, args)
}

// runGuardedSubprocess runs exe with args under a context cancelled by
// SignalGuard (sending SIGTERM and waiting up to 15s before SIGKILL) so
// SIGINT/SIGTERM never orphans releases/images subprocesses or
// releases the parent build lock while a child is still mutating shared repos.
func (c *AllCommand) runGuardedSubprocess(exe string, args []string) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Stdout = c.StdoutWriter()
	cmd.Stderr = c.StderrWriter()
	cmd.Cancel = func() error {
		return cmd.Process.Signal(syscall.SIGTERM)
	}
	cmd.WaitDelay = 15 * time.Second

	var waitOnce sync.Once
	var waitErr error
	waitCmd := func() error {
		waitOnce.Do(func() { waitErr = cmd.Wait() })
		return waitErr
	}

	var mu sync.Mutex
	started := false
	stopOnce := sync.OnceFunc(func() {
		cancel()
		mu.Lock()
		wasStarted := started
		mu.Unlock()
		if wasStarted {
			_ = waitCmd()
		}
	})
	c.PushPreCleanup(cancel)
	c.PushCleanup(stopOnce)

	mu.Lock()
	err := cmd.Start()
	if err == nil {
		started = true
	}
	mu.Unlock()
	if err != nil {
		return err
	}
	defer stopOnce()
	return waitCmd()
}

// buildImages decides whether to build images and, if so,
// runs the imager. It returns true if images were built.
func (c *AllCommand) buildImages(builtReleases []string) (bool, error) {
	var onlyReleases []string

	if c.skipImages {
		c.Printf("Skipping images creation via --skip-images.\n")
		return false, nil
	}

	if len(builtReleases) > 0 {
		onlyReleases = builtReleases
		c.Printf(
			"Creating new images only for freshly built releases: %s ...\n",
			strings.Join(builtReleases, ","),
		)
	} else if c.forceImages {
		c.Printf("Forcing new images via --force-images.\n")
	} else if c.onlyImages {
		c.Printf("Creating only images (all) via --only-images.\n")
	} else {
		c.Printf("No images to release. Yay?\n")
		return false, nil
	}

	args := slices.Clone(imagerDefaultFlags)
	if len(onlyReleases) > 0 {
		onlyReleasesFlag := "--only-releases=" + strings.Join(onlyReleases, ",")
		args = append(args, onlyReleasesFlag)
	}

	exe, err := selfExecutable()
	if err != nil {
		return false, fmt.Errorf("failed to resolve vector executable: %w", err)
	}
	if err := c.runSubprocess(exe, append([]string{"build", "images"}, args...)); err != nil {
		return false, err
	}
	return true, nil
}

// buildReleases decides whether to build releases and, if so,
// runs the releaser. It returns the list of built releases, a done
// flag indicating there is nothing to release (pipeline should stop),
// or an error.
func (c *AllCommand) buildReleases(builtSeeders []string) ([]string, bool, error) {
	if c.onlyImages {
		c.Printf("Skipping releases build due to --only-images.\n")
		return nil, false, nil
	}

	if !c.forceRelease && len(builtSeeders) == 0 {
		c.Printf("No new seeds built, skipping releases and images.\n")
		return nil, true, nil
	}

	var onlySeeders []string
	if c.forceRelease {
		c.Printf("Forcing all releases and new images via --force-release.\n")
	} else if len(builtSeeders) > 0 {
		onlySeeders = builtSeeders
		c.Printf(
			"Releasing only for freshly built seeders: %s ...\n",
			strings.Join(builtSeeders, ","),
		)
	}

	c.Printf("Releasing ...\n")

	var args []string
	if c.verbose {
		args = append(args, "--verbose")
	}
	args = append(args, c.seederFilterArgs()...)
	args = append(args, c.variantFilterArgs()...)
	if len(onlySeeders) > 0 {
		onlySeedersFlag := "--only-seeders=" + strings.Join(onlySeeders, ",")
		args = append(args, onlySeedersFlag)
	}

	exe, err := selfExecutable()
	if err != nil {
		return nil, false, fmt.Errorf("failed to resolve vector executable: %w", err)
	}
	tmpF, err := os.CreateTemp("", "matrixos-built-releases-*.txt")
	if err != nil {
		return nil, false, fmt.Errorf("failed to create built-releases temp file: %w", err)
	}
	tmpPath := tmpF.Name()
	_ = tmpF.Close()
	removeTmp := sync.OnceFunc(func() { _ = os.Remove(tmpPath) })
	defer removeTmp()
	c.PushCleanup(removeTmp)

	subArgs := append([]string{"build", "releases", "--built-releases-file=" + tmpPath}, args...)
	subErr := c.runSubprocess(exe, subArgs)
	data, readErr := os.ReadFile(tmpPath)
	var releases []string
	if readErr == nil {
		for line := range strings.SplitSeq(string(data), "\n") {
			if trimmed := strings.TrimSpace(line); trimmed != "" {
				if c.onBuildServer {
					trimmed = ostree.CleanRemoteFromRef(trimmed)
				}
				releases = append(releases, trimmed)
			}
		}
	}
	if subErr != nil {
		return releases, false, subErr
	}
	if readErr != nil {
		return nil, false, fmt.Errorf("failed to read built-releases file %s: %w", tmpPath, readErr)
	}
	if c.onBuildServer {
		// We do not want to reference a remote in the release branches built
		// when building on the build server, because it's not configured by design.
		c.Printf("Executing on a build server, stripping remote prefixes ...\n")
	}

	for _, r := range releases {
		c.Printf("Built release: %s\n", r)
	}
	return releases, false, nil
}

// buildSeeds decides whether to build seeds and, if so, runs the seeder.
// It returns the list of built seeders, a done flag indicating there is
// nothing to release (pipeline should stop), or an error.
func (c *AllCommand) buildSeeds() ([]string, bool, error) {
	if c.onlyImages {
		c.Printf("Skipping seeds and releases build due to --only-images.\n")
		return nil, false, nil
	}

	c.Printf("Seeding ...\n")

	var args []string
	if c.verbose {
		args = append(args, "--verbose")
	}
	args = append(args, c.seederFilterArgs()...)
	if c.resumeSeeders {
		args = append(args, "--resume")
	}
	if c.forceSeeds {
		c.Printf("Forcing fresh seeds via --force-seeds.\n")
		args = append(args, "--force")
	}

	cmd := NewSeedsCommand()
	if err := cmd.Init(args); err != nil {
		return nil, false, err
	}
	if err := cmd.Run(); err != nil {
		return cmd.BuiltSeeders, false, err
	}

	for _, s := range cmd.BuiltSeeders {
		c.Printf("Seeder built: %s\n", s)
	}

	return cmd.BuiltSeeders, false, nil
}

// runJanitor runs artifact cleanup.
func (c *AllCommand) runJanitor() error {
	if c.disableJanitor {
		c.Printf("Janitor disabled, skipping ...\n")
		return nil
	}

	c.Printf("Running janitor clean ups ...\n")
	cmd := NewJanitorCommand()
	if err := cmd.Init(nil); err != nil {
		return err
	}
	return cmd.Run()
}

// seederFilterArgs returns the --skip-seeders and --only-seeders flags
// forwarded to both the seeder and releaser sub-processes.
func (c *AllCommand) seederFilterArgs() []string {
	var args []string
	if c.skipSeedersRaw != "" {
		args = append(args, "--skip-seeders="+c.skipSeedersRaw)
	}
	if c.onlySeedersRaw != "" {
		args = append(args, "--only-seeders="+c.onlySeedersRaw)
	}
	return args
}

// variantFilterArgs returns the --skip-variants and --only-variants flags
// forwarded to the releaser sub-process.
func (c *AllCommand) variantFilterArgs() []string {
	var args []string
	if c.skipVariantsRaw != "" {
		args = append(args, "--skip-variants="+c.skipVariantsRaw)
	}
	if c.onlyVariantsRaw != "" {
		args = append(args, "--only-variants="+c.onlyVariantsRaw)
	}
	return args
}

// acquireBuildLock creates the locks directory and acquires an
// exclusive file lock. The caller must defer the returned unlock
// function.
func (c *AllCommand) acquireBuildLock() (func(), error) {
	baseLocksDir, err := c.configItem("matrixOS.LocksDir")
	if err != nil {
		return nil, err
	}

	locksDir := filepath.Join(baseLocksDir, c.buildID+"-builder")
	if err := os.MkdirAll(locksDir, 0755); err != nil {
		return nil, fmt.Errorf(
			"failed to create locks dir: %w", err)
	}

	lockFile := filepath.Join(locksDir, c.buildID+"-builder.lock")
	unlock, err := filesystems.AcquireFileLock(lockFile, allLockTimeout)
	if err != nil {
		return nil, fmt.Errorf(
			"failed to acquire build lock (another builder running?): %w", err)
	}

	return unlock, nil
}

// setupLogFile creates the log directory and opens a timestamped
// log file. The caller must close the returned file.
func (c *AllCommand) setupLogFile() (*os.File, error) {
	baseLogDir, err := c.configItem("matrixOS.LogsDir")
	if err != nil {
		return nil, err
	}

	logDir := filepath.Join(baseLogDir, c.buildID+"-builder")
	if err := os.MkdirAll(logDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create log dir: %w", err)
	}

	c.logFile = filepath.Join(
		logDir,
		fmt.Sprintf(
			"build-%s.log",
			time.Now().Format("20060102-150405"),
		),
	)

	logF, err := os.Create(c.logFile)
	if err != nil {
		return nil, fmt.Errorf("failed to create log file: %w", err)
	}
	return logF, nil
}

// runCDNPusher executes the CDN pusher script if configured.
func (c *AllCommand) runCDNPusher(builtReleases []string, imagesBuilt bool) error {
	var run bool
	var err error
	if run, err = verifyCndPusher(c.cdnPusher); err != nil {
		return err
	}
	if !run {
		c.Printf("CDN pusher not configured, skipping CDN push.\n")
		return nil
	}

	imagesFlag := "0"
	if imagesBuilt {
		imagesFlag = "1"
	}

	env := append(os.Environ(),
		"MATRIXOS_BUILT_RELEASES="+strings.Join(builtReleases, " "),
		"MATRIXOS_BUILT_IMAGES="+imagesFlag,
	)

	c.Printf("Pushing to CDN via %s ...\n", c.cdnPusher)

	cmd := runner.Cmd{
		Name:   c.cdnPusher,
		Env:    env,
		Stdout: c.StdoutWriter(),
		Stderr: c.StderrWriter(),
	}
	return c.cmdRunner(&cmd)
}
