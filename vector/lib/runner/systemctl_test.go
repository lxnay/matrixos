package runner

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestSystemctlRootEnv(t *testing.T) {
	base := []string{"PATH=/usr/bin", "SYSTEMCTL_SKIP_SYSV=0", "HOME=/root"}
	got := SystemctlRootEnv(base)
	want := []string{"PATH=/usr/bin", "HOME=/root", "SYSTEMCTL_SKIP_SYSV=1"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestRunSystemctlRoot(t *testing.T) {
	var captured *Cmd
	run := func(cmd *Cmd) error {
		captured = cmd
		return nil
	}
	args := []string{"--root=/sysroot/test", "enable", "--", "foo.service"}
	if err := RunSystemctlRoot(run, args, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatalf("RunSystemctlRoot failed: %v", err)
	}
	if captured == nil || captured.Name != "systemctl" || !slices.Equal(captured.Args, args) {
		t.Fatalf("unexpected command: %+v", captured)
	}
	if !slices.Contains(captured.Env, "SYSTEMCTL_SKIP_SYSV=1") {
		t.Fatalf("expected SYSTEMCTL_SKIP_SYSV=1 in env: %v", captured.Env)
	}

	errBoom := errors.New("boom")
	err := RunSystemctlRoot(func(*Cmd) error { return errBoom }, args, nil, nil)
	if err == nil || !errors.Is(err, errBoom) || !strings.Contains(err.Error(), "systemctl --root=/sysroot/test") {
		t.Fatalf("expected wrapped systemctl error, got %v", err)
	}
}

