package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func makeTestCert(t *testing.T) (pemBytes, derBytes, derPrivBytes []byte) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "matrixos-test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), der, pkcs8
}

func TestInitCustomProfileSkeleton_Idempotent(t *testing.T) {
	if err := InitCustomProfileSkeleton(""); err == nil {
		t.Fatal("expected error for empty dir")
	}

	dir := filepath.Join(t.TempDir(), "my-profile")
	if err := InitCustomProfileSkeleton(dir); err != nil {
		t.Fatalf("InitCustomProfileSkeleton: %v", err)
	}
	for _, rel := range []string{"profile.conf", "flatpaks.txt", "usr", "etc"} {
		if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
			t.Errorf("missing %s: %v", rel, err)
		}
	}

	// Symlinked subdir inside profile dir must be refused.
	symProfile := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(symProfile, "usr")); err != nil {
		t.Fatal(err)
	}
	if err := InitCustomProfileSkeleton(symProfile); err == nil {
		t.Error("expected refusal for symlinked usr subdir")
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

	// Symlinked profile.conf must be refused instead of silently skipped.
	symConfDir := t.TempDir()
	if err := os.Symlink(filepath.Join(dir, "profile.conf"), filepath.Join(symConfDir, "profile.conf")); err != nil {
		t.Fatal(err)
	}
	if err := InitCustomProfileSkeleton(symConfDir); err == nil {
		t.Error("expected refusal for symlinked profile.conf")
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
	if err := os.Symlink(t.TempDir(), symDir); err != nil {
		t.Fatal(err)
	}
	if err := app.OpenCustomProfileItem(symDir, ""); err == nil {
		t.Error("expected error for symlinked profile dir")
	}
}

func TestValidatePublicCertFile_RefusesPrivateKeys(t *testing.T) {
	pemCert, derCert, derPriv := makeTestCert(t)
	dir := t.TempDir()

	for name, data := range map[string][]byte{
		"db.key":            derPriv,
		"fake.pem":          pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: derPriv}),
		"relabelled.pem":    pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: derPriv}),
		"trailing-junk.pem": append(append([]byte{}, pemCert...), []byte("-----BEGIN PRIVATE KEY-----\ntruncated")...),
		"leading-priv.pem":  append([]byte("-----BEGIN PRIVATE KEY-----\ntruncated\n"), pemCert...),
		"interleaved.pem":   append(append(append([]byte{}, pemCert...), []byte("secret-bytes\n")...), pemCert...),
		"fake-pubkey.pem":   pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: derPriv}),
		"fake.der":          derPriv,
		"esl.esl":           derCert,
		"garbage.pem":       []byte("not a pem cert"),
		"auth.auth":         derCert,
	} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := validatePublicCertFile(p); err == nil {
			t.Errorf("expected refusal for %s", name)
		}
	}

	for name, data := range map[string][]byte{
		"db.pem":  pemCert,
		"kek.der": derCert,
	} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := validatePublicCertFile(p); err != nil {
			t.Errorf("valid public cert %s rejected: %v", name, err)
		}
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
	pemCert, derCert, _ := makeTestCert(t)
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
SecureBootKekPublicKey = secureboot/keys/KEK/KEK.der
`
	if err := os.WriteFile(filepath.Join(confDir, "matrixos.conf"), []byte(confContent), 0o644); err != nil {
		t.Fatal(err)
	}
	priv := t.TempDir()
	dbPem := filepath.Join(priv, "secureboot", "keys", "db", "db.pem")
	kekDer := filepath.Join(priv, "secureboot", "keys", "KEK", "KEK.der")
	for p, data := range map[string][]byte{dbPem: pemCert, kekDer: derCert} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	dest := t.TempDir()
	exported, err := ExportSecureBootCerts(BuilderConfig{LocalRepoPath: repo, PrivateKeysDir: priv}, dest)
	if err != nil {
		t.Fatalf("ExportSecureBootCerts: %v", err)
	}
	if len(exported) != 2 || exported[0] != "matrixos-secureboot-cert.pem" || exported[1] != "matrixos-secureboot-kek.der" {
		t.Fatalf("unexpected exported certs: %v", exported)
	}
	for _, name := range exported {
		if _, err := os.Stat(filepath.Join(dest, name)); err != nil {
			t.Errorf("missing exported cert %s: %v", name, err)
		}
	}

	// Symlinked parent dir inside PrivateKeysDir must be refused.
	symPriv := t.TempDir()
	if err := os.Symlink(filepath.Join(priv, "secureboot"), filepath.Join(symPriv, "secureboot")); err != nil {
		t.Fatal(err)
	}
	if _, err := ExportSecureBootCerts(BuilderConfig{LocalRepoPath: repo, PrivateKeysDir: symPriv}, t.TempDir()); err == nil {
		t.Error("expected refusal for symlinked parent dir in PrivateKeysDir")
	}

	// Pre-existing second target must fail without leaving partial first export.
	partialDest := t.TempDir()
	if err := os.WriteFile(filepath.Join(partialDest, "matrixos-secureboot-kek.der"), []byte("existing"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ExportSecureBootCerts(BuilderConfig{LocalRepoPath: repo, PrivateKeysDir: priv}, partialDest); err == nil {
		t.Error("expected error when second destination file already exists")
	}
	if _, err := os.Lstat(filepath.Join(partialDest, "matrixos-secureboot-cert.pem")); !os.IsNotExist(err) {
		t.Errorf("first cert should not be left behind on failed export, got err=%v", err)
	}

	// Arbitrary PEM headers must be stripped in exported output.
	block, _ := pem.Decode(pemCert)
	hdrCert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Headers: map[string]string{"X-Leak": "secret"}, Bytes: block.Bytes})
	if err := os.WriteFile(dbPem, hdrCert, 0o644); err != nil {
		t.Fatal(err)
	}
	sanitizedDest := t.TempDir()
	if _, err := ExportSecureBootCerts(BuilderConfig{LocalRepoPath: repo, PrivateKeysDir: priv}, sanitizedDest); err != nil {
		t.Fatalf("ExportSecureBootCerts header strip: %v", err)
	}
	gotPem, err := os.ReadFile(filepath.Join(sanitizedDest, "matrixos-secureboot-cert.pem"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(gotPem), "X-Leak") || strings.Contains(string(gotPem), "secret") {
		t.Errorf("exported PEM retained untrusted header: %s", gotPem)
	}

	// Symlinked absolute PrivateGitRepoPath (with PrivateKeysDir empty) must be refused.
	symRootRepo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(symRootRepo, "conf"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(symRootRepo, ".matrixos"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	symPrivRoot := filepath.Join(t.TempDir(), "priv-link")
	if err := os.Symlink(priv, symPrivRoot); err != nil {
		t.Fatal(err)
	}
	symConf := "[matrixOS]\nPrivateGitRepoPath = " + symPrivRoot + "\n[Seeder]\nSecureBootPublicKey = " + filepath.Join(symPrivRoot, "secureboot/keys/db/db.pem") + "\nSecureBootKekPublicKey = " + filepath.Join(symPrivRoot, "secureboot/keys/KEK/KEK.der") + "\n"
	if err := os.WriteFile(filepath.Join(symRootRepo, "conf", "matrixos.conf"), []byte(symConf), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ExportSecureBootCerts(BuilderConfig{LocalRepoPath: symRootRepo}, t.TempDir()); err == nil {
		t.Error("expected refusal for symlinked PrivateGitRepoPath root")
	}
}
