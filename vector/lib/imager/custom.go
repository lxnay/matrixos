package imager

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"matrixos/vector/lib/config"
	"matrixos/vector/lib/filesystems"
	"matrixos/vector/lib/runner"
	"matrixos/vector/lib/validation"
)

const (
	customExtensionName     = "matrixos-custom"
	defaultFlatpakRemote    = "flathub"
	defaultFlatpakRemoteURL = "https://dl.flathub.org/repo/flathub.flatpakrepo"

	// FlatpakModeBundle pre-installs Flatpaks into persistent /var/lib/flatpak
	// at image build time (offline/airgapped ready).
	FlatpakModeBundle = "bundle"
	// FlatpakModeFirstboot installs Flatpaks on first boot via an idempotent
	// systemd oneshot service reading /var/lib/matrixos/custom/flatpaks.txt.
	FlatpakModeFirstboot = "firstboot"
)

var (
	customRemoteRe  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	customFlatpakRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*(/[a-zA-Z0-9_.-]+)*$`)
)

// CustomProfile describes a validated declarative imager customization profile.
type CustomProfile struct {
	Dir               string
	Hostname          string
	Kargs             []string
	FlatpakMode       string
	FlatpakRemoteName string
	FlatpakRemoteURL  string
	Flatpaks          []string
	HasUsr            bool
	HasOpt            bool
	HasEtc            bool
}

// LoadCustomProfile reads and validates a declarative custom profile directory
// containing optional profile.conf, usr/, opt/, etc/, and flatpaks.txt entries.
func LoadCustomProfile(dir string) (*CustomProfile, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("custom profile directory %s: %w", dir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("custom profile path %s is not a directory", dir)
	}

	p := &CustomProfile{
		Dir:               filepath.Clean(dir),
		FlatpakMode:       FlatpakModeBundle,
		FlatpakRemoteName: defaultFlatpakRemote,
		FlatpakRemoteURL:  defaultFlatpakRemoteURL,
	}

	if err := loadCustomProfileConf(p, filepath.Join(p.Dir, "profile.conf")); err != nil {
		return nil, err
	}
	if err := loadCustomFlatpaks(p, filepath.Join(p.Dir, "flatpaks.txt")); err != nil {
		return nil, err
	}
	if err := detectCustomSubdirs(p); err != nil {
		return nil, err
	}
	return p, nil
}

func loadCustomProfileConf(p *CustomProfile, path string) error {
	if !filesystems.PathExists(path) {
		return nil
	}
	ini, err := config.LoadConfig(path)
	if err != nil {
		return fmt.Errorf("failed to parse %s: %w", path, err)
	}
	for section, entries := range ini {
		if section == "" && len(entries) == 0 {
			continue
		}
		if section != "Profile" {
			return fmt.Errorf("unknown section [%s] in %s (only [Profile] is allowed)", section, path)
		}
		if err := applyProfileEntries(p, entries, path); err != nil {
			return err
		}
	}
	return validateProfileFields(p, path)
}

func applyProfileEntries(p *CustomProfile, entries map[string]string, path string) error {
	for k, v := range entries {
		switch k {
		case "Hostname":
			p.Hostname = v
		case "Kargs":
			if err := ValidateKargs(v); err != nil {
				return fmt.Errorf("%w in %s", err, path)
			}
			p.Kargs = strings.Fields(v)
		case "FlatpakMode":
			if v != "" {
				p.FlatpakMode = v
			}
		case "FlatpakRemoteName":
			if v != "" {
				p.FlatpakRemoteName = v
			}
		case "FlatpakRemoteURL":
			if v != "" {
				p.FlatpakRemoteURL = v
			}
		default:
			return fmt.Errorf("unknown key %q in [Profile] section of %s", k, path)
		}
	}
	return nil
}

// ValidateKargs rejects control characters in a kernel arguments string.
func ValidateKargs(raw string) error {
	if strings.IndexFunc(raw, unicode.IsControl) >= 0 {
		return errors.New("invalid control character in Kargs")
	}
	return nil
}

// ValidateFlatpakMode checks that mode is either bundle or firstboot.
func ValidateFlatpakMode(mode string) error {
	if mode != FlatpakModeBundle && mode != FlatpakModeFirstboot {
		return fmt.Errorf("invalid FlatpakMode %q (must be %q or %q)",
			mode, FlatpakModeBundle, FlatpakModeFirstboot)
	}
	return nil
}

// ValidateFlatpakRef validates a single Flatpak application or runtime ref.
func ValidateFlatpakRef(id string) error {
	if id == "" || strings.Contains(id, "..") || !customFlatpakRe.MatchString(id) {
		return fmt.Errorf("invalid Flatpak ref %q", id)
	}
	return nil
}

// ParseFlatpaks parses comment-aware, whitespace/newline-separated Flatpak refs,
// validating each ref and deduplicating while preserving order.
func ParseFlatpaks(raw string) ([]string, error) {
	seen := make(map[string]struct{})
	var out []string
	for lineNo, rawLine := range strings.Split(raw, "\n") {
		line, _, _ := strings.Cut(rawLine, "#")
		for _, id := range strings.Fields(line) {
			if err := ValidateFlatpakRef(id); err != nil {
				return nil, fmt.Errorf("%w at line %d", err, lineNo+1)
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	return out, nil
}

func validateProfileFields(p *CustomProfile, path string) error {
	if p.Hostname != "" {
		if err := validation.ValidateHostname(p.Hostname); err != nil {
			return fmt.Errorf("in %s: %w", path, err)
		}
	}
	if err := ValidateFlatpakMode(p.FlatpakMode); err != nil {
		return fmt.Errorf("%w in %s", err, path)
	}
	if !customRemoteRe.MatchString(p.FlatpakRemoteName) {
		return fmt.Errorf("invalid FlatpakRemoteName %q in %s", p.FlatpakRemoteName, path)
	}
	if strings.HasPrefix(p.FlatpakRemoteURL, "-") || strings.ContainsAny(p.FlatpakRemoteURL, " \t\r\n") {
		return fmt.Errorf("invalid FlatpakRemoteURL %q in %s", p.FlatpakRemoteURL, path)
	}
	return nil
}

func loadCustomFlatpaks(p *CustomProfile, path string) error {
	if !filesystems.PathExists(path) {
		return nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", path, err)
	}
	refs, err := ParseFlatpaks(string(data))
	if err != nil {
		return fmt.Errorf("in %s: %w", path, err)
	}
	p.Flatpaks = refs
	return nil
}

func detectCustomSubdirs(p *CustomProfile) error {
	checks := []struct {
		name string
		dst  *bool
	}{
		{"usr", &p.HasUsr},
		{"opt", &p.HasOpt},
		{"etc", &p.HasEtc},
	}
	for _, c := range checks {
		sub := filepath.Join(p.Dir, c.name)
		info, err := os.Lstat(sub)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return fmt.Errorf("failed to stat %s: %w", sub, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("%s must be a real directory (not a symlink or file)", sub)
		}
		*c.dst = true
	}
	if p.HasUsr {
		osReleasePath := filepath.Join(p.Dir, "usr", "lib", "os-release")
		if _, err := os.Lstat(osReleasePath); err == nil {
			return fmt.Errorf("custom profile %s must not ship usr/lib/os-release (it overrides host OS identity and breaks systemd-sysext matching)", p.Dir)
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("failed to stat %s: %w", osReleasePath, err)
		}
	}
	return nil
}

// ValidateCustomProfile loads Imager.CustomDir (if configured) and verifies
// required host binaries are available for the features used by the profile.
// Returns (nil, nil) when no custom profile is configured.
func ValidateCustomProfile(cfg *ImagerConfig, lookPath func(string) (string, error)) (*CustomProfile, error) {
	dir, err := cfg.CustomDir()
	if err != nil {
		return nil, err
	}
	if dir == "" {
		return nil, nil
	}
	p, err := LoadCustomProfile(dir)
	if err != nil {
		return nil, err
	}
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	if err := checkCustomProfileTools(p, lookPath); err != nil {
		return nil, err
	}
	return p, nil
}

func checkCustomProfileTools(p *CustomProfile, lookPath func(string) (string, error)) error {
	needSystemctl := p.HasUsr || p.HasOpt || (len(p.Flatpaks) > 0 && p.FlatpakMode == FlatpakModeFirstboot)
	if p.HasUsr || p.HasOpt {
		if _, err := lookPath("mksquashfs"); err != nil {
			return fmt.Errorf("custom profile uses usr/ or opt/ but mksquashfs is not installed (install squashfs-tools): %w", err)
		}
	}
	if len(p.Flatpaks) > 0 && p.FlatpakMode == FlatpakModeBundle {
		if _, err := lookPath("flatpak"); err != nil {
			return fmt.Errorf("custom profile bundles Flatpaks but flatpak is not installed (install flatpak): %w", err)
		}
	}
	if needSystemctl {
		if _, err := lookPath("systemctl"); err != nil {
			return fmt.Errorf("custom profile requires systemctl on the host: %w", err)
		}
	}
	return nil
}

func (im *Imager) customProfileKargs() ([]string, error) {
	dir, err := im.CustomDir()
	if err != nil {
		return nil, err
	}
	if dir == "" {
		return nil, nil
	}
	p, err := LoadCustomProfile(dir)
	if err != nil {
		return nil, err
	}
	return p.Kargs, nil
}

// SetupCustomProfile applies the optional declarative profile configured via
// Imager.CustomDir in a way that survives `vector upgrade` and `vector branch`.
func (im *Imager) SetupCustomProfile() error {
	p, err := ValidateCustomProfile(im.ImagerConfig, nil)
	if err != nil {
		return err
	}
	if p == nil {
		return nil
	}
	if im.rootfs == "" {
		return errors.New("rootfs not set, call SetRootfs first")
	}
	if im.rootfsMount == "" {
		return errors.New("missing rootfsMount, call MountRootfs first")
	}

	osName, err := im.OsName()
	if err != nil {
		return err
	}
	// OSTree bind-mounts <sysroot>/ostree/deploy/<osName>/var over /var at boot;
	// writing to im.rootfs/var would be hidden behind that mount.
	varDir := filepath.Join(im.rootfsMount, "ostree", "deploy", osName, "var")
	if err := os.MkdirAll(varDir, 0755); err != nil {
		return fmt.Errorf("failed to create persistent OSTree var dir %s: %w", varDir, err)
	}

	im.Print("Applying custom profile from %s ...\n", p.Dir)

	if p.HasUsr || p.HasOpt {
		if err := im.buildCustomSysext(p, varDir); err != nil {
			return err
		}
	}
	if p.HasEtc {
		if err := filesystems.MergeDirIntoRoot(filepath.Join(p.Dir, "etc"), filepath.Join(im.rootfs, "etc"), im.rootfs); err != nil {
			return fmt.Errorf("failed to merge custom etc/: %w", err)
		}
	}
	if p.Hostname != "" {
		if err := filesystems.WriteConfinedFile(im.rootfs, "etc/hostname", []byte(p.Hostname+"\n"), 0644); err != nil {
			return fmt.Errorf("failed to write custom hostname: %w", err)
		}
	}
	if len(p.Flatpaks) > 0 {
		if err := im.setupCustomFlatpaks(p, varDir); err != nil {
			return err
		}
	}
	return nil
}

func (im *Imager) buildCustomSysext(p *CustomProfile, varDir string) error {
	stageDir, err := os.MkdirTemp("", "matrixos-sysext-*")
	if err != nil {
		return fmt.Errorf("failed to create sysext staging dir: %w", err)
	}
	defer os.RemoveAll(stageDir)

	if err := os.Chmod(stageDir, 0755); err != nil {
		return fmt.Errorf("failed to normalize mode on staging dir: %w", err)
	}
	for _, name := range []string{"usr", "opt"} {
		if (name == "usr" && !p.HasUsr) || (name == "opt" && !p.HasOpt) {
			continue
		}
		dst := filepath.Join(stageDir, name)
		if err := filesystems.CopyDirPreserve(filepath.Join(p.Dir, name), dst); err != nil {
			return fmt.Errorf("failed to stage custom %s/: %w", name, err)
		}
		if err := os.Chmod(dst, 0755); err != nil {
			return fmt.Errorf("failed to normalize mode on staged %s/: %w", name, err)
		}
	}

	releaseBody := "ID=matrixos\nVERSION_ID=_any\nEXTENSION_RELOAD_MANAGER=1\n"
	releaseRel := filepath.Join("usr", "lib", "extension-release.d", "extension-release."+customExtensionName)
	if err := filesystems.EnsureRealDirsWithMode(stageDir, []string{"usr", "usr/lib", "usr/lib/extension-release.d"}, 0755); err != nil {
		return fmt.Errorf("failed to prepare extension-release.d in sysext stage: %w", err)
	}
	if err := filesystems.WriteConfinedFile(stageDir, releaseRel, []byte(releaseBody), 0644); err != nil {
		return fmt.Errorf("failed to write %s: %w", releaseRel, err)
	}

	extDir := filepath.Join(varDir, "lib", "extensions")
	if err := os.MkdirAll(extDir, 0755); err != nil {
		return fmt.Errorf("failed to create extensions dir %s: %w", extDir, err)
	}
	rawPath := filepath.Join(extDir, customExtensionName+".raw")
	im.Print("Packing systemd-sysext image %s ...\n", rawPath)
	if err := im.runner(&runner.Cmd{
		Name:   "mksquashfs",
		Args:   []string{stageDir, rawPath, "-comp", "zstd", "-noappend", "-all-root"},
		Stdout: im.Stdout(),
		Stderr: im.Stderr(),
	}); err != nil {
		return fmt.Errorf("mksquashfs failed for %s: %w", rawPath, err)
	}
	return im.enableSystemdUnits("systemd-sysext.service")
}

func (im *Imager) enableSystemdUnits(units ...string) error {
	if len(units) == 0 {
		return nil
	}
	args := append([]string{"--root=" + im.rootfs, "enable", "--"}, units...)
	return runner.RunSystemctlRoot(im.runner, args, im.Stdout(), im.Stderr())
}

func (im *Imager) setupCustomFlatpaks(p *CustomProfile, varDir string) error {
	switch p.FlatpakMode {
	case FlatpakModeBundle:
		return im.bundleCustomFlatpaks(p, varDir)
	case FlatpakModeFirstboot:
		return im.configureFirstbootFlatpaks(p, varDir)
	default:
		return fmt.Errorf("unsupported FlatpakMode %q", p.FlatpakMode)
	}
}

func flatpakRemoteAddArgs(name, url string) []string {
	args := []string{"--system", "remote-add", "--if-not-exists"}
	if strings.HasSuffix(url, ".flatpakrepo") {
		args = append(args, "--from")
	}
	return append(args, name, url)
}

func (im *Imager) bundleCustomFlatpaks(p *CustomProfile, varDir string) error {
	flatpakDir := filepath.Join(varDir, "lib", "flatpak")
	if err := os.MkdirAll(flatpakDir, 0755); err != nil {
		return fmt.Errorf("failed to create flatpak dir %s: %w", flatpakDir, err)
	}
	cacheDir, err := os.MkdirTemp("", "matrixos-flatpak-cache-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(cacheDir)
	triggersDir, err := os.MkdirTemp("", "matrixos-flatpak-triggers-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(triggersDir)

	env := os.Environ()
	for _, key := range []string{"FLATPAK_SYSTEM_DIR", "FLATPAK_SYSTEM_CACHE_DIR", "FLATPAK_TRIGGERSDIR"} {
		env = config.FilterEnvKey(env, key)
	}
	env = append(env,
		"FLATPAK_SYSTEM_DIR="+flatpakDir,
		"FLATPAK_SYSTEM_CACHE_DIR="+cacheDir,
		"FLATPAK_TRIGGERSDIR="+triggersDir,
	)

	im.Print("Bundling %d Flatpak(s) from %s into %s ...\n", len(p.Flatpaks), p.FlatpakRemoteName, flatpakDir)
	if err := im.runner(&runner.Cmd{
		Name:   "flatpak",
		Args:   flatpakRemoteAddArgs(p.FlatpakRemoteName, p.FlatpakRemoteURL),
		Env:    env,
		Stdout: im.Stdout(),
		Stderr: im.Stderr(),
	}); err != nil {
		return fmt.Errorf("flatpak remote-add failed: %w", err)
	}

	installArgs := append([]string{"--system", "install", "-y", "--noninteractive", p.FlatpakRemoteName}, p.Flatpaks...)
	if err := im.runner(&runner.Cmd{
		Name:   "flatpak",
		Args:   installArgs,
		Env:    env,
		Stdout: im.Stdout(),
		Stderr: im.Stderr(),
	}); err != nil {
		return fmt.Errorf("flatpak install failed: %w", err)
	}
	return nil
}

const customFlatpaksScript = `#!/usr/bin/bash
set -eu

CUSTOM_DIR="${MATRIXOS_CUSTOM_DIR:-/var/lib/matrixos/custom}"
LIST_FILE="${CUSTOM_DIR}/flatpaks.txt"
REMOTE_FILE="${CUSTOM_DIR}/flatpak-remote.conf"
STAMP_FILE="${CUSTOM_DIR}/.flatpaks-installed.sha256"

if [ ! -s "${LIST_FILE}" ] || ! command -v flatpak >/dev/null 2>&1; then
    exit 0
fi

if [ -f "${REMOTE_FILE}" ]; then
    current_sum="$(sha256sum "${LIST_FILE}" "${REMOTE_FILE}")"
else
    current_sum="$(sha256sum "${LIST_FILE}")"
fi
if [ -f "${STAMP_FILE}" ] && [ "$(cat "${STAMP_FILE}")" = "${current_sum}" ]; then
    exit 0
fi

remote_name="flathub"
remote_url="https://dl.flathub.org/repo/flathub.flatpakrepo"
if [ -f "${REMOTE_FILE}" ]; then
    while IFS='=' read -r key val || [ -n "${key}" ]; do
        case "${key}" in
            REMOTE_NAME) remote_name="${val}" ;;
            REMOTE_URL) remote_url="${val}" ;;
        esac
    done < "${REMOTE_FILE}"
fi

apps=()
while IFS= read -r line || [ -n "${line}" ]; do
    line="${line%%#*}"
    line="${line#"${line%%[![:space:]]*}"}"
    line="${line%"${line##*[![:space:]]}"}"
    [ -n "${line}" ] && apps+=("${line}")
done < "${LIST_FILE}"

if [ "${#apps[@]}" -eq 0 ]; then
    exit 0
fi

remote_args=(--system remote-add --if-not-exists)
case "${remote_url}" in
    *.flatpakrepo) remote_args+=(--from) ;;
esac
remote_args+=("${remote_name}" "${remote_url}")

flatpak "${remote_args[@]}"
flatpak --system install -y --noninteractive "${remote_name}" "${apps[@]}"

tmp_stamp="${STAMP_FILE}.tmp.$$"
printf '%s\n' "${current_sum}" > "${tmp_stamp}"
mv -f "${tmp_stamp}" "${STAMP_FILE}"
`

const customFlatpaksUnit = `[Unit]
Description=Install matrixOS custom profile Flatpaks
After=network-online.target
Wants=network-online.target
ConditionPathExists=/usr/bin/flatpak
ConditionPathExists=/var/lib/matrixos/custom/flatpaks.txt

[Service]
Type=oneshot
ExecStart=/usr/bin/bash /etc/matrixos/custom-flatpaks.sh

[Install]
WantedBy=multi-user.target
`

func (im *Imager) configureFirstbootFlatpaks(p *CustomProfile, varDir string) error {
	customStateDir := filepath.Join(varDir, "lib", "matrixos", "custom")
	if err := os.MkdirAll(customStateDir, 0755); err != nil {
		return fmt.Errorf("failed to create %s: %w", customStateDir, err)
	}
	listContent := strings.Join(p.Flatpaks, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(customStateDir, "flatpaks.txt"), []byte(listContent), 0644); err != nil {
		return err
	}
	remoteContent := fmt.Sprintf("REMOTE_NAME=%s\nREMOTE_URL=%s\n", p.FlatpakRemoteName, p.FlatpakRemoteURL)
	if err := os.WriteFile(filepath.Join(customStateDir, "flatpak-remote.conf"), []byte(remoteContent), 0644); err != nil {
		return err
	}

	if err := filesystems.WriteConfinedFile(im.rootfs, "etc/matrixos/custom-flatpaks.sh", []byte(customFlatpaksScript), 0755); err != nil {
		return err
	}
	if err := filesystems.WriteConfinedFile(im.rootfs, "etc/systemd/system/matrixos-custom-flatpaks.service", []byte(customFlatpaksUnit), 0644); err != nil {
		return err
	}

	return im.enableSystemdUnits("matrixos-custom-flatpaks.service")
}
