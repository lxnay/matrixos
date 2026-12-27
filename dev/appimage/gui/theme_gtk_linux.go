//go:build linux && cgo && desktop

package main

/*
#cgo pkg-config: gtk+-3.0
#include <gtk/gtk.h>

static gboolean setPreferDarkIdle(gpointer data) {
	int mode = GPOINTER_TO_INT(data);
	GtkSettings *settings = gtk_settings_get_default();
	if (settings != NULL) {
		if (mode < 0) {
			gtk_settings_reset_property(settings, "gtk-application-prefer-dark-theme");
		} else {
			g_object_set(settings, "gtk-application-prefer-dark-theme", mode ? TRUE : FALSE, NULL);
		}
	}
	return G_SOURCE_REMOVE;
}

static void scheduleSetPreferDark(int mode) {
	g_idle_add(setPreferDarkIdle, GINT_TO_POINTER(mode));
}
*/
import "C"

func applyGTKDarkTheme(scheme string) {
	switch scheme {
	case "dark":
		C.scheduleSetPreferDark(1)
	case "light":
		C.scheduleSetPreferDark(0)
	default:
		C.scheduleSetPreferDark(-1)
	}
}
