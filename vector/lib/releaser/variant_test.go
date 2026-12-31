package releaser

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"matrixos/vector/lib/config"
	"matrixos/vector/lib/ostree"
	"matrixos/vector/lib/runner"
	"matrixos/vector/lib/seeder"
)

func writeVariantFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func baseVariantTestConfig(root string) *config.MockConfig {
	return &config.MockConfig{
		Items: map[string][]string{
			"matrixOS.Root":                      {root},
			"matrixOS.OsName":                    {"matrixos"},
			"matrixOS.DefaultUsername":           {"matrix"},
			"matrixOS.DefaultPrivateGitRepoPath": {"/etc/matrixos-private"},
			"Releaser.Hostname":                  {"matrixos"},
			"Releaser.HooksDir":                  {filepath.Join(root, "release", "hooks")},
			"Releaser.VariantsDir":               {filepath.Join(root, "release", "variants")},
			"Ostree.FullBranchSuffix":            {"full"},
		},
	}
}

func TestLoadVariant_ValidAndErrors(t *testing.T) {
	root := t.TempDir()
	vDir := filepath.Join(root, "gnome-htpc")
	writeVariantFile(t, filepath.Join(vDir, "variant.conf"), "[Variant]\nBaseSeeder=20-gnome\nHostname=htpc-box\n", 0o644)
	writeVariantFile(t, filepath.Join(vDir, "rootfs", "usr", "local", "bin", "tv"), "#!/bin/sh\n", 0o755)
	writeVariantFile(t, filepath.Join(vDir, "services.conf"), "unmask foo.service\nenable htpc.service\n", 0o644)
	writeVariantFile(t, filepath.Join(vDir, "hook.sh"), "#!/bin/sh\nexit 0\n", 0o755)

	v, err := LoadVariant(vDir)
	if err != nil {
		t.Fatalf("LoadVariant failed: %v", err)
	}
	if v.Name != "gnome-htpc" || v.BaseSeeder != "20-gnome" || v.Hostname != "htpc-box" {
		t.Fatalf("unexpected variant metadata: %+v", v)
	}
	if !v.HasRootfs || !v.HasServices || !v.HasHook {
		t.Fatalf("expected all optional entries detected: %+v", v)
	}

	cases := []struct {
		name    string
		setup   func(t *testing.T, dir string)
		wantErr string
	}{
		{
			name: "invalid name uppercase",
			setup: func(t *testing.T, dir string) {
				writeVariantFile(t, filepath.Join(dir, "variant.conf"), "[Variant]\nBaseSeeder=20-gnome\n", 0o644)
			},
			wantErr: "invalid variant name",
		},
		{
			name: "unknown section",
			setup: func(t *testing.T, dir string) {
				writeVariantFile(t, filepath.Join(dir, "variant.conf"), "[Bad]\nBaseSeeder=20-gnome\n", 0o644)
			},
			wantErr: "unknown section",
		},
		{
			name: "unknown key",
			setup: func(t *testing.T, dir string) {
				writeVariantFile(t, filepath.Join(dir, "variant.conf"), "[Variant]\nBaseSeeder=20-gnome\nExtra=1\n", 0o644)
			},
			wantErr: "unknown key",
		},
		{
			name: "missing BaseSeeder",
			setup: func(t *testing.T, dir string) {
				writeVariantFile(t, filepath.Join(dir, "variant.conf"), "[Variant]\nHostname=ok\n", 0o644)
			},
			wantErr: "BaseSeeder",
		},
		{
			name: "invalid Hostname",
			setup: func(t *testing.T, dir string) {
				writeVariantFile(t, filepath.Join(dir, "variant.conf"), "[Variant]\nBaseSeeder=20-gnome\nHostname=-bad\n", 0o644)
			},
			wantErr: "invalid hostname",
		},
		{
			name: "non-executable hook",
			setup: func(t *testing.T, dir string) {
				writeVariantFile(t, filepath.Join(dir, "variant.conf"), "[Variant]\nBaseSeeder=20-gnome\n", 0o644)
				writeVariantFile(t, filepath.Join(dir, "hook.sh"), "#!/bin/sh\n", 0o644)
			},
			wantErr: "executable",
		},
		{
			name: "invalid service action",
			setup: func(t *testing.T, dir string) {
				writeVariantFile(t, filepath.Join(dir, "variant.conf"), "[Variant]\nBaseSeeder=20-gnome\n", 0o644)
				writeVariantFile(t, filepath.Join(dir, "services.conf"), "destroy foo.service\n", 0o644)
			},
			wantErr: "unrecognized action",
		},
		{
			name: "symlink rootfs rejected",
			setup: func(t *testing.T, dir string) {
				writeVariantFile(t, filepath.Join(dir, "variant.conf"), "[Variant]\nBaseSeeder=20-gnome\n", 0o644)
				_ = os.Symlink(t.TempDir(), filepath.Join(dir, "rootfs"))
			},
			wantErr: "real directory",
		},
		{
			name: "symlink variant.conf rejected",
			setup: func(t *testing.T, dir string) {
				target := filepath.Join(t.TempDir(), "variant.conf")
				writeVariantFile(t, target, "[Variant]\nBaseSeeder=20-gnome\n", 0o644)
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				_ = os.Symlink(target, filepath.Join(dir, "variant.conf"))
			},
			wantErr: "regular file",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			name := "valid-variant"
			if tc.name == "invalid name uppercase" {
				name = "BadName"
			}
			d := filepath.Join(t.TempDir(), name)
			tc.setup(t, d)
			_, err := LoadVariant(d)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("expected error containing %q, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestDetectVariants_AndResolveBaseRef(t *testing.T) {
	root := t.TempDir()
	cfg := baseVariantTestConfig(root)
	seeders := []seeder.SeederInfo{
		{Name: "10-server"},
		{Name: "20-gnome"},
	}

	// Missing VariantsDir returns nil, nil cleanly.
	if got, err := DetectVariants(cfg, seeders); err != nil || len(got) != 0 {
		t.Fatalf("expected empty variants on missing dir, got %v (%v)", got, err)
	}

	varDir := filepath.Join(root, "release", "variants")
	writeVariantFile(t, filepath.Join(varDir, "README.md"), "ignored", 0o644)
	writeVariantFile(t, filepath.Join(varDir, "server-nas", "variant.conf"), "[Variant]\nBaseSeeder=10-server\n", 0o644)
	writeVariantFile(t, filepath.Join(varDir, "gnome-htpc", "variant.conf"), "[Variant]\nBaseSeeder=20-gnome\n", 0o644)

	variants, err := DetectVariants(cfg, seeders)
	if err != nil {
		t.Fatalf("DetectVariants failed: %v", err)
	}
	if len(variants) != 2 || variants[0].Name != "gnome-htpc" || variants[1].Name != "server-nas" {
		t.Fatalf("unexpected variants: %+v", variants)
	}

	// ResolveVariantBaseRef works with and without remote prefix.
	base, ok, err := ResolveVariantBaseRef(cfg, "origin:matrixos/amd64/dev/gnome-htpc")
	if err != nil || !ok || base != "origin:matrixos/amd64/dev/gnome" {
		t.Fatalf("ResolveVariantBaseRef got (%q, %v, %v)", base, ok, err)
	}
	if _, ok, err := ResolveVariantBaseRef(cfg, "matrixos/amd64/dev/gnome"); err != nil || ok {
		t.Fatalf("expected non-variant ref false, got (%v, %v)", ok, err)
	}

	// Reject collision with base seeder shortname.
	writeVariantFile(t, filepath.Join(varDir, "gnome", "variant.conf"), "[Variant]\nBaseSeeder=20-gnome\n", 0o644)
	if _, err := DetectVariants(cfg, seeders); err == nil || !strings.Contains(err.Error(), "collides") {
		t.Fatalf("expected collision error, got %v", err)
	}
	_ = os.RemoveAll(filepath.Join(varDir, "gnome"))

	// Reject -full suffix.
	writeVariantFile(t, filepath.Join(varDir, "gnome-full", "variant.conf"), "[Variant]\nBaseSeeder=20-gnome\n", 0o644)
	if _, err := DetectVariants(cfg, seeders); err == nil || !strings.Contains(err.Error(), "full branch suffix") {
		t.Fatalf("expected -full suffix error, got %v", err)
	}
	_ = os.RemoveAll(filepath.Join(varDir, "gnome-full"))

	// LoadVariantByName rejects path traversal and validates repo rules.
	for _, bad := range []string{"../gnome-htpc", "sub/gnome-htpc", "BadName"} {
		if _, err := LoadVariantByName(cfg, bad, seeders); err == nil || !strings.Contains(err.Error(), "invalid variant name") {
			t.Fatalf("LoadVariantByName(%q) expected invalid variant name error, got %v", bad, err)
		}
	}
	if _, err := LoadVariantByName(cfg, "gnome-htpc", seeders); err != nil {
		t.Fatalf("LoadVariantByName(gnome-htpc) failed: %v", err)
	}
}

func TestReleaserVariant_ServicesHostnameAndHooks(t *testing.T) {
	root := t.TempDir()
	imageDir := filepath.Join(root, "image")
	if err := os.MkdirAll(filepath.Join(imageDir, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	vDir := filepath.Join(root, "release", "variants", "gnome-htpc")
	writeVariantFile(t, filepath.Join(vDir, "variant.conf"), "[Variant]\nBaseSeeder=20-gnome\nHostname=htpc-living\n", 0o644)
	writeVariantFile(t, filepath.Join(vDir, "services.conf"), "unmask foo.service\nenable htpc.service\ndisable cups.service\n", 0o644)
	writeVariantFile(t, filepath.Join(vDir, "hook.sh"), "#!/bin/sh\necho variant\n", 0o755)
	writeVariantFile(t, filepath.Join(root, "release", "services", "matrixos", "amd64", "dev", "gnome.conf"), "enable cups.service\nmask foo.service\n", 0o644)
	writeVariantFile(t, filepath.Join(root, "release", "hooks", "matrixos", "amd64", "dev", "gnome.sh"), "#!/bin/sh\necho base\n", 0o755)

	v, err := LoadVariant(vDir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := baseVariantTestConfig(root)
	ot := &ostree.MockOstree{Ref_: "matrixos/amd64/dev/gnome-htpc"}
	r, err := NewReleaser(cfg, ot, &NewReleaserOptions{
		ImageDir: imageDir,
		Ref:      "matrixos/amd64/dev/gnome-htpc",
		Variant:  v,
	})
	if err != nil {
		t.Fatal(err)
	}
	var calls []*runner.Cmd
	r.runner = func(cmd *runner.Cmd) error {
		calls = append(calls, cmd)
		return nil
	}
	r.SetStdout(&bytes.Buffer{})
	r.SetStderr(&bytes.Buffer{})

	if err := r.SetupHostname(); err != nil {
		t.Fatalf("SetupHostname failed: %v", err)
	}
	if got, _ := os.ReadFile(filepath.Join(imageDir, "etc", "hostname")); string(got) != "htpc-living\n" {
		t.Fatalf("hostname got %q, want htpc-living\\n", got)
	}

	if err := r.SetupServices(); err != nil {
		t.Fatalf("SetupServices failed: %v", err)
	}
	var gotArgs [][]string
	for _, c := range calls {
		if c.Name != "systemctl" {
			t.Fatalf("unexpected cmd %s", c.Name)
		}
		gotArgs = append(gotArgs, c.Args)
	}
	wantArgs := [][]string{
		{"--root=" + imageDir, "enable", "--", "cups.service"},
		{"--root=" + imageDir, "mask", "--", "foo.service"},
		{"--root=" + imageDir, "unmask", "--", "foo.service"},
		{"--root=" + imageDir, "enable", "--", "htpc.service"},
		{"--root=" + imageDir, "disable", "--", "cups.service"},
	}
	if len(gotArgs) != len(wantArgs) {
		t.Fatalf("systemctl calls got %v, want %v", gotArgs, wantArgs)
	}
	for i := range wantArgs {
		if !slices.Equal(gotArgs[i], wantArgs[i]) {
			t.Errorf("call %d: got %v, want %v", i, gotArgs[i], wantArgs[i])
		}
	}

	calls = nil
	if err := r.ReleaseHook(); err != nil {
		t.Fatalf("ReleaseHook failed: %v", err)
	}
	if len(calls) != 2 {
		t.Fatalf("expected 2 hook calls (base + variant), got %d", len(calls))
	}
	if !strings.HasSuffix(calls[0].Name, "gnome.sh") || !strings.HasSuffix(calls[1].Name, "hook.sh") {
		t.Fatalf("unexpected hook order: %s, %s", calls[0].Name, calls[1].Name)
	}
	for _, c := range calls {
		if !slices.Contains(c.Env, "BASE_REF=matrixos/amd64/dev/gnome") ||
			!slices.Contains(c.Env, "VARIANT_NAME=gnome-htpc") ||
			!slices.Contains(c.Env, "REF=matrixos/amd64/dev/gnome-htpc") {
			t.Errorf("hook %s missing variant env vars: %v", c.Name, c.Env)
		}
	}
}

func TestParallelRelease_VariantsUseIsolatedStagingDirs(t *testing.T) {
	origFactory := newReleaserForWorker
	origMkdir := mkdirAll
	defer func() {
		newReleaserForWorker = origFactory
		mkdirAll = origMkdir
	}()
	mkdirAll = func(string, os.FileMode) error { return nil }

	var mu sync.Mutex
	seen := make(map[string]string)
	newReleaserForWorker = func(cfg config.IConfig, ot ostree.IOstree, opts *NewReleaserOptions) (workerReleaser, error) {
		mr := &mockWorkerReleaser{
			ref: opts.Ref,
			onBuild: func(ref, imageDir string) {
				mu.Lock()
				seen[ref] = imageDir
				mu.Unlock()
				if opts.OnBranchCommitted != nil {
					opts.OnBranchCommitted(ref)
				}
			},
		}
		return mr, nil
	}

	baseSeeder := seeder.SeederInfo{Name: "20-gnome"}
	v1 := VariantInfo{Name: "gnome-htpc", BaseSeeder: "20-gnome"}
	v2 := VariantInfo{Name: "gnome-dev", BaseSeeder: "20-gnome"}

	ot := &ostree.MockOstree{OsName_: "matrixos", Arch_: "amd64"}
	cfg := baseVariantTestConfig(t.TempDir())
	var released []string
	err := ParallelRelease(context.Background(), &ParallelReleaseOptions{
		Seeders:      []seeder.SeederInfo{baseSeeder},
		Variants:     []VariantInfo{v1, v2},
		BaseSeeders:  []seeder.SeederInfo{baseSeeder},
		Parallelism:  3,
		ReleaseStage: "dev",
		Config:       cfg,
		Ostree:       ot,
		NewStdoutWriter: func(string) io.Writer {
			return io.Discard
		},
		NewStderrWriter: func(string) io.Writer {
			return io.Discard
		},
		PushCleanup: func(func()) {},
		FindChrootDir: func(seeder.SeederInfo) (string, error) {
			return "/chroots/gnome-20261231", nil
		},
		OnReleaseDone: func(branch string) error {
			released = append(released, branch)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("ParallelRelease failed: %v", err)
	}
	wantDirs := map[string]string{
		"matrixos/amd64/dev/gnome":      "/chroots/gnome-20261231.ostree_rootfs",
		"matrixos/amd64/dev/gnome-htpc": "/chroots/gnome-20261231--gnome-htpc.ostree_rootfs",
		"matrixos/amd64/dev/gnome-dev":  "/chroots/gnome-20261231--gnome-dev.ostree_rootfs",
	}
	for ref, wantDir := range wantDirs {
		if seen[ref] != wantDir {
			t.Errorf("ref %s imageDir = %q, want %q", ref, seen[ref], wantDir)
		}
	}
	if len(released) != 3 {
		t.Fatalf("expected 3 released branches, got %v", released)
	}
}

type mockWorkerReleaser struct {
	ref      string
	imageDir string
	onBuild  func(ref, imageDir string)
}

func (m *mockWorkerReleaser) SetStdout(io.Writer)                          {}
func (m *mockWorkerReleaser) SetStderr(io.Writer)                          {}
func (m *mockWorkerReleaser) Print(string, ...any)                         {}
func (m *mockWorkerReleaser) ExecuteWithReleaseLock(fn func() error) error { return fn() }
func (m *mockWorkerReleaser) Cleanup()                                     {}
func (m *mockWorkerReleaser) SetChrootDir(string)                          {}
func (m *mockWorkerReleaser) SetImageDir(dir string) error {
	m.imageDir = dir
	return nil
}
func (m *mockWorkerReleaser) Build() error {
	if m.onBuild != nil {
		m.onBuild(m.ref, m.imageDir)
	}
	return nil
}
