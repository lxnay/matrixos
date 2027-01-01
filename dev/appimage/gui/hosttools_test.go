package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestParseOSRelease(t *testing.T) {
	raw := `
# comment line
NAME="Linux Mint"
ID=linuxmint
ID_LIKE="ubuntu debian"
PRETTY_NAME='Linux Mint 22 "Wilma"'
QUOTED_ESC="Foo \"Bar\" \\ Baz"
`
	d := parseOSRelease(raw)
	if d.OS != "linux" || d.ID != "linuxmint" {
		t.Fatalf("unexpected OS/ID: %+v", d)
	}
	if len(d.IDLike) != 2 || d.IDLike[0] != "ubuntu" || d.IDLike[1] != "debian" {
		t.Fatalf("unexpected ID_LIKE: %+v", d.IDLike)
	}
	if d.PrettyName != `Linux Mint 22 "Wilma"` {
		t.Fatalf("unexpected PrettyName: %q", d.PrettyName)
	}
	if got := unquoteOSReleaseValue(`"Foo \"Bar\" \\ Baz"`); got != `Foo "Bar" \ Baz` {
		t.Fatalf("unquoteOSReleaseValue = %q", got)
	}
}

func TestFormatMissingToolMessage_Distros(t *testing.T) {
	cases := []struct {
		name    string
		distro  HostDistro
		tool    string
		wantSub string
		wantCmd string
	}{
		{"ubuntu-qemu", HostDistro{OS: "linux", ID: "ubuntu", IDLike: []string{"debian"}, PrettyName: "Ubuntu 24.04"}, "qemu", "Ubuntu 24.04", "sudo apt install qemu-system-x86 qemu-utils"},
		{"pop-qemu", HostDistro{OS: "linux", ID: "pop", IDLike: []string{"ubuntu", "debian"}, PrettyName: "Pop!_OS"}, "qemu-system-x86_64", "Pop!_OS", "sudo apt install qemu-system-x86 qemu-utils"},
		{"fedora-qemu", HostDistro{OS: "linux", ID: "fedora", PrettyName: "Fedora 41"}, "qemu", "Fedora 41", "sudo dnf install qemu-kvm qemu-img"},
		{"rocky-qemu-img", HostDistro{OS: "linux", ID: "rocky", IDLike: []string{"rhel", "fedora"}, PrettyName: "Rocky Linux 9"}, "qemu-img", "Rocky Linux 9", "sudo dnf install qemu-kvm qemu-img"},
		{"arch-qemu", HostDistro{OS: "linux", ID: "arch", PrettyName: "Arch Linux"}, "qemu", "Arch Linux", "sudo pacman -S qemu-desktop"},
		{"cachyos-zstd", HostDistro{OS: "linux", ID: "cachyos", IDLike: []string{"arch"}, PrettyName: "CachyOS"}, "zstd", "CachyOS", "sudo pacman -S zstd"},
		{"opensuse-qemu", HostDistro{OS: "linux", ID: "opensuse-tumbleweed", IDLike: []string{"opensuse", "suse"}, PrettyName: "openSUSE Tumbleweed"}, "qemu", "openSUSE Tumbleweed", "sudo zypper install qemu-x86 qemu-tools"},
		{"gentoo-qemu", HostDistro{OS: "linux", ID: "gentoo", PrettyName: "Gentoo Linux"}, "qemu", "Gentoo Linux", "sudo emerge --ask app-emulation/qemu"},
		{"matrixos-zstd", HostDistro{OS: "linux", ID: "matrixos", IDLike: []string{"gentoo"}, PrettyName: "matrixOS"}, "zstd", "matrixOS", "sudo emerge --ask app-arch/zstd"},
		{"alpine-qemu", HostDistro{OS: "linux", ID: "alpine", PrettyName: "Alpine Linux"}, "qemu", "Alpine Linux", "sudo apk add qemu-system-x86_64 qemu-img"},
		{"void-qemu", HostDistro{OS: "linux", ID: "void", PrettyName: "Void Linux"}, "qemu", "Void Linux", "sudo xbps-install -S qemu"},
		{"nixos-qemu", HostDistro{OS: "linux", ID: "nixos", PrettyName: "NixOS"}, "qemu", "NixOS", "nix-shell -p qemu"},
		{"darwin-qemu", HostDistro{OS: "darwin", ID: "darwin", PrettyName: "macOS"}, "qemu", "macOS", "brew install qemu"},
		{"darwin-zstd", HostDistro{OS: "darwin", ID: "darwin", PrettyName: "macOS"}, "zstd", "macOS", "brew install zstd"},
		{"windows-qemu", HostDistro{OS: "windows", ID: "windows", PrettyName: "Windows"}, "qemu", "Windows", "winget install SoftwareFreedomConservancy.QEMU"},
		{"windows-zstd", HostDistro{OS: "windows", ID: "windows", PrettyName: "Windows"}, "zstd", "Windows", "winget install Facebook.Zstandard"},
		{"unknown-qemu", HostDistro{OS: "linux", ID: "custom"}, "qemu", "sudo apt install qemu-system-x86 qemu-utils", "sudo emerge --ask app-emulation/qemu"},
		{"unknown-zstd", HostDistro{OS: "linux"}, "zstd", "sudo dnf install zstd", "sudo pacman -S zstd"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg := formatMissingToolMessage(tc.tool, tc.distro)
			if !strings.Contains(msg, tc.wantSub) {
				t.Errorf("message %q missing %q", msg, tc.wantSub)
			}
			if !strings.Contains(msg, tc.wantCmd) {
				t.Errorf("message %q missing %q", msg, tc.wantCmd)
			}
		})
	}
}

func TestFindHostBinary(t *testing.T) {
	orig := hostLookPath
	t.Cleanup(func() { hostLookPath = orig })

	hostLookPath = func(name string) (string, error) {
		if name == "qemu-system-x86_64" {
			return "/usr/bin/qemu-system-x86_64", nil
		}
		return "", errors.New("not found")
	}
	if got := findHostBinary("qemu-system-x86_64"); got != "/usr/bin/qemu-system-x86_64" {
		t.Fatalf("findHostBinary = %q, want /usr/bin/qemu-system-x86_64", got)
	}
	if got := findHostBinary("nonexistent-tool"); got != "" {
		t.Fatalf("findHostBinary(missing) = %q, want empty", got)
	}
}

func TestDetectHostDistro_OverridePath(t *testing.T) {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		t.Skip("os-release test is Linux-specific")
	}
	p := filepath.Join(t.TempDir(), "os-release")
	if err := os.WriteFile(p, []byte("ID=arch\nPRETTY_NAME=\"Arch Linux\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	orig := hostOSReleasePaths
	t.Cleanup(func() { hostOSReleasePaths = orig })
	hostOSReleasePaths = []string{p}
	d := detectHostDistro()
	if d.ID != "arch" || d.PrettyName != "Arch Linux" {
		t.Fatalf("unexpected distro: %+v", d)
	}
}

func TestParseCPUInfoFlags(t *testing.T) {
	known, avx2, avx512 := parseCPUInfoFlags("processor\t: 0\nflags\t\t: fpu sse4_2 avx avx2 bmi2\n")
	if !known || !avx2 || avx512 {
		t.Fatalf("got (%v, %v, %v), want (true, true, false)", known, avx2, avx512)
	}
	known, avx2, avx512 = parseCPUInfoFlags("flags\t: avx2 avx512f\n")
	if !known || !avx2 || !avx512 {
		t.Fatalf("got (%v, %v, %v), want (true, true, true)", known, avx2, avx512)
	}
	known, avx2, avx512 = parseCPUInfoFlags("model name : unknown\nflags_ext : avx512f\n")
	if known || avx2 || avx512 {
		t.Fatalf("got (%v, %v, %v), want (false, false, false)", known, avx2, avx512)
	}
	known, avx2, avx512 = parseCPUInfoFlags("flags : fpu\nflags : fpu avx2\n")
	if !known || !avx2 || avx512 {
		t.Fatalf("multi-cpu got (%v, %v, %v), want (true, true, false)", known, avx2, avx512)
	}
}

func TestSendDesktopNotification_NoOpWhenMissing(t *testing.T) {
	orig := hostLookPath
	t.Cleanup(func() { hostLookPath = orig })
	hostLookPath = func(string) (string, error) { return "", os.ErrNotExist }
	SendDesktopNotification("Done", "Build finished")
}
