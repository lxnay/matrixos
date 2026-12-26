package main

import (
	"context"
	"testing"

	"github.com/godbus/dbus/v5"
)

func TestParsePortalColorScheme(t *testing.T) {
	tests := []struct {
		name string
		in   any
		want string
	}{
		{"no preference raw", uint32(0), ""},
		{"dark raw", uint32(1), "dark"},
		{"light raw", uint32(2), "light"},
		{"unknown raw", uint32(99), ""},
		{"single variant dark", dbus.MakeVariant(uint32(1)), "dark"},
		{"nested variant dark", dbus.MakeVariant(dbus.MakeVariant(uint32(1))), "dark"},
		{"nested variant light", dbus.MakeVariant(dbus.MakeVariant(uint32(2))), "light"},
		{"nested variant default", dbus.MakeVariant(dbus.MakeVariant(uint32(0))), ""},
		{"nil", nil, ""},
		{"wrong type", "dark", ""},
		{"nil pointer variant", (*dbus.Variant)(nil), ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := parsePortalColorScheme(tc.in); got != tc.want {
				t.Fatalf("parsePortalColorScheme(%#v) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestParseGTKThemeEnv(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"Adwaita", ""},
		{"Adwaita:dark", "dark"},
		{"Adwaita-dark", "dark"},
		{"Adwaita-dark:light", "light"},
		{"my-dark-theme:light", "light"},
		{"my-dark-theme-light", "light"},
		{"Arc-Darker", ""},
		{"foo-darkness", ""},
		{"Yaru-DARK", "dark"},
		{"Adwaita:light", "light"},
		{"Breeze-Light", "light"},
	}
	for _, tc := range tests {
		if got := parseGTKThemeEnv(tc.in); got != tc.want {
			t.Errorf("parseGTKThemeEnv(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestParseGSettingsColorScheme(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"'prefer-dark'\n", "dark"},
		{`"prefer-light"`, "light"},
		{"'default'\n", ""},
		{"", ""},
	}
	for _, tc := range tests {
		if got := parseGSettingsColorScheme(tc.in); got != tc.want {
			t.Errorf("parseGSettingsColorScheme(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestDetectSystemColorScheme_GTKThemeFallback(t *testing.T) {
	// Point DBUS_SESSION_BUS_ADDRESS at an invalid path so portal call fails
	// deterministically and falls back to GTK_THEME.
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/nonexistent/matrixos-test-bus")
	t.Setenv("GTK_THEME", "Adwaita:dark")
	if got := DetectSystemColorScheme(context.Background()); got != "dark" {
		t.Fatalf("expected dark fallback from GTK_THEME, got %q", got)
	}

	t.Setenv("GTK_THEME", "Adwaita:light")
	if got := DetectSystemColorScheme(context.Background()); got != "light" {
		t.Fatalf("expected light fallback from GTK_THEME, got %q", got)
	}
}

func TestHasSessionBusAddress(t *testing.T) {
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	if hasSessionBusAddress() {
		t.Fatal("expected false when no DBUS_SESSION_BUS_ADDRESS and no $XDG_RUNTIME_DIR/bus socket")
	}

	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path=/tmp/fake-bus")
	if !hasSessionBusAddress() {
		t.Fatal("expected true when DBUS_SESSION_BUS_ADDRESS is set")
	}
}
