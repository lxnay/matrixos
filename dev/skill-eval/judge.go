package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const (
	maxPromptTranscriptChars = 24000
	maxPromptDiffChars       = 16000
)

// Judge scores a performer execution against a skill's instructions and rubric.
// It runs strictly outside the performer's microVM.
type Judge interface {
	Evaluate(ctx context.Context, tc EvalCase, skillDoc string, execOut *ExecutionOutput) (*JudgeVerdict, error)
}

// CommandJudge invokes an external CLI agent on the host, passing the structured
// judge prompt on stdin and parsing a JSON JudgeVerdict from stdout.
type CommandJudge struct {
	Command string
	Timeout time.Duration
	runFn   func(ctx context.Context, command, stdin string) (string, error)
}

// Evaluate builds the rubric prompt, runs the host judge CLI, and parses its JSON verdict.
func (j *CommandJudge) Evaluate(ctx context.Context, tc EvalCase, skillDoc string, execOut *ExecutionOutput) (*JudgeVerdict, error) {
	if strings.TrimSpace(j.Command) == "" {
		return nil, fmt.Errorf("judge command is empty")
	}
	prompt := BuildJudgePrompt(tc, skillDoc, execOut)
	timeout := j.Timeout
	if timeout <= 0 {
		timeout = 3 * time.Minute
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var raw string
	var err error
	if j.runFn != nil {
		raw, err = j.runFn(runCtx, j.Command, prompt)
	} else {
		raw, err = runShellCommand(runCtx, j.Command, prompt)
	}
	if err != nil {
		return nil, fmt.Errorf("judge command failed: %w", err)
	}
	return ParseJudgeVerdict(raw)
}

func runShellCommand(ctx context.Context, command, stdin string) (string, error) {
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		}
		return nil
	}
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// BuildJudgePrompt constructs a strict, self-contained evaluation prompt for the judge agent.
func BuildJudgePrompt(tc EvalCase, skillDoc string, execOut *ExecutionOutput) string {
	var b strings.Builder
	b.WriteString("You are an independent, strict judge evaluating whether an AI coding agent followed a Skill accurately.\n")
	b.WriteString("Respond ONLY with a single JSON object matching this exact schema (no prose outside JSON):\n")
	b.WriteString(`{"pass": true|false, "score": 1..5, "summary": "concise rationale", "findings": ["specific issue or strength"]}`)
	b.WriteString("\n\n=== SKILL DOCUMENT (")
	b.WriteString(tc.Skill)
	b.WriteString(") ===\n")
	b.WriteString(skillDoc)
	b.WriteString("\n\n=== USER TASK PROMPT ===\n")
	b.WriteString(tc.Prompt)
	b.WriteString("\n\n=== RUBRIC CRITERIA ===\n")
	for i, criterion := range tc.Rubric {
		fmt.Fprintf(&b, "%d. %s\n", i+1, criterion)
	}
	b.WriteString("\n=== PERFORMER EXECUTION SUMMARY ===\n")
	fmt.Fprintf(&b, "Exit code: %d\n", execOut.ExitCode)
	if len(execOut.Checks) > 0 {
		b.WriteString("Deterministic checks:\n")
		for _, chk := range execOut.Checks {
			state := "PASS"
			if !chk.Passed {
				state = "FAIL"
			}
			fmt.Fprintf(&b, "- [%s] %s (exit=%d)\n", state, chk.Name, chk.ExitCode)
			if out := strings.TrimSpace(chk.Output); out != "" {
				fmt.Fprintf(&b, "  output: %s\n", truncateMiddle(out, 400))
			}
		}
	}
	if status := strings.TrimSpace(execOut.GitStatus); status != "" {
		b.WriteString("\n=== GIT STATUS ===\n")
		b.WriteString(status)
		b.WriteString("\n")
	}
	if diff := strings.TrimSpace(execOut.GitDiff); diff != "" {
		b.WriteString("\n=== GIT DIFF ===\n")
		b.WriteString(truncateMiddle(diff, maxPromptDiffChars))
		b.WriteString("\n")
	}
	b.WriteString("\n=== PERFORMER TRANSCRIPT ===\n")
	b.WriteString(truncateMiddle(strings.TrimSpace(execOut.Transcript), maxPromptTranscriptChars))
	b.WriteString("\n")
	return b.String()
}

type rawJudgeVerdict struct {
	Pass     *bool    `json:"pass"`
	Score    *int     `json:"score"`
	Summary  string   `json:"summary"`
	Findings []string `json:"findings,omitempty"`
}

// ParseJudgeVerdict scans raw judge stdout for valid verdict JSON objects
// (tolerating surrounding prose, markdown fences, or quoted JSON snippets) and
// returns the last valid verdict with explicit pass and score in [1, 5].
func ParseJudgeVerdict(raw string) (*JudgeVerdict, error) {
	trimmed := strings.TrimSpace(raw)
	var last *JudgeVerdict
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] != '{' {
			continue
		}
		dec := json.NewDecoder(strings.NewReader(trimmed[i:]))
		var rv rawJudgeVerdict
		if err := dec.Decode(&rv); err != nil {
			continue
		}
		if rv.Pass == nil || rv.Score == nil {
			continue
		}
		if *rv.Score < 1 || *rv.Score > 5 {
			return nil, fmt.Errorf("judge verdict score %d out of range [1, 5]", *rv.Score)
		}
		last = &JudgeVerdict{
			Pass:      *rv.Pass,
			Score:     *rv.Score,
			Summary:   rv.Summary,
			Findings:  rv.Findings,
			RawOutput: trimmed,
		}
		if off := int(dec.InputOffset()); off > 1 {
			i += off - 1
		}
	}
	if last == nil {
		return nil, fmt.Errorf("no valid judge JSON verdict (requiring explicit pass and score 1..5) in output: %q",
			truncateMiddle(trimmed, 300))
	}
	return last, nil
}

func truncateMiddle(s string, maxChars int) string {
	if maxChars <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxChars {
		return s
	}
	half := maxChars / 2
	return string(runes[:half]) + "\n... [truncated] ...\n" + string(runes[len(runes)-half:])
}

// Runner orchestrates running a list of EvalCases with an Executor and optional Judge.
type Runner struct {
	RepoDir  string
	Executor Executor
	Judge    Judge
}

// RunAll executes every case in order and produces an aggregated Report,
// stopping early if ctx is cancelled.
func (r *Runner) RunAll(ctx context.Context, cases []EvalCase) Report {
	rep := Report{
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Repo:      r.RepoDir,
		Results:   make([]CaseResult, 0, len(cases)),
	}
	for _, tc := range cases {
		if ctx.Err() != nil {
			rep.Failed++
			rep.Results = append(rep.Results, CaseResult{
				CaseID: tc.ID,
				Skill:  tc.Skill,
				Error:  fmt.Sprintf("cancelled: %v", ctx.Err()),
			})
			continue
		}
		res := r.runSingle(ctx, tc)
		if res.Passed {
			rep.Passed++
		} else {
			rep.Failed++
		}
		rep.Results = append(rep.Results, res)
	}
	return rep
}

func (r *Runner) runSingle(ctx context.Context, tc EvalCase) CaseResult {
	res := CaseResult{
		CaseID: tc.ID,
		Skill:  tc.Skill,
	}
	skillPath := filepath.Join(r.RepoDir, filepath.FromSlash(tc.Skill))
	skillBytes, err := os.ReadFile(skillPath)
	if err != nil {
		res.Error = fmt.Sprintf("read skill %s: %v", tc.Skill, err)
		return res
	}

	execOut, err := r.Executor.RunCase(ctx, tc)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	if err := verifyCheckResults(tc.Checks, execOut.Checks); err != nil {
		res.Error = err.Error()
		return res
	}
	res.PerformerExit = execOut.ExitCode
	res.DurationSec = execOut.Duration.Round(10 * time.Millisecond).Seconds()
	res.Checks = execOut.Checks

	checksOK := execOut.ExitCode == 0
	for _, chk := range execOut.Checks {
		if !chk.Passed {
			checksOK = false
		}
	}
	res.ChecksPassed = checksOK

	if r.Judge == nil {
		res.Passed = checksOK
		return res
	}

	verdict, err := r.Judge.Evaluate(ctx, tc, string(skillBytes), execOut)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	res.Verdict = verdict
	res.Passed = checksOK && verdict.Pass && verdict.Score >= tc.effectiveMinScore()
	return res
}
