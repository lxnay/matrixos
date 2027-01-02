package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestParseJudgeVerdict(t *testing.T) {
	// Handles prose with braces + quoted JSON snippet + final fenced verdict.
	raw := "The agent wrote {Profile} and logged {\"note\": \"quoted\"}.\n```json\n{\"pass\": true, \"score\": 5, \"summary\": \"followed every rule\", \"findings\": [\"used exact flags\"]}\n```"
	v, err := ParseJudgeVerdict(raw)
	if err != nil {
		t.Fatalf("ParseJudgeVerdict(fenced): %v", err)
	}
	if !v.Pass || v.Score != 5 || v.Summary != "followed every rule" {
		t.Fatalf("unexpected verdict: %+v", v)
	}

	// Missing explicit "pass" field must be rejected rather than defaulting to false.
	if _, err := ParseJudgeVerdict(`{"score": 5, "summary": "missing pass"}`); err == nil {
		t.Fatal("expected error when pass field is omitted")
	}
	if _, err := ParseJudgeVerdict(`{"pass": true, "score": 9}`); err == nil {
		t.Fatal("expected out-of-range score error")
	}
	if _, err := ParseJudgeVerdict("not json"); err == nil {
		t.Fatal("expected parse error for non-JSON output")
	}

	// truncateMiddle must preserve valid UTF-8 runes.
	utf := strings.Repeat("⚙→é", 20)
	trunc := truncateMiddle(utf, 10)
	if !utf8.ValidString(trunc) {
		t.Errorf("truncateMiddle produced invalid UTF-8: %q", trunc)
	}
	if truncateMiddle(utf, 0) != "" {
		t.Error("truncateMiddle(s, 0) should return empty string")
	}
}

type fakeExecutor struct {
	out   *ExecutionOutput
	calls int
}

func (f *fakeExecutor) RunCase(context.Context, EvalCase) (*ExecutionOutput, error) {
	f.calls++
	return f.out, nil
}

func TestRunnerEndToEndWithHostJudgeAndCancellation(t *testing.T) {
	repo := t.TempDir()
	skillRel := ".agents/skills/demo/SKILL.md"
	skillPath := filepath.Join(repo, filepath.FromSlash(skillRel))
	if err := os.MkdirAll(filepath.Dir(skillPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(skillPath, []byte("# Demo Skill\nAlways run demo-cmd --safe.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	tc := EvalCase{
		ID:       "demo-case",
		Skill:    skillRel,
		Prompt:   "Run demo safely",
		Checks:   []CheckSpec{{Name: "safe flag", Cmd: "true"}},
		Rubric:   []string{"Used demo-cmd --safe"},
		MinScore: 4,
	}

	var seenPrompt string
	judge := &CommandJudge{
		Command: "fake-judge",
		runFn: func(_ context.Context, _ string, stdin string) (string, error) {
			seenPrompt = stdin
			return `{"pass": true, "score": 4, "summary": "solid", "findings": []}`, nil
		},
	}

	r := &Runner{
		RepoDir: repo,
		Executor: &fakeExecutor{out: &ExecutionOutput{
			ExitCode:   0,
			Duration:   2 * time.Second,
			Transcript: "ran demo-cmd --safe",
			Checks:     []CheckResult{{Name: "safe flag", Passed: true, ExitCode: 0}},
		}},
		Judge: judge,
	}

	rep := r.RunAll(context.Background(), []EvalCase{tc})
	if rep.Passed != 1 || rep.Failed != 0 || !rep.Results[0].Passed {
		t.Fatalf("expected 1 passed, got %+v", rep)
	}
	for _, want := range []string{"# Demo Skill", "Run demo safely", "Used demo-cmd --safe", "[PASS] safe flag"} {
		if !strings.Contains(seenPrompt, want) {
			t.Errorf("judge prompt missing %q", want)
		}
	}

	// Missing check result fails closed even if judge approves.
	r.Executor = &fakeExecutor{out: &ExecutionOutput{ExitCode: 0, Checks: nil}}
	repMissing := r.RunAll(context.Background(), []EvalCase{tc})
	if repMissing.Passed != 0 || repMissing.Failed != 1 || !strings.Contains(repMissing.Results[0].Error, "check count mismatch") {
		t.Fatalf("expected check count mismatch error, got %+v", repMissing)
	}

	// Cancelled context stops spawning remaining cases.
	execCounter := &fakeExecutor{out: &ExecutionOutput{ExitCode: 0, Checks: []CheckResult{{Name: "safe flag", Passed: true}}}}
	r.Executor = execCounter
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	repCanceled := r.RunAll(cctx, []EvalCase{tc})
	if execCounter.calls != 0 || repCanceled.Failed != 1 {
		t.Fatalf("expected cancelled ctx to skip execution, calls=%d rep=%+v", execCounter.calls, repCanceled)
	}
}
