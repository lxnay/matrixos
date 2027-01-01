package main

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"matrixos/vector/lib/config"
	"matrixos/vector/lib/filesystems"
)

const (
	maxPublicCertBytes = 1 << 20

	customProfileSkeletonConf = `# Declarative matrixOS image customization profile (--custom-dir).
# See docs/custom-images.md for details and gotchas.
[Profile]
# Hostname = my-matrixos
# Kargs = amd_pstate=active
# FlatpakMode = bundle
# FlatpakRemoteName = flathub
# FlatpakRemoteURL = https://dl.flathub.org/repo/flathub.flatpakrepo
`
)

// allowedPublicCertExts restricts SecureBoot cert export strictly to formats
// whose public-only contents are cryptographically validated before writing.
var allowedPublicCertExts = map[string]bool{
	".pem": true,
	".crt": true,
	".der": true,
	".cer": true,
}

func writeFileIfMissing(path string, content []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if errors.Is(err, os.ErrExist) {
		info, statErr := os.Lstat(path)
		if statErr != nil {
			return statErr
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("refusing non-regular file: %s", path)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	_, writeErr := f.Write(content)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

// InitCustomProfileSkeleton creates a starter custom profile layout in dir
// (profile.conf, flatpaks.txt, usr/, etc/) without overwriting existing files
// or following symlinks.
func InitCustomProfileSkeleton(dir string) error {
	clean, _, err := validateSafeHostDir(dir)
	if err != nil {
		return err
	}
	if clean == "" {
		return errors.New("custom profile directory path is empty")
	}
	if err := os.MkdirAll(filepath.Dir(clean), 0o755); err != nil {
		return fmt.Errorf("create parent of %s: %w", clean, err)
	}
	if err := filesystems.EnsureRealDir(clean, 0o755); err != nil {
		return err
	}
	for _, sub := range []string{"usr", "etc"} {
		if err := filesystems.EnsureRealDir(filepath.Join(clean, sub), 0o755); err != nil {
			return err
		}
	}
	if err := writeFileIfMissing(filepath.Join(clean, "profile.conf"), []byte(customProfileSkeletonConf)); err != nil {
		return err
	}
	return writeFileIfMissing(filepath.Join(clean, "flatpaks.txt"), []byte("# One Flatpak app ID per line, e.g. org.mozilla.firefox\n"))
}

// OpenCustomProfileItem opens the custom profile directory or its profile.conf /
// flatpaks.txt file using the host desktop default application (xdg-open).
func (a *App) OpenCustomProfileItem(dir, item string) error {
	clean, exists, err := validateSafeHostDir(dir)
	if err != nil {
		return err
	}
	if !exists {
		return fmt.Errorf("custom profile directory does not exist: %s", clean)
	}
	switch item {
	case "", ".":
		return a.openPath(clean)
	case "profile.conf", "flatpaks.txt":
		target := filepath.Join(clean, item)
		info, err := os.Lstat(target)
		if err != nil {
			return fmt.Errorf("%s does not exist yet (click Create Skeleton first): %s", item, target)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("refusing non-regular file: %s", target)
		}
		return a.openPath(target)
	default:
		return fmt.Errorf("unsupported custom profile item: %s", item)
	}
}

// InitCustomProfileSkeleton initializes a starter custom profile directory for the frontend.
func (a *App) InitCustomProfileSkeleton(dir string) (CustomProfileSummary, error) {
	if err := InitCustomProfileSkeleton(dir); err != nil {
		return CustomProfileSummary{}, err
	}
	return InspectCustomProfileDir(dir), nil
}

// buildKeygenTerminalCmd returns an argv slice to launch key generation per
// .agents/skills/matrixos-keys-and-fork/SKILL.md in a host terminal.
func buildKeygenTerminalCmd(cfg BuilderConfig) ([]string, error) {
	for _, cand := range []string{
		strings.TrimSpace(cfg.PrivateKeysDir),
		filepath.Join(strings.TrimSpace(cfg.LocalRepoPath), "private"),
	} {
		if cand == "" || cand == "private" {
			continue
		}
		makeScript := filepath.Join(cand, "make.sh")
		if info, err := os.Lstat(makeScript); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return []string{"bash", "-c", `cd -- "$1" && ./make.sh; ec=$?; echo; read -r -p "Done (exit $ec). Press Enter to close..." _; exit $ec`, "_", cand}, nil
		}
	}
	workDir := strings.TrimSpace(cfg.LocalRepoPath)
	if workDir == "" {
		workDir = "."
	}
	const guide = `echo "Bootstrap private signing keys (see .agents/skills/matrixos-keys-and-fork/SKILL.md):"
echo "  git clone https://github.com/lxnay/matrixos-private-example.git private"
echo "  cd private && ./make.sh"
echo
exec "${SHELL:-bash}" -l`
	return []string{"bash", "-c", `cd -- "$1" || { echo "Failed to enter $1"; read -r -p "Press Enter to close..." _; exit 1; }; ` + guide, "_", workDir}, nil
}

// LaunchKeygenTerminal opens a host terminal running private/make.sh (or showing
// bootstrap instructions when private/ has not been cloned yet).
func (a *App) LaunchKeygenTerminal(cfg BuilderConfig) error {
	args, err := buildKeygenTerminalCmd(cfg)
	if err != nil {
		return err
	}
	return LaunchTerminal(args)
}

func checkNoSymlinkUnderRoot(root, path string) error {
	if info, err := os.Lstat(root); err != nil {
		return err
	} else if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlink root %s", root)
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, "../") {
		return fmt.Errorf("path %s escapes root %s", path, root)
	}
	cur := root
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing symlink component %s", cur)
		}
	}
	return nil
}

// validatePublicCertBytes validates public-only X.509 certificate / public key
// bytes and returns canonical re-encoded output (stripping PEM headers and
// rejecting any leading, interleaved, or trailing non-PEM bytes).
func validatePublicCertBytes(path string, data []byte) ([]byte, error) {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".pem", ".crt":
		var out bytes.Buffer
		rest := data
		count := 0
		for {
			trimmed := bytes.TrimSpace(rest)
			if len(trimmed) == 0 {
				break
			}
			if !bytes.HasPrefix(trimmed, []byte("-----BEGIN ")) {
				return nil, fmt.Errorf("refusing non-PEM bytes in %s", filepath.Base(path))
			}
			block, rem := pem.Decode(trimmed)
			if block == nil {
				return nil, fmt.Errorf("refusing malformed PEM block in %s", filepath.Base(path))
			}
			consumed := trimmed[:len(trimmed)-len(rem)]
			if bytes.Count(consumed, []byte("-----BEGIN ")) != 1 || bytes.Count(consumed, []byte("-----END ")) != 1 {
				return nil, fmt.Errorf("refusing unexpected or unclosed PEM data in %s", filepath.Base(path))
			}
			upper := strings.ToUpper(block.Type)
			if strings.Contains(upper, "PRIVATE") {
				return nil, fmt.Errorf("refusing PEM block containing private key material: %s", filepath.Base(path))
			}
			switch upper {
			case "CERTIFICATE", "X509 CERTIFICATE":
				if _, err := x509.ParseCertificate(block.Bytes); err != nil {
					return nil, fmt.Errorf("invalid PEM certificate in %s: %w", filepath.Base(path), err)
				}
			case "PUBLIC KEY":
				if _, err := x509.ParsePKIXPublicKey(block.Bytes); err != nil {
					return nil, fmt.Errorf("invalid PEM public key in %s: %w", filepath.Base(path), err)
				}
			default:
				return nil, fmt.Errorf("refusing unexpected PEM block type %q in %s", block.Type, filepath.Base(path))
			}
			if err := pem.Encode(&out, &pem.Block{Type: upper, Bytes: block.Bytes}); err != nil {
				return nil, fmt.Errorf("encode sanitized PEM for %s: %w", filepath.Base(path), err)
			}
			count++
			rest = rem
		}
		if count == 0 {
			return nil, fmt.Errorf("no valid public PEM certificate found in %s", filepath.Base(path))
		}
		return out.Bytes(), nil
	case ".der", ".cer":
		cert, err := x509.ParseCertificate(data)
		if err != nil {
			return nil, fmt.Errorf("invalid public DER certificate %s: %w", filepath.Base(path), err)
		}
		return cert.Raw, nil
	default:
		return nil, fmt.Errorf("refusing non-certificate file %s", filepath.Base(path))
	}
}

func readValidatedPublicCert(privRoot, path string) ([]byte, string, error) {
	ext := strings.ToLower(filepath.Ext(path))
	if !allowedPublicCertExts[ext] {
		return nil, "", fmt.Errorf("refusing non-certificate file %s", filepath.Base(path))
	}
	if privRoot != "" {
		if err := checkNoSymlinkUnderRoot(privRoot, path); err != nil {
			return nil, "", err
		}
	}
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, "", err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()

	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return nil, "", err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, "", fmt.Errorf("refusing non-regular file %s", filepath.Base(path))
	}
	data, err := io.ReadAll(io.LimitReader(f, maxPublicCertBytes+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > maxPublicCertBytes {
		return nil, "", fmt.Errorf("certificate file %s exceeds %d bytes", filepath.Base(path), maxPublicCertBytes)
	}
	sanitized, err := validatePublicCertBytes(path, data)
	if err != nil {
		return nil, "", err
	}
	return sanitized, ext, nil
}

// validatePublicCertFile validates a public certificate file (used by tests).
func validatePublicCertFile(path string) error {
	_, _, err := readValidatedPublicCert("", path)
	return err
}

// ExportSecureBootCerts resolves public SecureBoot MOK/db and KEK cert paths
// from the canonical matrixos.conf keys (rebased onto cfg.PrivateKeysDir when set),
// validates all certs before writing any output, and writes only verified public
// certificate bytes into destDir (never following symlinks or exposing private keys).
func ExportSecureBootCerts(cfg BuilderConfig, destDir string) ([]string, error) {
	cleanDest, exists, err := validateSafeHostDir(destDir)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, fmt.Errorf("destination directory does not exist: %s", cleanDest)
	}
	var repoCfg *config.IniConfig
	if strings.TrimSpace(cfg.LocalRepoPath) != "" {
		repoCfg, _ = loadMatrixConfigFromDir(cfg.LocalRepoPath)
	}
	if repoCfg == nil {
		repoCfg, _, _ = loadBaseMatrixConfig()
	}
	if repoCfg == nil {
		return nil, errors.New("could not load matrixos.conf (set Local Repo Path)")
	}
	privRoot := strings.TrimSpace(cfg.PrivateKeysDir)
	if privRoot != "" {
		cleanPriv, privExists, err := validateSafeHostDir(privRoot)
		if err != nil {
			return nil, err
		}
		if !privExists {
			return nil, fmt.Errorf("Private Keys Dir does not exist: %s", cleanPriv)
		}
		privRoot = cleanPriv
	}

	checkRoot := privRoot
	if checkRoot == "" {
		if p, err := repoCfg.GetItem("matrixOS.PrivateGitRepoPath"); err == nil && filepath.IsAbs(strings.TrimSpace(p)) {
			checkRoot = filepath.Clean(strings.TrimSpace(p))
		}
	}

	type pendingExport struct {
		outName string
		data    []byte
	}
	var pending []pendingExport
	for _, entry := range []struct {
		key  string
		base string
	}{
		{"Seeder.SecureBootPublicKey", "matrixos-secureboot-cert"},
		{"Seeder.SecureBootKekPublicKey", "matrixos-secureboot-kek"},
	} {
		src, err := config.RebasePrivateRepoPath(repoCfg, entry.key, privRoot)
		if err != nil {
			return nil, fmt.Errorf("resolve %s: %w", entry.key, err)
		}
		data, ext, err := readValidatedPublicCert(checkRoot, src)
		if err != nil {
			return nil, fmt.Errorf("export %s: %w", entry.key, err)
		}
		pending = append(pending, pendingExport{outName: entry.base + ext, data: data})
	}

	for _, item := range pending {
		dst := filepath.Join(cleanDest, item.outName)
		if _, err := os.Lstat(dst); err == nil {
			return nil, fmt.Errorf("destination already exists: %s", dst)
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("stat %s: %w", dst, err)
		}
	}

	exported := make([]string, 0, len(pending))
	created := make([]string, 0, len(pending))
	rollback := func() {
		for _, p := range created {
			_ = os.Remove(p)
		}
	}
	for _, item := range pending {
		dst := filepath.Join(cleanDest, item.outName)
		fd, err := unix.Open(dst, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o644)
		if err != nil {
			rollback()
			return nil, fmt.Errorf("create %s: %w", dst, err)
		}
		created = append(created, dst)
		f := os.NewFile(uintptr(fd), dst)
		_, writeErr := f.Write(item.data)
		closeErr := f.Close()
		if writeErr != nil {
			rollback()
			return nil, fmt.Errorf("write %s: %w", dst, writeErr)
		}
		if closeErr != nil {
			rollback()
			return nil, fmt.Errorf("close %s: %w", dst, closeErr)
		}
		exported = append(exported, item.outName)
	}
	return exported, nil
}

// ExportSecureBootCerts copies public SecureBoot MOK/KEK certs into destDir.
func (a *App) ExportSecureBootCerts(cfg BuilderConfig, destDir string) ([]string, error) {
	return ExportSecureBootCerts(cfg, destDir)
}
