package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadCasesAndValidation(t *testing.T) {
	cases, err := LoadCases("examples/matrixos-skills.json")
	if err != nil {
		t.Fatalf("LoadCases(examples): %v", err)
	}
	if len(cases) < 3 {
		t.Fatalf("expected >= 3 starter cases, got %d", len(cases))
	}

	// Standalone fixture repo so tests remain 100% forkable outside matrixos.
	fixtureRepo := t.TempDir()
	for _, c := range cases {
		p := filepath.Join(fixtureRepo, filepath.FromSlash(c.Skill))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("# Skill\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var out strings.Builder
	if err := runCLI([]string{"validate", "--cases", "examples/matrixos-skills.json", "--repo", fixtureRepo}, &out, &out); err != nil {
		t.Fatalf("cli validate against fixture repo failed: %v", err)
	}
	if !strings.Contains(out.String(), "OK: validated") {
		t.Errorf("unexpected validate output: %q", out.String())
	}

	// When living inside matrixOS repo, also verify against the real parent repo.
	if _, err := os.Stat("../../.matrixos"); err == nil {
		out.Reset()
		if err := runCLI([]string{"validate", "--cases", "examples/matrixos-skills.json", "--repo", "../.."}, &out, &out); err != nil {
			t.Fatalf("cli validate against parent matrixOS repo failed: %v", err)
		}
	}

	// Extra positional args must be rejected.
	if err := runCLI([]string{"validate", "--cases", "examples/matrixos-skills.json", "extra"}, &out, &out); err == nil {
		t.Fatal("expected error for extra positional arguments")
	}
}

func TestEvalCaseValidateRejectsUnsafeInputs(t *testing.T) {
	base := EvalCase{
		ID:     "good-id",
		Skill:  ".agents/skills/demo/SKILL.md",
		Prompt: "do something",
		Rubric: []string{"must follow docs"},
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("valid case rejected: %v", err)
	}

	badCases := []struct {
		name   string
		mutate func(*EvalCase)
	}{
		{"bad id", func(c *EvalCase) { c.ID = "../evil" }},
		{"abs skill", func(c *EvalCase) { c.Skill = "/etc/passwd" }},
		{"traversal skill", func(c *EvalCase) { c.Skill = "../../secret" }},
		{"empty prompt", func(c *EvalCase) { c.Prompt = "   " }},
		{"empty rubric", func(c *EvalCase) { c.Rubric = nil }},
		{"bad min_score", func(c *EvalCase) { c.MinScore = 6 }},
		{"negative timeout", func(c *EvalCase) { c.TimeoutSeconds = -1 }},
		{"empty check cmd", func(c *EvalCase) { c.Checks = []CheckSpec{{Name: "a", Cmd: ""}} }},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			c := base
			tc.mutate(&c)
			if err := c.Validate(); err == nil {
				t.Errorf("expected validation error for %s", tc.name)
			}
		})
	}
}

func TestLoadCasesRejectsDuplicateIDsAcrossDir(t *testing.T) {
	dir := t.TempDir()
	suite := `{"name":"s","cases":[{"id":"dup","skill":"a/SKILL.md","prompt":"p","rubric":["r"]}]}`
	if err := os.WriteFile(filepath.Join(dir, "a.json"), []byte(suite), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.json"), []byte(suite), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadCases(dir); err == nil || !strings.Contains(err.Error(), "duplicate case id") {
		t.Fatalf("expected duplicate case id error, got %v", err)
	}
}
