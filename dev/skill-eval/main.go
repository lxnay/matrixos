package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

func main() {
	if err := runCLI(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func runCLI(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		printUsage(stdout)
		return nil
	}
	switch args[0] {
	case "validate":
		return cmdValidate(args[1:], stdout, stderr)
	case "list":
		return cmdList(args[1:], stdout, stderr)
	case "run":
		return cmdRun(args[1:], stdout, stderr)
	default:
		printUsage(stderr)
		return fmt.Errorf("unknown subcommand %q", args[0])
	}
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `skill-eval - Ephemeral microVM performer + host judge harness for Agent Skills

Usage:
  skill-eval validate --cases <file|dir> [--repo <path>]
  skill-eval list     --cases <file|dir>
  skill-eval run      --cases <file|dir> --repo <path> --assets <dir> --performer-cmd <cmd> [options]

Subcommands:
  validate   Parse and validate case JSON files (and verify referenced SKILL.md files exist when --repo is set).
  list       List all case IDs and target skills in a suite.
  run        Execute cases inside ephemeral QEMU/KVM microVMs and score them with an isolated host judge.
`)
}

func rejectExtraArgs(fs *flag.FlagSet) error {
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected positional arguments: %v", fs.Args())
	}
	return nil
}

func cmdValidate(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	casesPath := fs.String("cases", "", "Path to eval case JSON file or directory")
	repoDir := fs.String("repo", "", "Optional target git repository to verify referenced SKILL.md paths")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := rejectExtraArgs(fs); err != nil {
		return err
	}
	if *casesPath == "" {
		return fmt.Errorf("--cases is required")
	}
	cases, err := LoadCases(*casesPath)
	if err != nil {
		return err
	}
	if *repoDir != "" {
		for _, c := range cases {
			p := filepath.Join(*repoDir, filepath.FromSlash(c.Skill))
			info, err := os.Stat(p)
			if err != nil {
				return fmt.Errorf("case %q: skill file %s not found: %w", c.ID, p, err)
			}
			if info.IsDir() {
				return fmt.Errorf("case %q: skill path %s is a directory", c.ID, p)
			}
		}
	}
	fmt.Fprintf(stdout, "OK: validated %d case(s) from %s\n", len(cases), *casesPath)
	return nil
}

func cmdList(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	casesPath := fs.String("cases", "", "Path to eval case JSON file or directory")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := rejectExtraArgs(fs); err != nil {
		return err
	}
	if *casesPath == "" {
		return fmt.Errorf("--cases is required")
	}
	cases, err := LoadCases(*casesPath)
	if err != nil {
		return err
	}
	for _, c := range cases {
		fmt.Fprintf(stdout, "%-28s  %s  (checks=%d, min_score=%d)\n",
			c.ID, c.Skill, len(c.Checks), c.effectiveMinScore())
	}
	return nil
}

func cmdRun(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	casesPath := fs.String("cases", "", "Path to eval case JSON file or directory")
	repoDir := fs.String("repo", ".", "Target git repository whose HEAD tracked files are snapshotted into each microVM")
	assetsDir := fs.String("assets", "", "Directory containing vmlinuz, initrd.img, and rootfs.squashfs")
	performerCmd := fs.String("performer-cmd", "", "Shell command executed inside the microVM to run the performer agent")
	judgeCmd := fs.String("judge-cmd", "", "Optional host shell command reading judge prompt on stdin and printing JSON verdict")
	onlyCase := fs.String("only", "", "Optional comma-separated list of case IDs to execute")
	forwardEnv := fs.String("forward-env", "", "Comma-separated env var names forwarded via ephemeral 0600 read-only share")
	allowHosts := fs.String("allow-host", "", "Comma-separated allowed API hostnames for loopback proxy (enables restrict=on)")
	unrestrictedNet := fs.Bool("unrestricted-net", false, "Allow unrestricted QEMU user-mode network egress instead of allowlist proxy")
	qemuBin := fs.String("qemu", "qemu-system-x86_64", "QEMU binary path")
	memMiB := fs.Int("mem", 2048, "MicroVM RAM in MiB")
	cpus := fs.Int("cpus", 2, "MicroVM vCPU count")
	kvmMode := fs.String("kvm", "auto", "KVM mode: auto, true, or false")
	timeout := fs.Duration("timeout", 10*time.Minute, "Default per-case timeout")
	reportPath := fs.String("report", "", "Optional path to write JSON evaluation report")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := rejectExtraArgs(fs); err != nil {
		return err
	}
	if *casesPath == "" {
		return fmt.Errorf("--cases is required")
	}

	cases, err := LoadCases(*casesPath)
	if err != nil {
		return err
	}
	cases, err = filterCases(cases, parseCSV(*onlyCase))
	if err != nil {
		return err
	}

	absRepo, err := filepath.Abs(*repoDir)
	if err != nil {
		return err
	}
	exec, err := NewMicroVMExecutor(MicroVMConfig{
		RepoDir:         absRepo,
		AssetsDir:       *assetsDir,
		QemuBin:         *qemuBin,
		PerformerCmd:    *performerCmd,
		ForwardEnv:      parseCSV(*forwardEnv),
		AllowHosts:      parseCSV(*allowHosts),
		UnrestrictedNet: *unrestrictedNet,
		MemoryMiB:       *memMiB,
		CPUs:            *cpus,
		KVMMode:         *kvmMode,
		DefaultTimeout:  *timeout,
	})
	if err != nil {
		return err
	}

	var judge Judge
	if strings.TrimSpace(*judgeCmd) != "" {
		judge = &CommandJudge{Command: *judgeCmd}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	runner := &Runner{RepoDir: absRepo, Executor: exec, Judge: judge}
	rep := runner.RunAll(ctx, cases)
	printReportSummary(stdout, rep)

	if *reportPath != "" {
		data, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(*reportPath), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(*reportPath, append(data, '\n'), 0o644); err != nil {
			return err
		}
		fmt.Fprintf(stderr, "Wrote report to %s\n", *reportPath)
	}
	if rep.Failed > 0 {
		return fmt.Errorf("%d of %d eval case(s) failed", rep.Failed, rep.Passed+rep.Failed)
	}
	return nil
}

func filterCases(cases []EvalCase, only []string) ([]EvalCase, error) {
	if len(only) == 0 {
		return cases, nil
	}
	want := make(map[string]bool, len(only))
	for _, id := range only {
		want[id] = true
	}
	var filtered []EvalCase
	found := make(map[string]bool, len(only))
	for _, c := range cases {
		if want[c.ID] {
			filtered = append(filtered, c)
			found[c.ID] = true
		}
	}
	for _, id := range only {
		if !found[id] {
			return nil, fmt.Errorf("requested case id %q not found", id)
		}
	}
	return filtered, nil
}

func printReportSummary(w io.Writer, rep Report) {
	fmt.Fprintf(w, "\n=== skill-eval summary (%d passed, %d failed) ===\n", rep.Passed, rep.Failed)
	for _, r := range rep.Results {
		status := "PASS"
		if !r.Passed {
			status = "FAIL"
		}
		score := "-"
		if r.Verdict != nil {
			score = fmt.Sprintf("%d/5", r.Verdict.Score)
		}
		fmt.Fprintf(w, "[%s] %-26s score=%-4s checks=%v duration=%.1fs\n",
			status, r.CaseID, score, r.ChecksPassed, r.DurationSec)
		if r.Error != "" {
			fmt.Fprintf(w, "       error: %s\n", r.Error)
		} else if r.Verdict != nil && r.Verdict.Summary != "" {
			fmt.Fprintf(w, "       judge: %s\n", r.Verdict.Summary)
		}
	}
}
