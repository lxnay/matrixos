// Package testutil provides shared helpers imported exclusively by *_test.go files.
package testutil

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"matrixos/vector/lib/runner"
)

const testInUserNSEnv = "MATRIXOS_TEST_IN_USERNS"

// anchoredTestRunPattern anchors each '/'-separated segment of name so
// go test's splitRegexp matches the exact test or subtest name.
func anchoredTestRunPattern(name string) string {
	parts := strings.Split(name, "/")
	for i, part := range parts {
		parts[i] = "^" + regexp.QuoteMeta(part) + "$"
	}
	return strings.Join(parts, "/")
}

// RunInUserNSForTest ensures the calling test executes with UID 0 and a private
// mount namespace. When already UID 0 it returns false so the caller runs the
// test body directly. Otherwise it re-executes the current test binary inside
// `unshare -Urm` and returns true (or skips cleanly if `unshare -Urm` is
// unavailable in the current environment).
func RunInUserNSForTest(t *testing.T) bool {
	t.Helper()
	if os.Getuid() == 0 {
		return false
	}
	if os.Getenv(testInUserNSEnv) == "1" {
		t.Skip("skipping test: still non-root inside unshare -Urm")
	}
	if probeOut, err := exec.CommandContext(t.Context(), "unshare", "-Urm", "true").CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(probeOut))
		if msg != "" {
			t.Skipf("skipping test: requires root or unshare -Urm (%v: %s)", err, msg)
		}
		t.Skipf("skipping test: requires root or unshare -Urm (%v)", err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("failed to resolve test executable: %v", err)
	}
	args := []string{"-Urm", exe, "-test.run=" + anchoredTestRunPattern(t.Name())}
	if testing.Short() {
		args = append(args, "-test.short")
	}
	if testing.Verbose() {
		args = append(args, "-test.v")
	}
	cmd := exec.CommandContext(t.Context(), "unshare", args...)
	cmd.Env = runner.WithEnvVar(os.Environ(), testInUserNSEnv, "1")
	out, err := cmd.CombinedOutput()
	outStr := strings.TrimRight(string(out), "\n")
	if err != nil {
		t.Fatalf("test failed inside unshare -Urm: %v\n%s", err, outStr)
	}
	if testing.Verbose() && outStr != "" {
		if strings.Contains(outStr, "--- SKIP:") {
			t.Skipf("\n%s", outStr)
		}
		t.Logf("\n%s", outStr)
	}
	return true
}
