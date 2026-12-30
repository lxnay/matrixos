package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	portalDest      = "org.freedesktop.portal.Desktop"
	portalPath      = dbus.ObjectPath("/org/freedesktop/portal/desktop")
	portalSettings  = "org.freedesktop.portal.Settings"
	portalNamespace = "org.freedesktop.appearance"
	portalKeyScheme = "color-scheme"
)

func parsePortalColorScheme(v any) string {
	for {
		switch cur := v.(type) {
		case dbus.Variant:
			v = cur.Value()
		case *dbus.Variant:
			if cur == nil {
				return ""
			}
			v = cur.Value()
		case uint32:
			switch cur {
			case 1:
				return "dark"
			case 2:
				return "light"
			default:
				return ""
			}
		default:
			return ""
		}
	}
}

func parseGTKThemeEnv(val string) string {
	lower := strings.ToLower(strings.TrimSpace(val))
	if lower == "" {
		return ""
	}
	base := lower
	if idx := strings.LastIndexByte(lower, ':'); idx >= 0 {
		variant := lower[idx+1:]
		base = lower[:idx]
		if variant == "dark" {
			return "dark"
		}
		if variant == "light" {
			return "light"
		}
	}
	if strings.HasSuffix(base, "-dark") {
		return "dark"
	}
	if strings.HasSuffix(base, "-light") {
		return "light"
	}
	return ""
}

func parseGSettingsColorScheme(out string) string {
	cleaned := strings.Trim(strings.TrimSpace(out), `'"`)
	switch cleaned {
	case "prefer-dark":
		return "dark"
	case "prefer-light":
		return "light"
	default:
		return ""
	}
}

// hasSessionBusAddress reports whether a session D-Bus endpoint is configured
// or present at $XDG_RUNTIME_DIR/bus, avoiding godbus's unbounded dbus-launch
// exec fallback in headless/CI environments.
func hasSessionBusAddress() bool {
	if strings.TrimSpace(os.Getenv("DBUS_SESSION_BUS_ADDRESS")) != "" {
		return true
	}
	runtimeDir := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR"))
	if runtimeDir == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(runtimeDir, "bus"))
	return err == nil && info.Mode()&os.ModeSocket != 0
}

func readPortalColorScheme(ctx context.Context) (string, bool) {
	if !hasSessionBusAddress() {
		return "", false
	}
	pctx, cancel := context.WithTimeout(ctx, 1000*time.Millisecond)
	defer cancel()

	conn, err := dbus.ConnectSessionBus(dbus.WithContext(pctx))
	if err != nil {
		return "", false
	}
	defer conn.Close()

	obj := conn.Object(portalDest, portalPath)
	var val dbus.Variant
	err = obj.CallWithContext(pctx, portalSettings+".ReadOne", 0, portalNamespace, portalKeyScheme).Store(&val)
	if err != nil {
		var dbusErr dbus.Error
		if !errors.As(err, &dbusErr) || dbusErr.Name != "org.freedesktop.DBus.Error.UnknownMethod" {
			return "", false
		}
		err = obj.CallWithContext(pctx, portalSettings+".Read", 0, portalNamespace, portalKeyScheme).Store(&val)
		if err != nil {
			return "", false
		}
	}
	return parsePortalColorScheme(val), true
}

func readGSettingsColorScheme(ctx context.Context) string {
	if _, err := exec.LookPath("gsettings"); err != nil {
		return ""
	}
	gctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()

	out, err := exec.CommandContext(gctx, "gsettings", "get", "org.gnome.desktop.interface", "color-scheme").Output()
	if err != nil {
		return ""
	}
	return parseGSettingsColorScheme(string(out))
}

func resolveFallbackColorScheme(ctx context.Context) string {
	if scheme := parseGTKThemeEnv(os.Getenv("GTK_THEME")); scheme != "" {
		return scheme
	}
	return readGSettingsColorScheme(ctx)
}

// DetectSystemColorScheme returns "dark", "light", or "" using the XDG Desktop
// Portal first (supporting GNOME 42+ prefer-dark alongside legacy GTK3 themes),
// then GTK_THEME, then gsettings.
func DetectSystemColorScheme(ctx context.Context) string {
	if scheme, ok := readPortalColorScheme(ctx); ok && scheme != "" {
		return scheme
	}
	return resolveFallbackColorScheme(ctx)
}

func watchSystemColorScheme(ctx context.Context, onChange func(string)) {
	if !hasSessionBusAddress() || ctx.Err() != nil {
		return
	}
	conn, err := dbus.ConnectSessionBus(dbus.WithContext(ctx))
	if err != nil {
		return
	}
	defer conn.Close()

	if err := conn.AddMatchSignalContext(
		ctx,
		dbus.WithMatchObjectPath(portalPath),
		dbus.WithMatchInterface(portalSettings),
		dbus.WithMatchMember("SettingChanged"),
		dbus.WithMatchArg(0, portalNamespace),
		dbus.WithMatchArg(1, portalKeyScheme),
	); err != nil {
		return
	}

	ch := make(chan *dbus.Signal, 4)
	conn.Signal(ch)
	defer conn.RemoveSignal(ch)

	for {
		select {
		case <-ctx.Done():
			return
		case sig, ok := <-ch:
			if !ok {
				return
			}
			if ctx.Err() != nil || sig.Path != portalPath || len(sig.Body) < 3 {
				continue
			}
			scheme := parsePortalColorScheme(sig.Body[2])
			if scheme == "" {
				scheme = resolveFallbackColorScheme(ctx)
			}
			if ctx.Err() != nil {
				return
			}
			if onChange != nil {
				onChange(scheme)
			}
		}
	}
}
