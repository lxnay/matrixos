package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"matrixos/vector/lib/config"
	"matrixos/vector/lib/filesystems"
)

const customProfileSkeletonConf = `# Declarative matrixOS image customization profile (--custom-dir).
# See docs/custom-images.md for details and gotchas.
[Profile]
# Hostname = my-matrixos
# Kargs = amd_pstate=active
# FlatpakMode = bundle
# FlatpakRemoteName = flathub
# FlatpakRemoteURL = https://dl.flathub.org/repo/flathub.flatpakrepo
`

// allowedPublicCertExts restricts SecureBoot cert export strictly to public certificate formats.
var allowedPublicCertExts = map[string]bool{
	".pem":  true,
	".crt":  true,
	".der":  true,
	".cer":  true,
	".esl":  true,
	".auth": true,
}

func writeFileIfMissing(path string, content []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if errors.Is(err, os.ErrExist) {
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
// (profile.conf, flatpaks.txt, usr/, etc/) without overwriting existing files.
func InitCustomProfileSkeleton(dir string) error {
	clean, _, err := validateSafeHostDir(dir)
	if err != nil {
		return err
	}
	for _, sub := range []string{"", "usr", "etc"} {
		target := filepath.Join(clean, sub)
		if err := os.MkdirAll(target, 0o755); err != nil {
			return fmt.Errorf("create %s: %w", target, err)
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
		if info, err := os.Lstat(makeScript); err == nil && info.Mode().IsRegular() {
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
	return []string{"bash", "-c", `cd -- "$1" && ` + guide, "_", workDir}, nil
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

func validatePublicCertFile(path string) error {
	ext := strings.ToLower(filepath.Ext(path))
	if !allowedPublicCertExts[ext] {
		return fmt.Errorf("refusing non-certificate file %s", filepath.Base(path))
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("refusing non-regular file %s", filepath.Base(path))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if bytes.Contains(bytes.ToUpper(data), []byte("PRIVATE KEY")) {
		return fmt.Errorf("refusing file containing private key material: %s", filepath.Base(path))
	}
	return nil
}

// ExportSecureBootCerts resolves public SecureBoot MOK/db and KEK cert paths
// from the canonical matrixos.conf keys (rebased onto cfg.PrivateKeysDir when set)
// and copies only verified public certificate files into destDir.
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

	var exported []string
	for _, entry := range []struct {
		key     string
		outName string
	}{
		{"Seeder.SecureBootPublicKey", "matrixos-secureboot-cert.pem"},
		{"Seeder.SecureBootKekPublicKey", "matrixos-secureboot-kek.pem"},
	} {
		src, err := config.RebasePrivateRepoPath(repoCfg, entry.key, privRoot)
		if err != nil {
			return nil, fmt.Errorf("resolve %s: %w", entry.key, err)
		}
		if err := validatePublicCertFile(src); err != nil {
			return nil, fmt.Errorf("export %s: %w", entry.key, err)
		}
		dst := filepath.Join(cleanDest, entry.outName)
		if err := filesystems.CopyFile(src, dst); err != nil {
			return nil, fmt.Errorf("copy %s: %w", entry.outName, err)
		}
		exported = append(exported, entry.outName)
	}
	return exported, nil
}

// ExportSecureBootCerts copies public SecureBoot MOK/KEK certs into destDir.
func (a *App) ExportSecureBootCerts(cfg BuilderConfig, destDir string) ([]string, error) {
	return ExportSecureBootCerts(cfg, destDir)
}
