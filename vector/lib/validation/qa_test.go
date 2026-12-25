package validation

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"math/big"
	"matrixos/vector/lib/config"
	"matrixos/vector/lib/filesystems"
	"matrixos/vector/lib/runner"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
)

// fakeExecChrootOutput mocks filesystems.ExecChrootOutput for tests.
func fakeExecChrootOutput(c *runner.ChrootCmd) ([]byte, error) {
	allArgs := strings.Join(c.Args, " ")
	if c.Name == "modinfo" && strings.Contains(allArgs, "-F sig_key") {
		return []byte(os.Getenv("MOCK_SIG_KEY")), nil
	}
	if c.Name == "which" {
		return []byte("/usr/bin/" + c.Args[len(c.Args)-1]), nil
	}
	return nil, fmt.Errorf("unknown mock chroot command: %s %s", c.Name, allArgs)
}

func setupMockChrootOutput(t *testing.T) {
	orig := filesystems.ExecChrootOutput
	filesystems.ExecChrootOutput = runner.ChrootOutputFunc(fakeExecChrootOutput)
	t.Cleanup(func() { filesystems.ExecChrootOutput = orig })
}

func TestCheckMatrixOSPrivate(t *testing.T) {
	tmp := t.TempDir()
	cfg := &config.MockConfig{Items: map[string][]string{
		"matrixOS.PrivateGitRepoPath": {tmp},
	}}
	q, _ := New(cfg)

	if err := q.CheckMatrixOSPrivate(); err != nil {
		t.Fatalf("expected nil for existing dir, got %v", err)
	}

	// non-existent
	cfg.Items["matrixOS.PrivateGitRepoPath"] = []string{filepath.Join(tmp, "nope")}
	if err := q.CheckMatrixOSPrivate(); err == nil {
		t.Fatalf("expected error for missing dir, got nil")
	}
}

func TestCheckNumberOfKernels(t *testing.T) {
	tmp := t.TempDir()
	// create usr/lib/modules/v1/vmlinuz
	p := filepath.Join(tmp, "usr/lib/modules/v1")
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	v := filepath.Join(p, "vmlinuz")
	if err := os.WriteFile(v, []byte("dummy"), 0o644); err != nil {
		t.Fatal(err)
	}

	q, _ := New(&config.MockConfig{})
	if err := q.CheckNumberOfKernels(tmp, 1); err != nil {
		t.Fatalf("expected nil when count matches, got %v", err)
	}
	if err := q.CheckNumberOfKernels(tmp, 2); err == nil {
		t.Fatalf("expected error when count mismatches, got nil")
	}
}

func TestVerifyEnvironmentSetup(t *testing.T) {
	tmp := t.TempDir()
	// create a directory that will be used as dir arg
	d := "/usr/share/shim"
	if err := os.MkdirAll(filepath.Join(tmp, d), 0o755); err != nil {
		t.Fatal(err)
	}
	// create a /bin/sh inside the temp image
	binsh := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(binsh, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(binsh, "sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// choose an executable that exists (sh) and a path-like executable inside image
	exes := []string{"sh", "/bin/sh"}
	dirs := []string{d}
	// Since verifyEnvironmentSetup is now private or just used internally by methods that are on QA,
	// but verifyEnvironmentSetup itself is a plain function in my last edit?
	// Let's check `qa.go` content. I kept it as a private function `verifyEnvironmentSetup`.
	// So I can test it directly if I am in the same package.
	if err := verifyEnvironmentSetup(tmp, exes, dirs); err != nil {
		t.Fatalf("expected nil environment setup, got %v", err)
	}
}

func TestCheckSecureBoot(t *testing.T) {
	setupMockChrootOutput(t)

	tmp := t.TempDir()
	// Create dummy usb-storage.ko
	modDir := filepath.Join(tmp, "lib/modules/5.15.0")
	if err := os.MkdirAll(modDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modDir, "usb-storage.ko"), []byte("dummy"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create dummy cert
	priv, _ := rsa.GenerateKey(rand.Reader, 2048)
	serialNumber := big.NewInt(123456)
	template := x509.Certificate{
		SerialNumber: serialNumber,
	}
	certDer, _ := x509.CreateCertificate(rand.Reader, &template, &template, &priv.PublicKey, priv)
	certPem := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDer})
	certPath := filepath.Join(tmp, "cert.pem")
	if err := os.WriteFile(certPath, certPem, 0o644); err != nil {
		t.Fatal(err)
	}

	// We expect the mock command to return the serial: 01:e2:40 (123456 in hex)
	// OpenSSL serial format is usually lower case hex colon separated.
	// 123456 = 0x1E240 => 01:e2:40 (even lengthed).
	os.Setenv("MOCK_SIG_KEY", "01:e2:40")
	defer os.Unsetenv("MOCK_SIG_KEY")

	q, err := New(&config.MockConfig{})
	if err != nil {
		t.Fatal(err)
	}

	if err := q.CheckSecureBoot(tmp, certPath); err != nil {
		t.Fatalf("expected nil for matching serial, got %v", err)
	}

	// Mismatch
	os.Setenv("MOCK_SIG_KEY", "aa:bb:cc")
	if err := q.CheckSecureBoot(tmp, certPath); err == nil {
		t.Fatalf("expected error for mismatched serial, got nil")
	}
}

func TestVerifyWrappers(t *testing.T) {
	tmp := t.TempDir()
	cfg := &config.MockConfig{Items: map[string][]string{
		"matrixOS.PrivateGitRepoPath": {tmp},
	}}
	q, _ := New(cfg)

	// We can't easily test success without creating TONS of binaries files inside tmp
	// But we can test failure if dir is empty (which it is)

	// Create minimal structure to avoid "imagedir missing" error
	if err := q.VerifyDistroRootfsEnvironmentSetup(tmp); err == nil {
		t.Fatalf("expected error for empty image dir (missing binaries), got nil")
	}
	// We expect VerifySeederEnvironmentSetup to look for chroot etc.
	if err := q.VerifySeederEnvironmentSetup(tmp); err == nil {
		t.Fatalf("expected error for empty image dir, got nil")
	}
}

func TestQA_BugsReproducers(t *testing.T) {
	t.Run("VerifyEnvironmentSetupRejectsDirectoryAsExecutable", func(t *testing.T) {
		tmp := t.TempDir()
		// Create a directory named /usr/bin/fakeexe (mode 0755 has 0111 bits set!).
		if err := os.MkdirAll(filepath.Join(tmp, "usr/bin/fakeexe"), 0o755); err != nil {
			t.Fatal(err)
		}
		// Prevent chroot fallback from falsely finding it.
		orig := filesystems.ExecChrootOutput
		filesystems.ExecChrootOutput = func(*runner.ChrootCmd) ([]byte, error) {
			return nil, fmt.Errorf("not found")
		}
		t.Cleanup(func() { filesystems.ExecChrootOutput = orig })

		if err := verifyEnvironmentSetup(tmp, []string{"/usr/bin/fakeexe"}, nil); err == nil {
			t.Error("verifyEnvironmentSetup accepted directory as path-like executable")
		}
		if err := verifyEnvironmentSetup(tmp, []string{"fakeexe"}, nil); err == nil {
			t.Error("verifyEnvironmentSetup accepted directory as command-name executable")
		}
	})

	t.Run("VerifyEnvironmentSetupFindsSbinWithoutChroot", func(t *testing.T) {
		tmp := t.TempDir()
		sbinDir := filepath.Join(tmp, "usr", "sbin")
		if err := os.MkdirAll(sbinDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sbinDir, "sgdisk"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		orig := filesystems.ExecChrootOutput
		filesystems.ExecChrootOutput = func(*runner.ChrootCmd) ([]byte, error) {
			return nil, fmt.Errorf("chroot fallback should not be needed for /usr/sbin")
		}
		t.Cleanup(func() { filesystems.ExecChrootOutput = orig })

		if err := verifyEnvironmentSetup(tmp, []string{"sgdisk"}, nil); err != nil {
			t.Errorf("verifyEnvironmentSetup did not find /usr/sbin/sgdisk: %v", err)
		}
	})

	t.Run("CertSerialColonHandlesLeadingPEMComments", func(t *testing.T) {
		priv, _ := rsa.GenerateKey(rand.Reader, 2048)
		tmpl := x509.Certificate{SerialNumber: big.NewInt(0x1234)}
		der, _ := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
		pemBytes := append([]byte("# Leading comment before PEM block\n\n"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
		p := filepath.Join(t.TempDir(), "commented.pem")
		if err := os.WriteFile(p, pemBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		serial, err := certSerialColon(p)
		if err != nil {
			t.Fatalf("certSerialColon failed on PEM with leading comment: %v", err)
		}
		if serial != "12:34" {
			t.Errorf("serial = %q, want 12:34", serial)
		}
	})

	t.Run("VerifyWithPrivateRepoReportsActualKey", func(t *testing.T) {
		q, _ := New(&config.MockConfig{Items: map[string][]string{}})
		err := q.verifyWithPrivateRepo("/tmp/some-image", nil)
		if err == nil {
			t.Fatal("expected error for unset DefaultPrivateGitRepoPath")
		}
		if !strings.Contains(err.Error(), "matrixOS.DefaultPrivateGitRepoPath") {
			t.Errorf("error %q did not mention matrixOS.DefaultPrivateGitRepoPath", err.Error())
		}
	})

	t.Run("CheckSecureBootCleansImageDirForRelativeModPath", func(t *testing.T) {
		tmp := t.TempDir()
		modDir := filepath.Join(tmp, "lib/modules/6.12.0")
		if err := os.MkdirAll(modDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(modDir, "usb-storage.ko"), []byte("dummy"), 0o644); err != nil {
			t.Fatal(err)
		}
		priv, _ := rsa.GenerateKey(rand.Reader, 2048)
		tmpl := x509.Certificate{SerialNumber: big.NewInt(0xabcd)}
		der, _ := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
		certPath := filepath.Join(tmp, "cert.pem")
		if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
			t.Fatal(err)
		}

		var capturedModArg string
		orig := filesystems.ExecChrootOutput
		filesystems.ExecChrootOutput = func(c *runner.ChrootCmd) ([]byte, error) {
			capturedModArg = c.Args[len(c.Args)-1]
			return []byte("ab:cd\n"), nil
		}
		t.Cleanup(func() { filesystems.ExecChrootOutput = orig })

		q, _ := New(&config.MockConfig{})
		// Pass uncleaned imageDir with "/." suffix.
		if err := q.CheckSecureBoot(tmp+"/.", certPath); err != nil {
			t.Fatalf("CheckSecureBoot: %v", err)
		}
		if capturedModArg != "/lib/modules/6.12.0/usb-storage.ko" {
			t.Errorf("modinfo received unstripped path %q, want /lib/modules/6.12.0/usb-storage.ko", capturedModArg)
		}
	})

	t.Run("CheckNumberOfKernelsReturnsGlobError", func(t *testing.T) {
		badDir := filepath.Join(t.TempDir(), "img[bad")
		if err := os.MkdirAll(badDir, 0o755); err != nil {
			t.Fatal(err)
		}
		q, _ := New(&config.MockConfig{})
		err := q.CheckNumberOfKernels(badDir, 0)
		if err == nil {
			t.Fatal("CheckNumberOfKernels ignored filepath.ErrBadPattern and returned nil when expectedAmount=0")
		}
	})

	t.Run("CheckNumberOfKernelsRoutesDiagnosticsToStderrWriter", func(t *testing.T) {
		tmp := t.TempDir()
		if err := os.MkdirAll(filepath.Join(tmp, "usr/lib/modules/6.12.0"), 0o755); err != nil {
			t.Fatal(err)
		}
		q, _ := New(&config.MockConfig{})
		var stderr bytes.Buffer
		q.SetStderr(&stderr)
		if err := q.CheckNumberOfKernels(tmp, 1); err == nil {
			t.Fatal("expected error for 0 kernels")
		}
		if !strings.Contains(stderr.String(), "Found 0 kernels") || !strings.Contains(stderr.String(), "6.12.0") {
			t.Errorf("expected kernel diagnostics in injected stderr, got %q", stderr.String())
		}
	})

	t.Run("VerifyEnvironmentSetupConfinesSymlinksToImageDir", func(t *testing.T) {
		orig := filesystems.ExecChrootOutput
		filesystems.ExecChrootOutput = func(*runner.ChrootCmd) ([]byte, error) {
			return nil, fmt.Errorf("chroot disabled in test")
		}
		t.Cleanup(func() { filesystems.ExecChrootOutput = orig })

		t.Run("HostEscapeAbsoluteSymlinkDoesNotFalsePass", func(t *testing.T) {
			tmp := t.TempDir()
			if err := os.MkdirAll(filepath.Join(tmp, "bin"), 0o755); err != nil {
				t.Fatal(err)
			}
			// /bin/sh exists on the host, but NOT inside tmp.
			if err := os.Symlink("/bin/sh", filepath.Join(tmp, "bin", "hostescape")); err != nil {
				t.Fatal(err)
			}
			if err := verifyEnvironmentSetup(tmp, []string{"/bin/hostescape"}, nil); err == nil {
				t.Fatal("verifyEnvironmentSetup followed absolute symlink onto host /bin/sh instead of resolving inside imageDir")
			}
		})

		t.Run("MergedUsrAbsoluteSymlinksResolveInsideImageDir", func(t *testing.T) {
			tmp := t.TempDir()
			if err := os.MkdirAll(filepath.Join(tmp, "usr", "bin"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(tmp, "usr", "bin", "my-image-only-tool"), []byte("#!/bin/sh\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			// Standard merged-usr absolute symlink /bin -> /usr/bin
			if err := os.Symlink("/usr/bin", filepath.Join(tmp, "bin")); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(tmp, "usr", "share", "real-shim"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("/usr/share/real-shim", filepath.Join(tmp, "usr", "share", "shim-link")); err != nil {
				t.Fatal(err)
			}

			if err := verifyEnvironmentSetup(tmp, []string{"/bin/my-image-only-tool", "my-image-only-tool"}, []string{"/usr/share/shim-link"}); err != nil {
				t.Fatalf("verifyEnvironmentSetup failed to resolve merged-usr absolute symlinks inside imageDir: %v", err)
			}
		})
	})

	t.Run("CheckSecureBootRejectsEmptyAndRootsDotImageDir", func(t *testing.T) {
		tmp := t.TempDir()
		modDir := filepath.Join(tmp, "lib/modules/6.12.0")
		if err := os.MkdirAll(modDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(modDir, "usb-storage.ko"), []byte("dummy"), 0o644); err != nil {
			t.Fatal(err)
		}
		priv, _ := rsa.GenerateKey(rand.Reader, 2048)
		tmpl := x509.Certificate{SerialNumber: big.NewInt(0xabcd)}
		der, _ := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
		certPath := filepath.Join(tmp, "cert.pem")
		if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
			t.Fatal(err)
		}

		var capturedModArg string
		orig := filesystems.ExecChrootOutput
		filesystems.ExecChrootOutput = func(c *runner.ChrootCmd) ([]byte, error) {
			capturedModArg = c.Args[len(c.Args)-1]
			return []byte("ab:cd\n"), nil
		}
		t.Cleanup(func() { filesystems.ExecChrootOutput = orig })

		t.Chdir(tmp)
		q, _ := New(&config.MockConfig{})
		if err := q.CheckSecureBoot("", certPath); err == nil {
			t.Error("CheckSecureBoot accepted empty imageDir instead of rejecting it")
		}
		if err := q.CheckSecureBoot(".", certPath); err != nil {
			t.Fatalf("CheckSecureBoot('.'): %v", err)
		}
		if capturedModArg != "/lib/modules/6.12.0/usb-storage.ko" {
			t.Errorf("CheckSecureBoot('.') passed unrooted path %q, want /lib/modules/6.12.0/usb-storage.ko", capturedModArg)
		}
	})

	t.Run("CertSerialColonSkipsNonCertPEMBlocks", func(t *testing.T) {
		priv, _ := rsa.GenerateKey(rand.Reader, 2048)
		tmpl := x509.Certificate{SerialNumber: big.NewInt(0x1234)}
		der, _ := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
		multiPEM := append(
			pem.EncodeToMemory(&pem.Block{Type: "EC PARAMETERS", Bytes: []byte("dummy-params")}),
			pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...,
		)
		p := filepath.Join(t.TempDir(), "multi.pem")
		if err := os.WriteFile(p, multiPEM, 0o644); err != nil {
			t.Fatal(err)
		}
		serial, err := certSerialColon(p)
		if err != nil {
			t.Fatalf("certSerialColon failed on multi-block PEM: %v", err)
		}
		if serial != "12:34" {
			t.Errorf("serial = %q, want 12:34", serial)
		}
	})

	t.Run("CheckSecureBootConfinesMergedUsrAndSymlinkedLibModules", func(t *testing.T) {
		priv, _ := rsa.GenerateKey(rand.Reader, 2048)
		tmpl := x509.Certificate{SerialNumber: big.NewInt(0xabcd)}
		der, _ := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)

		for _, tc := range []struct {
			name  string
			setup func(tmp string) error
		}{
			{
				name: "AbsoluteMergedUsrLibSymlink",
				setup: func(tmp string) error {
					modDir := filepath.Join(tmp, "usr", "lib", "modules", "6.99.0-img-only")
					if err := os.MkdirAll(modDir, 0o755); err != nil {
						return err
					}
					if err := os.WriteFile(filepath.Join(modDir, "usb-storage.ko"), []byte("dummy"), 0o644); err != nil {
						return err
					}
					return os.Symlink("/usr/lib", filepath.Join(tmp, "lib"))
				},
			},
			{
				name: "SymlinkedLibModules",
				setup: func(tmp string) error {
					modDir := filepath.Join(tmp, "usr", "lib", "modules", "6.99.0-img-only")
					if err := os.MkdirAll(modDir, 0o755); err != nil {
						return err
					}
					if err := os.WriteFile(filepath.Join(modDir, "usb-storage.ko"), []byte("dummy"), 0o644); err != nil {
						return err
					}
					if err := os.MkdirAll(filepath.Join(tmp, "lib"), 0o755); err != nil {
						return err
					}
					return os.Symlink("../usr/lib/modules", filepath.Join(tmp, "lib", "modules"))
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				tmp := t.TempDir()
				if err := tc.setup(tmp); err != nil {
					t.Fatal(err)
				}
				certPath := filepath.Join(tmp, "cert.pem")
				if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644); err != nil {
					t.Fatal(err)
				}

				var captured []string
				orig := filesystems.ExecChrootOutput
				filesystems.ExecChrootOutput = func(c *runner.ChrootCmd) ([]byte, error) {
					captured = append(captured, c.Args[len(c.Args)-1])
					return []byte("ab:cd\n"), nil
				}
				t.Cleanup(func() { filesystems.ExecChrootOutput = orig })

				q, _ := New(&config.MockConfig{})
				if err := q.CheckSecureBoot(tmp, certPath); err != nil {
					t.Fatalf("CheckSecureBoot failed: %v", err)
				}
				if len(captured) != 1 || captured[0] != "/usr/lib/modules/6.99.0-img-only/usb-storage.ko" {
					t.Fatalf("modinfo checked %v, want [/usr/lib/modules/6.99.0-img-only/usb-storage.ko]", captured)
				}
			})
		}
	})

	t.Run("StatInRootDotDotTrailingSlashAndUncleanedRoot", func(t *testing.T) {
		tmp := t.TempDir()
		if err := os.MkdirAll(filepath.Join(tmp, "usr", "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(tmp, "usr", "share", "foo"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tmp, "usr", "bin", "sh"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("/usr/bin", filepath.Join(tmp, "bin")); err != nil {
			t.Fatal(err)
		}

		// Symlink must expand BEFORE ".." is applied: /bin/../share/foo -> /usr/share/foo.
		fi, err := statInRoot(tmp, "/bin/../share/foo")
		if err != nil || !fi.IsDir() {
			t.Errorf("statInRoot(/bin/../share/foo) = (%v, %v), want existing directory", fi, err)
		}
		// Nonexistent component before ".." must fail instead of lexically collapsing away.
		if _, err := statInRoot(tmp, "/nonexistent/../usr/bin/sh"); err == nil {
			t.Error("statInRoot(/nonexistent/../usr/bin/sh) succeeded despite nonexistent intermediate dir")
		}
		// Trailing slash on a regular file must fail with ENOTDIR.
		if _, err := statInRoot(tmp, "/usr/bin/sh/"); err == nil {
			t.Error("statInRoot(/usr/bin/sh/) succeeded on regular file with trailing slash")
		}
		// Uncleaned "/" (e.g. "/.") must select matrixOS.PrivateGitRepoPath, not DefaultPrivateGitRepoPath.
		q, _ := New(&config.MockConfig{Items: map[string][]string{}})
		err = q.verifyWithPrivateRepo("/.", nil)
		if err == nil || !strings.Contains(err.Error(), "matrixOS.PrivateGitRepoPath") {
			t.Errorf("verifyWithPrivateRepo('/.') error = %v, want error mentioning matrixOS.PrivateGitRepoPath", err)
		}
	})
}

func TestHasValidSubIDRange(t *testing.T) {
	tmp := t.TempDir()
	p := filepath.Join(tmp, "subuid")
	content := "# comment\n\nalice:100000:65536\nbob:200000:1000\n1005:300000:65536\n"
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	ok, err := hasValidSubIDRange(p, "alice", "1000", 65536)
	if err != nil || !ok {
		t.Errorf("alice should be valid: ok=%v err=%v", ok, err)
	}
	ok, err = hasValidSubIDRange(p, "bob", "1001", 65536)
	if err != nil || ok {
		t.Errorf("bob range is too short: ok=%v err=%v", ok, err)
	}
	ok, err = hasValidSubIDRange(p, "charlie", "1005", 65536)
	if err != nil || !ok {
		t.Errorf("numeric uid 1005 should be valid: ok=%v err=%v", ok, err)
	}
}

func TestVerifyRootlessSetup(t *testing.T) {
	origSubuid := subuidPath
	origSubgid := subgidPath
	origClone := unprivilegedUsernsClonePath
	origUser := currentUser
	origLookPath := lookPath
	defer func() {
		subuidPath = origSubuid
		subgidPath = origSubgid
		unprivilegedUsernsClonePath = origClone
		currentUser = origUser
		lookPath = origLookPath
	}()

	tmp := t.TempDir()
	su := filepath.Join(tmp, "subuid")
	sg := filepath.Join(tmp, "subgid")
	cl := filepath.Join(tmp, "unprivileged_userns_clone")
	subuidPath = su
	subgidPath = sg
	unprivilegedUsernsClonePath = cl
	lookPath = func(file string) (string, error) { return "/usr/bin/" + file, nil }

	os.WriteFile(su, []byte("alice:100000:65536\n"), 0o644)
	os.WriteFile(sg, []byte("alice:100000:65536\n"), 0o644)
	os.WriteFile(cl, []byte("1\n"), 0o644)

	q, _ := New(&config.MockConfig{})
	// Call with valid mocked user lookup.
	t.Run("Valid", func(t *testing.T) {
		orig := currentUser
		currentUser = func() (*user.User, error) {
			return &user.User{Username: "alice", Uid: "1000"}, nil
		}
		defer func() { currentUser = orig }()
		if err := q.VerifyRootlessSetup(); err != nil {
			t.Errorf("expected nil, got %v", err)
		}
	})

	t.Run("MissingSubuidAndDisabledClone", func(t *testing.T) {
		orig := currentUser
		currentUser = func() (*user.User, error) {
			return &user.User{Username: "bob", Uid: "1001"}, nil
		}
		defer func() { currentUser = orig }()
		os.WriteFile(cl, []byte("0\n"), 0o644)
		err := q.VerifyRootlessSetup()
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		if !strings.Contains(err.Error(), "unprivileged_userns_clone") || !strings.Contains(err.Error(), "sudo ./dev/install.sh") {
			t.Errorf("unexpected error message: %v", err)
		}
	})
}

func TestVerifyReleaserEnvironmentSetup_Rootless(t *testing.T) {
	origEuid := getEuid
	origSubuid := subuidPath
	origSubgid := subgidPath
	origClone := unprivilegedUsernsClonePath
	origUser := currentUser
	origLookPath := lookPath
	defer func() {
		getEuid = origEuid
		subuidPath = origSubuid
		subgidPath = origSubgid
		unprivilegedUsernsClonePath = origClone
		currentUser = origUser
		lookPath = origLookPath
	}()

	tmp := t.TempDir()
	binDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"chroot", "file", "find", "findmnt", "gpg", "openssl", "ostree", "unshare"} {
		if err := os.WriteFile(filepath.Join(binDir, tool), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	su := filepath.Join(tmp, "subuid")
	sg := filepath.Join(tmp, "subgid")
	cl := filepath.Join(tmp, "unprivileged_userns_clone")
	subuidPath = su
	subgidPath = sg
	unprivilegedUsernsClonePath = cl
	lookPath = func(file string) (string, error) { return "/usr/bin/" + file, nil }
	currentUser = func() (*user.User, error) {
		return &user.User{Username: "bob", Uid: "1001"}, nil
	}
	os.WriteFile(su, []byte("alice:100000:65536\n"), 0o644)
	os.WriteFile(sg, []byte("alice:100000:65536\n"), 0o644)
	os.WriteFile(cl, []byte("1\n"), 0o644)

	privDir := filepath.Join(tmp, "private")
	if err := os.MkdirAll(privDir, 0o755); err != nil {
		t.Fatal(err)
	}
	q, _ := New(&config.MockConfig{Items: map[string][]string{
		"matrixOS.PrivateGitRepoPath": {privDir},
	}})

	t.Run("NonRootChecksSubuid", func(t *testing.T) {
		getEuid = func() int { return 1001 }
		err := q.VerifyReleaserEnvironmentSetup("/")
		if err == nil {
			t.Fatal("expected error for missing subuid/subgid when non-root, got nil")
		}
		if !strings.Contains(err.Error(), "sudo ./dev/install.sh") {
			t.Errorf("unexpected error: %v", err)
		}
	})

	t.Run("RootOrInUserNSSkipsSubuid", func(t *testing.T) {
		getEuid = func() int { return 0 }
		if err := q.VerifyReleaserEnvironmentSetup("/"); err != nil {
			t.Errorf("expected nil when euid is 0, got %v", err)
		}
	})
}

func TestVerifyImagerEnvironmentSetup_Rootless(t *testing.T) {
	origEuid := getEuid
	origSubuid := subuidPath
	origSubgid := subgidPath
	origClone := unprivilegedUsernsClonePath
	origUser := currentUser
	origLookPath := lookPath
	defer func() {
		getEuid = origEuid
		subuidPath = origSubuid
		subgidPath = origSubgid
		unprivilegedUsernsClonePath = origClone
		currentUser = origUser
		lookPath = origLookPath
	}()

	tmp := t.TempDir()
	binDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	tools := append(append([]string{}, imagerBaseExecutables...), "mcopy", "sfdisk", "mkfs.ext4")
	for _, tool := range tools {
		if err := os.WriteFile(filepath.Join(binDir, tool), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", binDir+":"+os.Getenv("PATH"))

	su := filepath.Join(tmp, "subuid")
	sg := filepath.Join(tmp, "subgid")
	cl := filepath.Join(tmp, "unprivileged_userns_clone")
	subuidPath = su
	subgidPath = sg
	unprivilegedUsernsClonePath = cl
	lookPath = func(file string) (string, error) { return "/usr/bin/" + file, nil }
	currentUser = func() (*user.User, error) {
		return &user.User{Username: "bob", Uid: "1001"}, nil
	}
	os.WriteFile(su, []byte("alice:100000:65536\n"), 0o644)
	os.WriteFile(sg, []byte("alice:100000:65536\n"), 0o644)
	os.WriteFile(cl, []byte("1\n"), 0o644)

	q, _ := New(&config.MockConfig{})

	t.Run("NonRootChecksSubuid", func(t *testing.T) {
		getEuid = func() int { return 1001 }
		err := q.VerifyImageFileEnvironmentSetup("/")
		if err == nil || !strings.Contains(err.Error(), "sudo ./dev/install.sh") {
			t.Fatalf("expected rootless setup error, got %v", err)
		}
	})

	t.Run("RootOrInUserNSSkipsSubuid", func(t *testing.T) {
		getEuid = func() int { return 0 }
		if err := q.VerifyImageFileEnvironmentSetup("/"); err != nil {
			t.Errorf("expected nil when euid is 0, got %v", err)
		}
	})

	t.Run("ShortFirstSubuidEntryRejected", func(t *testing.T) {
		os.WriteFile(su, []byte("bob:100000:1000\nbob:200000:65536\n"), 0o644)
		os.WriteFile(sg, []byte("bob:100000:65536\n"), 0o644)
		getEuid = func() int { return 1001 }
		err := q.VerifyRootlessSetup()
		if err == nil || !strings.Contains(err.Error(), "lacks a range") {
			t.Fatalf("expected error for short first subuid entry, got %v", err)
		}
	})
}
