package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// HostDistro describes the host OS and Linux distribution for install hints.
type HostDistro struct {
	OS         string
	ID         string
	IDLike     []string
	PrettyName string
}

var (
	hostLookPath       = exec.LookPath
	hostOSReleasePaths = []string{"/etc/os-release", "/usr/lib/os-release"}
	hostCPUInfoPath    = "/proc/cpuinfo"
)

func parseCPUInfoFlags(data string) (known, hasAVX2, hasAVX512F bool) {
	for _, line := range strings.Split(data, "\n") {
		key, rest, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(key) != "flags" {
			continue
		}
		known = true
		for _, tok := range strings.Fields(rest) {
			switch tok {
			case "avx2":
				hasAVX2 = true
			case "avx512f":
				hasAVX512F = true
			}
		}
		if hasAVX2 && hasAVX512F {
			return true, true, true
		}
	}
	return known, hasAVX2, hasAVX512F
}

func detectHostCPUFlags() (known, hasAVX2, hasAVX512F bool) {
	if runtime.GOOS != "linux" {
		return false, false, false
	}
	data, err := os.ReadFile(hostCPUInfoPath)
	if err != nil {
		return false, false, false
	}
	return parseCPUInfoFlags(string(data))
}

func windowsToolCandidates(name string) []string {
	exeName := name
	if !strings.HasSuffix(strings.ToLower(exeName), ".exe") {
		exeName += ".exe"
	}
	if !strings.HasPrefix(name, "qemu") {
		return nil
	}
	var out []string
	for _, envKey := range []string{"ProgramFiles", "ProgramFiles(x86)"} {
		if base := strings.TrimSpace(os.Getenv(envKey)); base != "" {
			out = append(out, filepath.Join(base, "qemu", exeName))
		}
	}
	if local := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); local != "" {
		out = append(out, filepath.Join(local, "Programs", "qemu", exeName))
	}
	return out
}

// findHostBinary locates a required host executable on PATH (and common
// Windows install directories when running on Windows).
func findHostBinary(name string) string {
	if found, err := hostLookPath(name); err == nil {
		return found
	}
	if runtime.GOOS == "windows" {
		for _, candidate := range windowsToolCandidates(name) {
			if st, err := os.Stat(candidate); err == nil && !st.IsDir() {
				return candidate
			}
		}
	}
	return ""
}

func unquoteOSReleaseValue(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
		quote := v[0]
		v = v[1 : len(v)-1]
		if quote == '"' {
			r := strings.NewReplacer(`\"`, `"`, `\$`, `$`, `\\`, `\`, "\\`", "`")
			v = r.Replace(v)
		}
	}
	return v
}

func parseOSRelease(data string) HostDistro {
	d := HostDistro{OS: "linux"}
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		val := unquoteOSReleaseValue(v)
		switch strings.TrimSpace(k) {
		case "ID":
			d.ID = strings.ToLower(val)
		case "ID_LIKE":
			for _, tok := range strings.Fields(strings.ToLower(val)) {
				d.IDLike = append(d.IDLike, tok)
			}
		case "PRETTY_NAME":
			d.PrettyName = val
		}
	}
	return d
}

func detectHostDistro() HostDistro {
	switch runtime.GOOS {
	case "windows":
		return HostDistro{OS: "windows", ID: "windows", PrettyName: "Windows"}
	case "darwin":
		return HostDistro{OS: "darwin", ID: "darwin", PrettyName: "macOS"}
	}
	for _, p := range hostOSReleasePaths {
		if data, err := os.ReadFile(p); err == nil {
			return parseOSRelease(string(data))
		}
	}
	return HostDistro{OS: runtime.GOOS}
}

func distroFamily(d HostDistro) string {
	if d.OS == "windows" || d.OS == "darwin" {
		return d.OS
	}
	candidates := append([]string{d.ID}, d.IDLike...)
	for _, c := range candidates {
		switch {
		case c == "debian" || c == "ubuntu" || c == "linuxmint" || c == "pop" || c == "kali":
			return "debian"
		case c == "fedora" || c == "rhel" || c == "centos" || c == "rocky" || c == "almalinux":
			return "rhel"
		case c == "arch" || c == "manjaro" || c == "endeavouros" || c == "cachyos":
			return "arch"
		case c == "suse" || strings.HasPrefix(c, "opensuse"):
			return "suse"
		case c == "gentoo" || c == "matrixos":
			return "gentoo"
		case c == "alpine":
			return "alpine"
		case c == "void":
			return "void"
		case c == "nixos":
			return "nixos"
		}
	}
	return ""
}

func formatInstallCommand(tool string, d HostDistro) string {
	isZstd := tool == "zstd"
	switch distroFamily(d) {
	case "debian":
		if isZstd {
			return "sudo apt install zstd"
		}
		return "sudo apt install qemu-system-x86 qemu-utils"
	case "rhel":
		if isZstd {
			return "sudo dnf install zstd"
		}
		return "sudo dnf install qemu-kvm qemu-img"
	case "arch":
		if isZstd {
			return "sudo pacman -S zstd"
		}
		return "sudo pacman -S qemu-desktop"
	case "suse":
		if isZstd {
			return "sudo zypper install zstd"
		}
		return "sudo zypper install qemu-x86 qemu-tools"
	case "gentoo":
		if isZstd {
			return "sudo emerge --ask app-arch/zstd"
		}
		return "sudo emerge --ask app-emulation/qemu"
	case "alpine":
		if isZstd {
			return "sudo apk add zstd"
		}
		return "sudo apk add qemu-system-x86_64 qemu-img"
	case "void":
		if isZstd {
			return "sudo xbps-install -S zstd"
		}
		return "sudo xbps-install -S qemu"
	case "nixos":
		if isZstd {
			return "nix-shell -p zstd"
		}
		return "nix-shell -p qemu"
	case "darwin":
		if isZstd {
			return "brew install zstd"
		}
		return "brew install qemu"
	case "windows":
		if isZstd {
			return "winget install Facebook.Zstandard"
		}
		return `winget install SoftwareFreedomConservancy.QEMU (or download from https://qemu.weilnetz.de/w64/ and add C:\Program Files\qemu to PATH)`
	default:
		if isZstd {
			return "Debian/Ubuntu: sudo apt install zstd | Fedora/RHEL: sudo dnf install zstd | Arch: sudo pacman -S zstd | openSUSE: sudo zypper install zstd | Gentoo: sudo emerge --ask app-arch/zstd"
		}
		return "Debian/Ubuntu: sudo apt install qemu-system-x86 qemu-utils | Fedora/RHEL: sudo dnf install qemu-kvm qemu-img | Arch: sudo pacman -S qemu-desktop | openSUSE: sudo zypper install qemu-x86 qemu-tools | Gentoo: sudo emerge --ask app-emulation/qemu"
	}
}

func formatMissingToolMessage(tool string, d HostDistro) string {
	var subject string
	switch tool {
	case "qemu":
		subject = "QEMU (qemu-system-x86_64 and qemu-img) is not installed on your system."
	case "qemu-system-x86_64":
		subject = "QEMU (qemu-system-x86_64) is not installed on your system."
	case "qemu-img":
		subject = "qemu-img is not installed on your system (required for Convert to QCOW2)."
	case "zstd":
		subject = "zstd is not installed on your system (required for .img.zst/.img.zstd images)."
	default:
		subject = fmt.Sprintf("%s is not installed on your system.", tool)
	}
	cmd := formatInstallCommand(tool, d)
	if distroFamily(d) != "" {
		label := d.PrettyName
		if label == "" {
			label = d.ID
		}
		if label == "" {
			label = d.OS
		}
		return fmt.Sprintf("%s Install it on %s with: %s", subject, label, cmd)
	}
	return fmt.Sprintf("%s Install it with: %s", subject, cmd)
}

// SendDesktopNotification sends a best-effort desktop notification via notify-send.
// It silently no-ops when notify-send is unavailable and never returns an error.
func SendDesktopNotification(title, body string) {
	bin := findHostBinary("notify-send")
	if bin == "" {
		return
	}
	title = strings.TrimSpace(title)
	if title == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = exec.CommandContext(ctx, bin, "--app-name=matrixOS Builder", "--", title, body).Run()
}

// Notify sends a desktop notification on behalf of the unfocused frontend.
func (a *App) Notify(title, body string) {
	SendDesktopNotification(title, body)
}
