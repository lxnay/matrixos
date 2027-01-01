package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitCustomProfileSkeleton_Idempotent(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "my-profile")
	if err := InitCustomProfileSkeleton(dir); err != nil {
		t.Fatalf("InitCustomProfileSkeleton: %v", err)
	}
	for _, rel := range []string{"profile.conf", "flatpaks.txt", "usr", "etc"} {
		if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
			t.Errorf("missing %s: %v", rel, err)
		}
	}

	// Custom content must not be overwritten on re-run.
	customConf := "[Profile]\nHostname = keep-me\n"
	if err := os.WriteFile(filepath.Join(dir, "profile.conf"), []byte(customConf), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := InitCustomProfileSkeleton(dir); err != nil {
		t.Fatalf("second InitCustomProfileSkeleton: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "profile.conf"))
	if err != nil || string(got) != customConf {
		t.Fatalf("profile.conf overwritten: got %q, want %q", got, customConf)
	}

	// Skeleton validates cleanly through InspectCustomProfileDir.
	summary := InspectCustomProfileDir(dir)
	if !summary.Valid {
		t.Errorf("skeleton should be valid, got error: %s", summary.Error)
	}
}

func TestOpenCustomProfileItem_RejectsBadItemsAndSymlinks(t *testing.T) {
	var opened []string
	app := &App{openPathFn: func(p string) error { opened = append(opened, p); return nil }}
	dir := t.TempDir()
	if err := InitCustomProfileSkeleton(dir); err != nil {
		t.Fatal(err)
	}
	if err := app.OpenCustomProfileItem(dir, "profile.conf"); err != nil {
		t.Fatalf("open profile.conf: %v", err)
	}
	if len(opened) != 1 || opened[0] != filepath.Join(dir, "profile.conf") {
		t.Fatalf("unexpected opened: %v", opened)
	}
	if err := app.OpenCustomProfileItem(dir, "../etc/passwd"); err == nil {
		t.Error("expected error for unsupported item")
	}

	symDir := filepath.Join(t.TempDir(), "sym")
	if err := os.WriteFile(symDir, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(symDir)
	outside := t.TempDir()
	if err := os.Symlink(outside, symDir); err != nil {
		t.Fatal(err)
	}
	if err := app.OpenCustomProfileItem(symDir, ""); err == nil {
		t.Error("expected error for symlinked profile dir")
	}
}

func TestValidatePublicCertFile_RefusesPrivateKeys(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "db.key")
	if err := os.WriteFile(keyPath, []byte("data"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := validatePublicCertFile(keyPath); err == nil {
		t.Error("expected refusal for .key extension")
	}

	sneakyPem := filepath.Join(dir, "fake.pem")
	if err := os.WriteFile(sneakyPem, []byte("-----BEGIN PRIVATE KEY-----\nabc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := validatePublicCertFile(sneakyPem); err == nil {
		t.Error("expected refusal for PRIVATE KEY header")
	}

	pubPem := filepath.Join(dir, "db.pem")
	if err := os.WriteFile(pubPem, []byte("-----BEGIN CERTIFICATE-----\nabc\n-----END CERTIFICATE-----\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := validatePublicCertFile(pubPem); err != nil {
		t.Errorf("valid public cert rejected: %v", err)
	}
}

func TestBuildKeygenTerminalCmd(t *testing.T) {
	priv := t.TempDir()
	makeSh := filepath.Join(priv, "make.sh")
	if err := os.WriteFile(makeSh, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	args, err := buildKeygenTerminalCmd(BuilderConfig{PrivateKeysDir: priv})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(args, " "), "./make.sh") || args[len(args)-1] != priv {
		t.Errorf("unexpected keygen args: %v", args)
	}

	// Missing private/ falls back to bootstrap instructions.
	args, err = buildKeygenTerminalCmd(BuilderConfig{LocalRepoPath: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(args, " "), "matrixos-private-example") {
		t.Errorf("expected bootstrap instructions, got %v", args)
	}
}

func TestExportSecureBootCerts(t *testing.T) {
	repo := t.TempDir()
	confDir := filepath.Join(repo, "conf")
	if err := os.MkdirAll(confDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".matrixos"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	confContent := `[matrixOS]
PrivateGitRepoPath = private
[Seeder]
SecureBootPublicKey = secureboot/keys/db/db.pem
SecureBootKekPublicKey = secureboot/keys/KEK/KEK.pem
`
	if err := os.WriteFile(filepath.Join(confDir, "matrixos.conf"), []byte(confContent), 0o644); err != nil {
		t.Fatal(err)
	}
	priv := t.TempDir()
	dbPem := filepath.Join(priv, "secureboot", "keys", "db", "db.pem")
	kekPem := filepath.Join(priv, "secureboot", "keys", "KEK", "KEK.pem")
	for _, p := range []string{dbPem, kekPem} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("-----BEGIN CERTIFICATE-----\nCERT\n-----END CERTIFICATE-----\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	dest := t.TempDir()
	exported, err := ExportSecureBootCerts(BuilderConfig{LocalRepoPath: repo, PrivateKeysDir: priv}, dest)
	if err != nil {
		t.Fatalf("ExportSecureBootCerts: %v", err)
	}
	if len(exported) != 2 {
		t.Fatalf("expected 2 exported certs, got %v", exported)
	}
	for _, name := range exported {
		if _, err := os.Stat(filepath.Join(dest, name)); err != nil {
			t.Errorf("missing exported cert %s: %v", name, err)
		}
	}
}
