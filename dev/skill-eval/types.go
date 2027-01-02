package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

var (
	caseIDRe  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`)
	envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// Suite represents a collection of skill evaluation cases loaded from JSON.
type Suite struct {
	Name  string     `json:"name"`
	Cases []EvalCase `json:"cases"`
}

// EvalCase defines a single end-to-end performer + judge evaluation.
type EvalCase struct {
	ID             string      `json:"id"`
	Skill          string      `json:"skill"`
	Prompt         string      `json:"prompt"`
	SetupCmds      []string    `json:"setup_cmds,omitempty"`
	Checks         []CheckSpec `json:"checks,omitempty"`
	Rubric         []string    `json:"rubric"`
	MinScore       int         `json:"min_score,omitempty"`
	TimeoutSeconds int         `json:"timeout_seconds,omitempty"`
}

// CheckSpec is a deterministic shell assertion executed inside the microVM
// after the performer finishes.
type CheckSpec struct {
	Name string `json:"name"`
	Cmd  string `json:"cmd"`
}

// CheckResult records the outcome of a single deterministic check.
type CheckResult struct {
	Name     string `json:"name"`
	Passed   bool   `json:"passed"`
	ExitCode int    `json:"exit_code"`
	Output   string `json:"output,omitempty"`
}

// ExecutionOutput captures artifacts emitted by the ephemeral microVM run.
type ExecutionOutput struct {
	ExitCode   int           `json:"exit_code"`
	Duration   time.Duration `json:"duration"`
	Transcript string        `json:"transcript"`
	GitStatus  string        `json:"git_status"`
	GitDiff    string        `json:"git_diff"`
	Checks     []CheckResult `json:"checks"`
}

// JudgeVerdict is the structured JSON response expected from the judge agent.
type JudgeVerdict struct {
	Pass      bool     `json:"pass"`
	Score     int      `json:"score"`
	Summary   string   `json:"summary"`
	Findings  []string `json:"findings,omitempty"`
	RawOutput string   `json:"raw_output,omitempty"`
}

// CaseResult combines execution, deterministic checks, and judge scoring.
type CaseResult struct {
	CaseID        string        `json:"case_id"`
	Skill         string        `json:"skill"`
	Passed        bool          `json:"passed"`
	ChecksPassed  bool          `json:"checks_passed"`
	PerformerExit int           `json:"performer_exit"`
	DurationSec   float64       `json:"duration_seconds"`
	Checks        []CheckResult `json:"checks,omitempty"`
	Verdict       *JudgeVerdict `json:"verdict,omitempty"`
	Error         string        `json:"error,omitempty"`
}

// Report is the top-level JSON report emitted by `skill-eval run`.
type Report struct {
	Timestamp string       `json:"timestamp"`
	Repo      string       `json:"repo"`
	Passed    int          `json:"passed"`
	Failed    int          `json:"failed"`
	Results   []CaseResult `json:"results"`
}

// LoadCases loads EvalCases from a single JSON file or all *.json files in a directory.
func LoadCases(path string) ([]EvalCase, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("stat cases path %s: %w", path, err)
	}
	var files []string
	if info.IsDir() {
		entries, err := os.ReadDir(path)
		if err != nil {
			return nil, fmt.Errorf("read cases dir %s: %w", path, err)
		}
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
				files = append(files, filepath.Join(path, e.Name()))
			}
		}
		sort.Strings(files)
	} else {
		files = []string{path}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no .json case files found in %s", path)
	}

	var all []EvalCase
	seen := make(map[string]string)
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", f, err)
		}
		var suite Suite
		if err := json.Unmarshal(data, &suite); err != nil {
			return nil, fmt.Errorf("parse %s: %w", f, err)
		}
		if len(suite.Cases) == 0 {
			return nil, fmt.Errorf("%s contains no cases", f)
		}
		for _, c := range suite.Cases {
			if err := c.Validate(); err != nil {
				return nil, fmt.Errorf("%s: case %q: %w", f, c.ID, err)
			}
			if prev, dup := seen[c.ID]; dup {
				return nil, fmt.Errorf("duplicate case id %q in %s and %s", c.ID, prev, f)
			}
			seen[c.ID] = f
			all = append(all, c)
		}
	}
	return all, nil
}

// Validate checks that an EvalCase has safe, well-formed fields.
func (c EvalCase) Validate() error {
	if !caseIDRe.MatchString(c.ID) {
		return fmt.Errorf("invalid id %q (must match %s)", c.ID, caseIDRe.String())
	}
	if err := validateRelRepoPath(c.Skill); err != nil {
		return fmt.Errorf("invalid skill path %q: %w", c.Skill, err)
	}
	if strings.TrimSpace(c.Prompt) == "" {
		return fmt.Errorf("prompt cannot be empty")
	}
	if len(c.Rubric) == 0 {
		return fmt.Errorf("rubric must have at least one criterion")
	}
	for i, r := range c.Rubric {
		if strings.TrimSpace(r) == "" {
			return fmt.Errorf("rubric[%d] cannot be empty", i)
		}
	}
	if c.MinScore < 0 || c.MinScore > 5 {
		return fmt.Errorf("min_score must be in [0, 5], got %d", c.MinScore)
	}
	if c.TimeoutSeconds < 0 {
		return fmt.Errorf("timeout_seconds cannot be negative: %d", c.TimeoutSeconds)
	}
	for i, chk := range c.Checks {
		if strings.TrimSpace(chk.Name) == "" || strings.TrimSpace(chk.Cmd) == "" {
			return fmt.Errorf("checks[%d] requires non-empty name and cmd", i)
		}
	}
	return nil
}

func (c EvalCase) effectiveMinScore() int {
	if c.MinScore > 0 {
		return c.MinScore
	}
	return 4
}

func validateRelRepoPath(p string) error {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return fmt.Errorf("path is empty")
	}
	if filepath.IsAbs(trimmed) {
		return fmt.Errorf("must be relative to repo root")
	}
	clean := filepath.Clean(trimmed)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return fmt.Errorf("escapes repo root")
	}
	return nil
}

func parseCSV(raw string) []string {
	var out []string
	for part := range strings.SplitSeq(raw, ",") {
		if t := strings.TrimSpace(part); t != "" {
			out = append(out, t)
		}
	}
	return out
}
